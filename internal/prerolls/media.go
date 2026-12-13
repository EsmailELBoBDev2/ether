package prerolls

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/mediaproc"
	"github.com/braedonsaunders/ether/internal/operatorpolicy"
	"github.com/braedonsaunders/ether/internal/store"
)

// Converter probes a source clip and converts it for direct play.
type Converter interface {
	// Probe reads the source's streams and duration.
	Probe(ctx context.Context, path string) (*core.MediaInfo, error)
	// Convert writes an H.264 High / AAC stereo MP4 (at most 1080p,
	// faststart) to out.
	Convert(ctx context.Context, in, out string, info *core.MediaInfo) error
	// Thumbnail writes one JPEG frame taken at offset to out.
	Thumbnail(ctx context.Context, in, out string, at time.Duration) error
}

type job struct {
	seq        int64
	generation string
	input      string
	upload     bool // input is our upload copy; delete it when done
}

// Upload streams a clip from r into the pre-roll folder and queues its
// conversion. It stops reading at the per-file cap.
func (s *Service) Upload(ctx context.Context, id string, r io.Reader) (Preroll, error) {
	cur, err := s.byID(ctx, id)
	if err != nil {
		return Preroll{}, err
	}
	if s.conv == nil {
		return Preroll{}, ErrConverterUnavailable
	}
	// Stage the request without holding the publication lock while the
	// client sends bytes. Recheck capacity before moving it into the folder.
	remaining := s.maxTotal - s.usedBytes()
	if remaining <= 0 {
		return Preroll{}, ErrStorageFull
	}
	f, err := os.CreateTemp(filepath.Dir(s.dir), ".preroll-upload-")
	if err != nil {
		return Preroll{}, err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, io.LimitReader(r, min(s.maxFile, remaining)+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Preroll{}, err
	}
	switch {
	case n > s.maxFile:
		return Preroll{}, ErrTooLarge
	case n > remaining:
		return Preroll{}, ErrStorageFull
	case n == 0:
		return Preroll{}, invalid("file", "the file is empty")
	}
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	if n > s.maxTotal-s.usedBytes() {
		return Preroll{}, ErrStorageFull
	}
	tmp := s.path(cur.seq, "."+newPublicID()+".upload")
	if err := os.Rename(f.Name(), tmp); err != nil {
		return Preroll{}, err
	}
	p, err := s.attach(ctx, cur, SourceUpload, tmp)
	if err != nil {
		_ = os.Remove(tmp)
	}
	return p, err
}

// AttachPath uses a file on the server as the clip source. The file is
// only read; Ether converts it into its own folder.
func (s *Service) AttachPath(ctx context.Context, id, path string) (Preroll, error) {
	cur, err := s.byID(ctx, id)
	if err != nil {
		return Preroll{}, err
	}
	if s.conv == nil {
		return Preroll{}, ErrConverterUnavailable
	}
	path, err = checkSourcePath(path, s.maxFile)
	if err != nil {
		return Preroll{}, err
	}
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	if s.usedBytes() >= s.maxTotal {
		return Preroll{}, ErrStorageFull
	}
	return s.attach(ctx, cur, SourcePath, path)
}

// attach persists one source revision before making it available to the worker.
// The caller holds mediaMu.
func (s *Service) attach(ctx context.Context, cur Preroll, source, path string) (Preroll, error) {
	generation := newPublicID()
	p, err := scanPreroll(s.db.QueryRowContext(ctx, `UPDATE prerolls SET
		video_generation=?, video_source=?, source_path=?, video_state=?, video_problem='', thumb_ready=0,
		duration_ms=0, width=0, height=0, bitrate_kbps=0, size_bytes=0, updated_at=? WHERE seq=?
		RETURNING `+prerollCols, generation, source, path, StateProcessing, s.now().UnixNano(), cur.seq))
	if errors.Is(err, sql.ErrNoRows) {
		return Preroll{}, ErrNotFound
	}
	if err != nil {
		return Preroll{}, err
	}
	s.invalidate()
	s.enqueue(p.conversionJob())
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM prerolls_plays WHERE preroll_seq=? AND at>=?`,
		p.seq, s.now().Add(-statsWindow).UnixNano()).Scan(&p.Plays30d)
	return p, nil
}

func (p Preroll) conversionJob() job {
	return job{seq: p.seq, generation: p.generation, input: p.sourcePath, upload: p.Video.Source == SourceUpload}
}

// checkSourcePath requires an absolute path to a readable regular file
// within the size cap.
func checkSourcePath(path string, maxBytes int64) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return "", invalid("path", "use the full path of a video file on the server")
	}
	path = filepath.Clean(path)
	st, err := os.Stat(path)
	if err != nil {
		return "", invalid("path", "the server cannot find that file")
	}
	if !st.Mode().IsRegular() {
		return "", invalid("path", "that path is not a video file")
	}
	if st.Size() > maxBytes {
		return "", invalid("path", "the file is larger than %d MB", maxBytes>>20)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", invalid("path", "the server cannot read that file")
	}
	_ = f.Close()
	return path, nil
}

func (s *Service) enqueue(j job) {
	select {
	case s.jobs <- j:
	default:
		// The queue is full; resume() picks it up on the next start.
		s.log.Warn("pre-roll conversion queue full", "preroll", j.seq)
	}
}

// usedBytes is the size of the pre-roll folder.
func (s *Service) usedBytes() int64 {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total
}

func fileBytes(path string) int64 {
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
		return st.Size()
	}
	return 0
}

// resume requeues clips left processing by a restart.
func (s *Service) resume(ctx context.Context) {
	all, err := s.loadAll(ctx)
	if err != nil {
		return
	}
	for _, p := range all {
		if p.Video.State != StateProcessing {
			continue
		}
		switch {
		case p.Video.Source == SourceUpload && filepath.Dir(p.sourcePath) == s.dir && fileExists(p.sourcePath):
			s.enqueue(p.conversionJob())
		case p.Video.Source == SourcePath && p.sourcePath != "":
			s.enqueue(p.conversionJob())
		default:
			_ = s.publish(ctx, p.conversionJob(), videoUpdate{state: StateFailed, problem: ProblemUnreadable}, "", "")
		}
	}
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// process converts one queued clip.
func (s *Service) process(ctx context.Context, j job) {
	cur, err := s.bySeq(ctx, j.seq)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return
	}
	if err != nil || cur.Video.State != StateProcessing || cur.generation != j.generation || cur.sourcePath != j.input {
		if cur.sourcePath != j.input && s.ownsUpload(j) {
			_ = os.Remove(j.input)
		}
		return
	}
	if s.conv == nil {
		if err := s.publish(ctx, j, videoUpdate{state: StateFailed, problem: ProblemConverterUnavailable}, "", ""); err != nil {
			s.log.Warn("save pre-roll video", "preroll", cur.ID, "err", err)
		}
		return
	}
	// Encode outside the published folder, keeping the temporary files on
	// the same filesystem as the destination for the final rename.
	stage, err := os.MkdirTemp(filepath.Dir(s.dir), ".preroll-")
	if err != nil {
		s.log.Warn("stage pre-roll video", "preroll", cur.ID, "err", err)
		_ = s.publish(ctx, j, videoUpdate{state: StateFailed, problem: ProblemConvertFailed}, "", "")
		return
	}
	defer os.RemoveAll(stage)
	part, thumb := filepath.Join(stage, "video.part.mp4"), filepath.Join(stage, "thumb.part.jpg")
	v := s.convert(ctx, j, part, thumb)
	if ctx.Err() != nil {
		return // left processing; resume() retries after restart
	}
	if err := s.publish(ctx, j, v, part, thumb); err != nil {
		s.log.Warn("save pre-roll video", "preroll", cur.ID, "err", err)
	}
}

func (s *Service) ownsUpload(j job) bool {
	return j.upload && filepath.Dir(j.input) == filepath.Clean(s.dir)
}

// publish reserves the generation in the database before renaming any files.
// A later attachment or deletion must wait for the transaction to finish.
func (s *Service) publish(ctx context.Context, j job, v videoUpdate, part, thumb string) error {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	videoPath, thumbPath := s.path(j.seq, ".mp4"), s.path(j.seq, ".jpg")
	thumbSize := fileBytes(thumb)
	if v.state == StateReady {
		available := s.maxTotal - s.usedBytes() + fileBytes(videoPath) + fileBytes(thumbPath)
		if v.size+thumbSize > available {
			v = videoUpdate{state: StateFailed, problem: ProblemStorageFull}
		}
	}
	thumbReady := v.state == StateReady && thumbSize > 0
	res, err := tx.ExecContext(ctx, `UPDATE prerolls SET video_state=?, video_problem=?, thumb_ready=?,
		duration_ms=?, width=?, height=?, bitrate_kbps=?, size_bytes=?, updated_at=?,
		source_path=CASE WHEN video_source=? THEN '' ELSE source_path END
		WHERE seq=? AND video_generation=? AND source_path=? AND video_state=?`,
		v.state, v.problem, store.BoolInt(thumbReady), v.durationMs, v.width, v.height, v.bitrate, v.size, s.now().UnixNano(),
		SourceUpload, j.seq, j.generation, j.input, StateProcessing)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// This upload has its own filename, so it cannot belong to the newer job.
		if s.ownsUpload(j) {
			_ = os.Remove(j.input)
		}
		return nil
	}

	thumbErr := os.Remove(thumbPath)
	installedVideo, installedThumb := false, false
	if v.state == StateReady {
		var failure string
		if thumbErr != nil && !errors.Is(thumbErr, os.ErrNotExist) &&
			v.size > s.maxTotal-s.usedBytes()+fileBytes(videoPath) {
			// A prior file that could not be removed still counts against the cap.
			failure = ProblemStorageFull
		} else if err := os.Rename(part, videoPath); err != nil {
			failure = ProblemConvertFailed
		}
		if failure != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE prerolls SET video_state=?, video_problem=?, thumb_ready=0,
				duration_ms=0, width=0, height=0, bitrate_kbps=0, size_bytes=0 WHERE seq=?`,
				StateFailed, failure, j.seq); err != nil {
				return err
			}
		} else {
			installedVideo = true
			if thumbReady {
				installedThumb = os.Rename(thumb, thumbPath) == nil
				if !installedThumb {
					if _, err := tx.ExecContext(ctx, `UPDATE prerolls SET thumb_ready=0 WHERE seq=?`, j.seq); err != nil {
						_ = os.Remove(videoPath)
						return err
					}
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		if installedVideo {
			_ = os.Remove(videoPath)
		}
		if installedThumb {
			_ = os.Remove(thumbPath)
		}
		return err
	}
	s.invalidate()
	if s.ownsUpload(j) {
		_ = os.Remove(j.input)
	}
	return nil
}

func (s *Service) convert(ctx context.Context, j job, part, thumb string) videoUpdate {
	input := j.input
	failed := func(problem string) videoUpdate { return videoUpdate{state: StateFailed, problem: problem} }
	pctx, cancel := context.WithTimeout(ctx, time.Minute)
	info, err := s.conv.Probe(pctx, input)
	cancel()
	if err != nil || info == nil || info.Video() == nil {
		return failed(ProblemUnreadable)
	}
	if info.Duration <= 0 {
		return failed(ProblemUnreadable)
	}
	if info.Duration > MaxDuration {
		return failed(ProblemTooLong)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	err = s.conv.Convert(cctx, input, part, info)
	cancel()
	if err != nil {
		_ = os.Remove(part)
		if ctx.Err() == nil {
			s.log.Warn("convert pre-roll", "preroll", j.seq, "err", err)
		}
		return failed(ProblemConvertFailed)
	}
	pctx, cancel = context.WithTimeout(ctx, time.Minute)
	out, err := s.conv.Probe(pctx, part)
	cancel()
	st, serr := os.Stat(part)
	if err != nil || out == nil || out.Video() == nil || serr != nil || !st.Mode().IsRegular() || st.Size() == 0 || out.Duration <= 0 {
		return failed(ProblemConvertFailed)
	}
	if out.Duration > MaxDuration {
		return failed(ProblemTooLong)
	}
	tctx, cancel := context.WithTimeout(ctx, time.Minute)
	if err := s.conv.Thumbnail(tctx, part, thumb, min(out.Duration/3, 5*time.Second)); err != nil {
		_ = os.Remove(thumb)
	}
	cancel()
	vid := out.Video()
	bitrate := out.BitrateKbps
	if bitrate <= 0 && out.Duration > 0 {
		bitrate = int(st.Size() * 8 / 1000 / int64(max(out.Duration/time.Second, 1)))
	}
	return videoUpdate{
		state: StateReady, durationMs: out.Duration.Milliseconds(), width: vid.Width, height: vid.Height,
		bitrate: bitrate, size: st.Size(),
	}
}

// FFmpeg converts with the bundled FFmpeg (internal/transcode discovery).
type FFmpeg struct {
	OperatorPolicy operatorpolicy.Policy
	// Path returns the ffmpeg executable; "" means unavailable.
	Path func() string
	// ProbeFunc reads media info (the transcoder's ffprobe).
	ProbeFunc func(ctx context.Context, input string) (*core.MediaInfo, error)
}

// Probe implements Converter.
func (f FFmpeg) Probe(ctx context.Context, path string) (*core.MediaInfo, error) {
	if f.ProbeFunc == nil {
		return nil, errors.New("prerolls: no prober")
	}
	return f.ProbeFunc(ctx, path)
}

func (f FFmpeg) bin() (string, error) {
	if f.Path == nil {
		return "", errors.New("prerolls: ffmpeg not found")
	}
	p := f.Path()
	if p == "" {
		return "", errors.New("prerolls: ffmpeg not found")
	}
	return p, nil
}

// convertArgs builds the conversion command. A clip without audio gets a
// silent stereo track so every client sees the same stream layout.
func convertArgs(in, out string, info *core.MediaInfo) []string {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y", "-i", in}
	hasAudio := false
	for _, st := range info.Streams {
		if st.Type == "audio" {
			hasAudio = true
			break
		}
	}
	if !hasAudio {
		args = append(args, "-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=48000")
	}
	args = append(args, "-map", "0:v:0")
	if hasAudio {
		args = append(args, "-map", "0:a:0")
	} else {
		args = append(args, "-map", "1:a:0", "-shortest")
	}
	return append(args,
		"-t", strconv.Itoa(int(MaxDuration/time.Second)),
		"-vf", "scale=w='min(1920,iw)':h='min(1080,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2,format=yuv420p",
		"-c:v", "libx264", "-profile:v", "high", "-level:v", "4.1", "-preset", "medium", "-crf", "20",
		"-maxrate", "12M", "-bufsize", "24M",
		"-c:a", "aac", "-ac", "2", "-ar", "48000", "-b:a", "192k",
		"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
		"-movflags", "+faststart", "-f", "mp4", out)
}

// Convert implements Converter.
func (f FFmpeg) Convert(ctx context.Context, in, out string, info *core.MediaInfo) error {
	if err := f.OperatorPolicy.Require(operatorpolicy.VideoEncode); err != nil {
		return err
	}
	bin, err := f.bin()
	if err != nil {
		return err
	}
	return run(ctx, bin, convertArgs(in, out, info))
}

// Thumbnail implements Converter.
func (f FFmpeg) Thumbnail(ctx context.Context, in, out string, at time.Duration) error {
	bin, err := f.bin()
	if err != nil {
		return err
	}
	return run(ctx, bin, []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-ss", strconv.FormatFloat(at.Seconds(), 'f', 3, 64), "-i", in, "-frames:v", "1",
		"-vf", "scale=w='min(640,iw)':h=-2", "-q:v", "4", "-f", "image2", "-c:v", "mjpeg", out})
}

func run(ctx context.Context, bin string, args []string) error {
	cmd := mediaproc.CommandContext(ctx, mediaproc.EncodeTimeout, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
