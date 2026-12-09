// Package scan is the incremental local-files scanner for Ether 0.4.
//
// It does no database work and never deletes anything: prior state comes in
// through [State], and changes go out in batches through callbacks. The
// caller persists directory fingerprints ([Sink.DirSeen]) and applies
// changes.
//
// Two-strike removal contract: a file that disappears while its root is
// online is reported once as [Missing] — a single strike. The caller
// moves struck entries out of the state [State.Files] returns, keeps them
// aside, and confirms the removal only after a later scan of that root
// completes online without the entry reappearing. If it reappears it is
// reported as [Added] again, and the caller matches it to the struck
// entry by [FileKey] and clears the strike. While a root is offline (missing,
// unreadable, empty after holding files, or on a different device than the
// one recorded — a dropped share showing an empty mount point), the scanner
// emits a [RootStatus] with Online false and no Missing changes at all.
// Nothing in this package ever says "deleted".
//
// Memory stays flat however many files there are: the walk streams one
// directory at a time, prior state is loaded per directory, and the only
// cross-directory buffer is a bounded window used to pair moves.
package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/datafs"
)

// FileKey is a stable file identity: dev+inode on unix, volume serial +
// file index on Windows. Zero means the filesystem has no stable identity.
type FileKey struct{ Volume, Index uint64 }

// IsZero reports whether the key carries no identity.
func (k FileKey) IsZero() bool { return k == FileKey{} }

// Kind classifies an entry by extension or disc-folder shape.
type Kind uint8

const (
	Other Kind = iota
	Video
	Subtitle
	NFO
	Image
	// Disc is a BDMV/ or VIDEO_TS/ folder reported as one entry, or an .iso.
	Disc
	Strm
)

// Entry is one file (or disc folder) found under a root.
type Entry struct {
	RootID string
	// RelPath is slash-separated and NFC-normalised, relative to the root.
	RelPath string
	Size    int64
	ModTime time.Time
	Key     FileKey
	Kind    Kind
	// DiskRelPath is the on-disk (un-normalised) form of RelPath, slash
	// separated. It equals RelPath unless a name arrived in NFD form.
	// Use it to open the file.
	DiskRelPath string
}

// Op is what happened to an entry.
type Op uint8

const (
	Added Op = iota
	Modified
	Moved
	// Missing is one strike only; see the package doc.
	Missing
)

// Change is one reported difference. FromRelPath is set for Moved only.
type Change struct {
	Op          Op
	Entry       Entry
	FromRelPath string
}

// RootStatus reports a root's health at scan start and finish.
type RootStatus struct {
	RootID  string
	Online  bool
	Reason  string
	Device  string
	Network bool
	// DirTimesUnreliable is set when a full walk found changes inside a
	// directory whose fingerprint had not moved (some FUSE, mergerfs,
	// rclone and SMB mounts). The caller should persist it; that root is
	// then always full-walked (stats only, files are never read).
	DirTimesUnreliable bool
	// Watching is true when filesystem events drive rescans. Polling is
	// true when the caller must drive PollOnce (network share, or the OS
	// watch limit was hit).
	Watching bool
	Polling  bool
}

// DirFingerprint is what the scanner remembers about a directory.
type DirFingerprint struct {
	ModTime    time.Time
	EntryCount int
}

// RootRecord is what the scanner remembers about a root.
type RootRecord struct {
	// Device is the recorded device identity, or "" on first scan.
	Device             string
	FileCount          int64
	DirTimesUnreliable bool
}

// State supplies prior scan state, loaded per directory. Never load the
// whole tree.
type State interface {
	// Dir returns the recorded fingerprint for a directory rel path
	// ("" is the root itself), and whether one exists.
	Dir(rootID, rel string) (DirFingerprint, bool, error)
	// Files returns the entries recorded directly inside dirRel.
	Files(rootID, dirRel string) ([]Entry, error)
	// Dirs returns the rel paths of directories recorded directly inside
	// parentRel.
	Dirs(rootID, parentRel string) ([]string, error)
	// RootRecord returns the recorded root identity, if any.
	RootRecord(rootID string) (RootRecord, bool, error)
}

