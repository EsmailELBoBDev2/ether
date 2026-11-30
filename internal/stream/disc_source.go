package stream

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	discapi "github.com/braedonsaunders/ether/internal/disc"
	"github.com/braedonsaunders/ether/internal/iso"
)

type discImage struct {
	ctx       context.Context
	e         *Engine
	rel       *release
	d         *disc
	releaseID string
	files     map[string]iso.File
	close     sync.Once
}

func (s *source) DiscMenus() iso.Menus {
	d := s.plan.disc
	if d == nil && s.plan.restored {
		d = s.rel.discRecovery.Load()
	}
	if d == nil {
		return iso.Menus{}
	}
	return d.an.Menus
}

func (s *source) OpenDisc(ctx, lifetime context.Context) (core.DiscMedia, error) {
	d := s.plan.disc
	if d == nil && s.plan.restored {
		ext := strings.ToLower(path.Ext(s.plan.name))
		if isISOName(s.plan.member) || ext == ".vob" || ext == ".m2ts" {
			var err error
			d, err = s.recoverDisc(ctx)
			if err != nil {
				return nil, err
			}
		}
	}
	if d == nil || d.an.Menus.Format == "" {
		return nil, discapi.ErrUnsupported
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.e.mu.Lock()
	defer s.e.mu.Unlock()
	if s.closed || s.e.closed || ctx.Err() != nil || lifetime.Err() != nil {
		return nil, core.ErrNotAvailable
	}
	s.rel.refs++
	image := &discImage{ctx: lifetime, e: s.e, rel: s.rel, d: d, releaseID: s.releaseID, files: make(map[string]iso.File, len(d.an.Files))}
	for _, file := range d.an.Files {
		image.files[strings.ToUpper(file.Path)] = file
	}
	return image, nil
}

// A legacy vault record can store only the main feature layout. Rebuild
// disc metadata on an explicit menu start and keep normal playback's plan.
func (s *source) recoverDisc(ctx context.Context) (*disc, error) {
	r := s.rel
	select {
	case r.planGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-r.planGate }()
	if d := r.discRecovery.Load(); d != nil {
		return d, nil
	}
	b := builder{e: s.e, rel: r, prio: core.PriorityLive, fo: fetchOpts{cacheID: s.releaseID}}
	p, err := b.build(ctx)
	if err != nil {
		return nil, err
	}
	if p.disc != nil {
		r.discRecovery.Store(p.disc)
	}
	return p.disc, nil
}

func (d *discImage) Close() error {
	d.close.Do(func() { d.e.release(d.rel) })
	return nil
}

func (d *discImage) reader(ctx context.Context) planReader {
	return planReader{ctx: core.WithStreamKey(ctx, d.rel), e: d.e, rel: d.rel, p: d.d.p, prio: core.PriorityLive, fo: fetchOpts{cacheID: d.releaseID}}
}

func (d *discImage) OpenImage(ctx context.Context) (discapi.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return newDiscFile(d.reader(d.ctx), d.d.p.name, d.d.p.size), nil
}

func (d *discImage) Open(ctx context.Context, name string) (discapi.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !fs.ValidPath(name) || name == "." {
		return nil, fs.ErrNotExist
	}
	f, found := d.files[strings.ToUpper(name)]
	if !found {
		return nil, fs.ErrNotExist
	}
	reader := discMemberReader{file: f, image: d.reader(d.ctx)}
	return newDiscFile(reader, f.Base(), f.Size), nil
}

type discMemberReader struct {
	file  iso.File
	image io.ReaderAt
}

func (r discMemberReader) ReadAt(p []byte, off int64) (int, error) {
	return r.file.ReadAt(r.image, p, off)
}

type discFile struct {
	*io.SectionReader
	info discFileInfo
}

func newDiscFile(r io.ReaderAt, name string, size int64) *discFile {
	return &discFile{SectionReader: io.NewSectionReader(r, 0, size), info: discFileInfo{name, size}}
}

func (f *discFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (*discFile) Close() error                 { return nil }

type discFileInfo struct {
	name string
	size int64
}

func (f discFileInfo) Name() string     { return f.name }
func (f discFileInfo) Size() int64      { return f.size }
func (discFileInfo) Mode() fs.FileMode  { return 0444 }
func (discFileInfo) ModTime() time.Time { return time.Time{} }
func (discFileInfo) IsDir() bool        { return false }
func (discFileInfo) Sys() any           { return nil }

func (d *discImage) Select(ctx context.Context, target discapi.PlaybackTarget) (core.MediaSource, error) {
	var files []isoFile
	var name string
	var err error
	switch {
	case target.DVD != nil && target.Playlist == nil && d.d.an.Menus.Format == "dvd":
		name, files, err = d.dvdFiles(target.DVD)
	case target.Playlist != nil && target.DVD == nil && d.d.an.Menus.Format == "bluray":
		name, files, err = d.playlistFiles(ctx, *target.Playlist)
	default:
		return nil, discapi.ErrInvalid
	}
	if err != nil {
		return nil, err
	}
	b := builder{rel: d.rel, e: d.e}
	p, err := b.isoPlan([]*disc{d.d}, name, files)
	if err != nil {
		return nil, err
	}
	d.e.mu.Lock()
	defer d.e.mu.Unlock()
	if d.e.closed || d.ctx.Err() != nil || ctx.Err() != nil {
		return nil, core.ErrNotAvailable
	}
	d.rel.refs++
	return newSource(d.e, d.rel, p, d.releaseID+"#"+name), nil
}

func (d *discImage) dvdFiles(t *discapi.DVDTarget) (string, []isoFile, error) {
	if t.VTS < 0 || t.VTS > 99 || t.LastSector < t.FirstSector || (!t.Menu && t.VTS == 0) {
		return "", nil, discapi.ErrInvalid
	}
	first := int64(t.FirstSector) * 2048
	left := (int64(t.LastSector) - int64(t.FirstSector) + 1) * 2048
	var files []isoFile
	part, last := 1, 9
	if t.Menu {
		part, last = 0, 0
	}
	for ; part <= last && left > 0; part++ {
		base := fmt.Sprintf("VTS_%02d_%d.VOB", t.VTS, part)
		if t.VTS == 0 {
			base = "VIDEO_TS.VOB"
		}
		f, ok := d.files["VIDEO_TS/"+base]
		if !ok {
			break
		}
		if first >= f.Size {
			first -= f.Size
			continue
		}
		size := min(left, f.Size-first)
		var extents []iso.Extent
		var skip = first
		var remaining = size
		for _, extent := range f.Extents {
			if skip >= extent.Length {
				skip -= extent.Length
				continue
			}
			length := min(remaining, extent.Length-skip)
			extents = append(extents, iso.Extent{Offset: extent.Offset + skip, Length: length})
			remaining -= length
			skip = 0
			if remaining == 0 {
				break
			}
		}
		if remaining != 0 {
			return "", nil, ErrCorrupt
		}
		files = append(files, isoFile{File: iso.File{Path: f.Path, Size: size, Extents: extents}})
		left -= size
		first = 0
	}
	if left != 0 {
		return "", nil, discapi.ErrInvalid
	}
	return fmt.Sprintf("dvd-vts%02d-%t-%d-%d.vob", t.VTS, t.Menu, t.FirstSector, t.LastSector), files, nil
}

func (d *discImage) playlistFiles(ctx context.Context, n int) (string, []isoFile, error) {
	if n < 0 || n > 99999 {
		return "", nil, discapi.ErrInvalid
	}
	base := fmt.Sprintf("%05d", n)
	f, ok := d.files["BDMV/PLAYLIST/"+base+".MPLS"]
	if !ok || f.Size <= 0 || f.Size > 4<<20 {
		return "", nil, fs.ErrNotExist
	}
	data := make([]byte, f.Size)
	if _, err := f.ReadAt(d.reader(ctx), data, 0); err != nil {
		return "", nil, err
	}
	pl, err := iso.ParseMPLS(data)
	if err != nil {
		return "", nil, err
	}
	files := make([]isoFile, 0, len(pl.PlayItems))
	for _, item := range pl.PlayItems {
		if path.Base(item.ClipName) != item.ClipName || item.OutTime <= item.InTime {
			return "", nil, discapi.ErrInvalid
		}
		f, ok := d.files["BDMV/STREAM/"+strings.ToUpper(item.ClipName)+".M2TS"]
		if !ok {
			return "", nil, fs.ErrNotExist
		}
		files = append(files, isoFile{File: f, inTicks: int64(item.InTime), durationTicks: int64(item.OutTime - item.InTime), timed: true})
	}
	if len(files) == 0 {
		return "", nil, discapi.ErrInvalid
	}
	return "playlist-" + base + ".m2ts", files, nil
}