// Sink receives scan output. All methods may be nil on [Scanner] fields.
type Sink interface {
	// Changes receives batches of about [Scanner.BatchSize] changes.
	Changes(ctx context.Context, batch []Change) error
	// DirSeen reports a directory's current fingerprint for persistence.
	DirSeen(rootID, rel string, fp DirFingerprint) error
	// RootStatus reports root health.
	RootStatus(status RootStatus) error
}

// Gate tells the scanner a device is busy (for example, playback is
// reading from it). It is checked between directories; while busy, the
// scan waits.
type Gate interface {
	Busy(device string) bool
}

// Root is one folder to scan.
type Root struct {
	ID   string
	Path string
}

// Summary is what one scan observed beyond the emitted changes.
type Summary struct {
	Status       RootStatus
	FilesSeen    int64
	DirsSeen     int64
	DirsSkipped  int64 // fingerprint unchanged, not listed
	Changes      int64
	Pending      []Entry // still settling; re-check later, never emitted
	SkippedLinks []string
}

// Scanner walks roots incrementally. The zero value is usable once State
// and Sink are set; roots are registered with AddRoot.
type Scanner struct {
	State State
	Sink  Sink
	Gate  Gate
	// Clock supplies "now" for settle detection. Defaults to time.Now.
	Clock func() time.Time
	// SettleAge is how quiet a file must be before it is emitted.
	// Defaults to 30s.
	SettleAge time.Duration
	// BatchSize defaults to 500.
	BatchSize int
	// GateWait is the pause between Gate checks. Defaults to 100ms.
	GateWait time.Duration
	// Full forces a full walk even when fingerprints match. Full walks
	// still only stat; they never read files.
	Full bool
	// FollowExternalLinks is never honoured as true by policy; links are
	// followed only inside a registered root. Kept absent on purpose.

	roots   []Root
	limiter *deviceLimiter
}

func (s *Scanner) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

func (s *Scanner) settleAge() time.Duration {
	if s.SettleAge > 0 {
		return s.SettleAge
	}
	return 30 * time.Second
}

func (s *Scanner) batchSize() int {
	if s.BatchSize > 0 {
		return s.BatchSize
	}
	return 500
}

// AddRoot registers a root. The path is cleaned; UNC and drive-letter
// paths are kept as the OS reports them.
func (s *Scanner) AddRoot(r Root) {
	r.Path = filepath.Clean(r.Path)
	s.roots = append(s.roots, r)
}

// Roots returns the registered roots.
func (s *Scanner) Roots() []Root { return append([]Root(nil), s.roots...) }

func (s *Scanner) root(id string) (Root, bool) {
	for _, r := range s.roots {
		if r.ID == id {
			return r, true
		}
	}
	return Root{}, false
}

// ScanRoot scans one registered root.
func (s *Scanner) ScanRoot(ctx context.Context, rootID string) (Summary, error) {
	r, ok := s.root(rootID)
	if !ok {
		return Summary{}, fmt.Errorf("scan: unknown root %q", rootID)
	}
	return s.scan(ctx, r, "", false)
}

// Rescan rescans one directory of a root (for watch events and Arr
// webhooks). dirRel is slash-separated and relative to the root; "" means
// the whole root. The target subtree is always listed, even when its
// fingerprints look unmoved, because the caller knows something changed.
func (s *Scanner) Rescan(ctx context.Context, rootID, dirRel string) (Summary, error) {
	r, ok := s.root(rootID)
	if !ok {
		return Summary{}, fmt.Errorf("scan: unknown root %q", rootID)
	}
	return s.scan(ctx, r, slashClean(dirRel), true)
}

// PollOnce is one cheap rescan of a root, for network shares where file
// watching cannot see other machines' writes. There are no hidden
// tickers: the caller owns the interval and calls this.
func (s *Scanner) PollOnce(ctx context.Context, rootID string) (Summary, error) {
	return s.ScanRoot(ctx, rootID)
}

type scanRun struct {
	s            *Scanner
	root         Root
	sum          Summary
	class        DeviceClass
	device       string
	force        bool // full walk
	forceDir     bool // targeted rescan: always list forceRel
	forceRel     string
	batch        []Change
	pendingInDir int
	moves        *moveBuffer
	now          time.Time
	emitErr      error
}

func (s *Scanner) scan(ctx context.Context, root Root, onlyDir string, targeted bool) (Summary, error) {
	if s.State == nil || s.Sink == nil {
		return Summary{}, errors.New("scan: State and Sink are required")
	}
	rec, haveRec, err := s.State.RootRecord(root.ID)
	if err != nil {
		return Summary{}, err
	}
	status, online := s.rootOnline(root, rec, haveRec)
	if err := s.Sink.RootStatus(status); err != nil {
		return Summary{Status: status}, err
	}
	if !online {
		return Summary{Status: status}, nil
	}
	run := &scanRun{
		s: s, root: root, device: status.Device, now: s.now(),
		force: s.Full || rec.DirTimesUnreliable, forceDir: targeted, forceRel: onlyDir,
		moves: newMoveBuffer(8192),
	}
	run.sum.Status = status
	run.class = run.detectClass(status)

	startRel, startAbs := onlyDir, root.Path
	if onlyDir != "" {
		startAbs = filepath.Join(root.Path, filepath.FromSlash(onlyDir))
		// A targeted rescan of a vanished directory reports its files
		// Missing (one strike); the root is online.
		if _, err := os.Lstat(startAbs); errors.Is(err, fs.ErrNotExist) {
			if err := run.emitMissingTree(ctx, onlyDir); err != nil {
				return run.sum, err
			}
			return run.finish(ctx)
		}
	}
	type dirJob struct {
		rel, diskRel, abs string
		ancestors         []FileKey
	}
	stack := []dirJob{{rel: startRel, diskRel: startRel, abs: startAbs}}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return run.sum, err
		}
		job := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		subs, err := run.visitDir(ctx, job.rel, job.diskRel, job.abs, job.ancestors)
		if err != nil {
			return run.sum, err
		}
		// Append reversed so traversal is in name order.
		for i := len(subs) - 1; i >= 0; i-- {
			stack = append(stack, dirJob{subs[i].rel, subs[i].diskRel, subs[i].abs, subs[i].ancestors})
		}
	}
	return run.finish(ctx)
}

func (run *scanRun) detectClass(status RootStatus) DeviceClass {
	if status.Network {
		return ClassNetwork
	}
	return deviceClassFor(run.root.Path)
}

// rootOnline applies the offline rules. It never guesses: uncertainty
// means offline, and an offline root loses nothing.
func (s *Scanner) rootOnline(root Root, rec RootRecord, haveRec bool) (RootStatus, bool) {
	st := RootStatus{RootID: root.ID}
	info, err := os.Stat(root.Path)
	if err != nil || !info.IsDir() {
		st.Reason = "the folder is missing or cannot be read"
		return st, false
	}
	f, err := os.Open(root.Path)
	if err != nil {
		st.Reason = "the folder cannot be read"
		return st, false
	}
	names, rerr := f.Readdirnames(1)
	_ = f.Close()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		st.Reason = "the folder cannot be read"
		return st, false
	}
	if len(names) == 0 && haveRec && rec.FileCount > 0 {
		st.Reason = "the folder is empty but held files before"
		return st, false
	}
	st.Device = deviceID(root.Path, info)
	if haveRec && rec.Device != "" && st.Device != "" && rec.Device != st.Device {
		st.Reason = "the folder is on a different device than before"
		return st, false
	}
	if di, err := datafs.Inspect(root.Path); err == nil {
		st.Network = di.Class == datafs.Network
	}
	st.Online = true
	st.DirTimesUnreliable = rec.DirTimesUnreliable
	return st, true
}

type subDir struct {
	rel, diskRel, abs string
	ancestors         []FileKey
}

// visitDir lists one directory (or skips listing when its fingerprint is
// unchanged), diffs it against prior state, and returns subdirectories to
// visit.
func (run *scanRun) visitDir(ctx context.Context, rel, diskRel, abs string, ancestors []FileKey) ([]subDir, error) {
	s := run.s
	if err := run.waitGate(ctx); err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, run.emitMissingTree(ctx, rel)
		}
		return nil, nil // unreadable directory: skip, lose nothing
	}
	run.sum.DirsSeen++
	priorFP, haveFP, err := s.State.Dir(run.root.ID, rel)
	if err != nil {
		return nil, err
	}
	knownSubs, err := s.State.Dirs(run.root.ID, rel)
	if err != nil {
		return nil, err
	}
	myKey := fileKeyOf(abs, info)
	childAncestors := append(append([]FileKey(nil), ancestors...), myKey)

	if haveFP && !run.force && !(run.forceDir && run.forceRel == rel) && priorFP.ModTime.Equal(info.ModTime()) {
		// Fingerprint unmoved: do not list. Recurse into known subdirs so
		// their own fingerprints get checked. Their on-disk names are the
		// recorded NFC rel paths; opening by rel path works because the
		// disk form was used when they were recorded and unchanged names
		// still resolve (on NFD filesystems Go opens either form).
		run.sum.DirsSkipped++
		var subs []subDir
		for _, ks := range knownSubs {
			subs = append(subs, subDir{rel: ks, diskRel: ks, abs: filepath.Join(run.root.Path, filepath.FromSlash(ks)), ancestors: childAncestors})
		}
		return subs, nil
	}
	return run.listAndDiff(ctx, rel, diskRel, abs, info, priorFP, haveFP, knownSubs, childAncestors)
}

func (run *scanRun) waitGate(ctx context.Context) error {
	if run.s.Gate == nil {
		return nil
	}
	wait := run.s.GateWait
	if wait <= 0 {
		wait = 100 * time.Millisecond
	}
	for run.s.Gate.Busy(run.device) {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// finish flushes the move window and the final batch, then reports status.
func (run *scanRun) finish(ctx context.Context) (Summary, error) {
	for _, c := range run.moves.drain() {
		if err := run.emit(ctx, c); err != nil {
			return run.sum, err
		}
	}
	if err := run.flush(ctx); err != nil {
		return run.sum, err
	}
	run.sum.Status.Online = true
	if err := run.s.Sink.RootStatus(run.sum.Status); err != nil {
		return run.sum, err
	}
	return run.sum, nil
}

func (run *scanRun) emit(ctx context.Context, c Change) error {
	run.batch = append(run.batch, c)
	run.sum.Changes++
	if len(run.batch) >= run.s.batchSize() {
		return run.flush(ctx)
	}
	return nil
}

func (run *scanRun) flush(ctx context.Context) error {
	if len(run.batch) == 0 {
		return nil
	}
	b := run.batch
	run.batch = nil
	return run.s.Sink.Changes(ctx, b)
}

// emitMissingTree reports every recorded file under rel as Missing (one
// strike each), streaming per directory.
func (run *scanRun) emitMissingTree(ctx context.Context, rel string) error {
	files, err := run.s.State.Files(run.root.ID, rel)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := run.movesMissing(ctx, f); err != nil {
			return err
		}
	}
	subs, err := run.s.State.Dirs(run.root.ID, rel)
	if err != nil {
		return err
	}
	for _, sd := range subs {
		if err := run.emitMissingTree(ctx, sd); err != nil {
			return err
		}
	}
	return nil
}

// movesMissing routes a missing entry through move pairing.
func (run *scanRun) movesMissing(ctx context.Context, e Entry) error {
	for _, c := range run.moves.addMissing(e) {
		if err := run.emit(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

func slashClean(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.Trim(p, "/")
	if p == "." {
		return ""
	}
	return p
}
