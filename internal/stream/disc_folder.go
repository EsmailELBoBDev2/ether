package stream

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	discapi "github.com/braedonsaunders/ether/internal/disc"
	"github.com/braedonsaunders/ether/internal/iso"
)

// discFolder indexes a release's members by logical disc path. Opening a
// member defers planning its bytes until the engine needs that member.
type discFolder struct {
	names   []string
	display map[string]string
	open    func(context.Context, string) (*plan, error)
}

var dvdFolderFile = regexp.MustCompile(`^(?:VIDEO_TS|VTS_[0-9]{2}_[0-9])\.(?:IFO|VOB|BUP)$`)

func discPath(name string) (root, member string) {
	normalized := "/" + strings.ToUpper(strings.ReplaceAll(name, "\\", "/"))
	for _, dir := range []string{"/VIDEO_TS/", "/BDMV/"} {
		if at := strings.Index(normalized, dir); at >= 0 {
			return normalized[:at], normalized[at+1:]
		}
	}
	if path.Base(normalized) == normalized[1:] && dvdFolderFile.MatchString(normalized[1:]) {
		return "", "VIDEO_TS" + normalized
	}
	return "", ""
}

func (b *builder) attachPostedDisc(ctx context.Context, p *plan) {
	if len(p.vols) != 1 {
		return
	}
	root, selected := discPath(p.vols[0].Name())
	if !strings.HasSuffix(selected, ".VOB") && !strings.HasSuffix(selected, ".M2TS") {
		return
	}
	members := make(map[string]*postedFile)
	for _, pf := range b.rel.files {
		base, name := discPath(b.rel.stableFileName(pf))
		if base != root || !fs.ValidPath(name) || name == "." {
			continue
		}
		if members[name] != nil {
			return
		} // ambiguous disc root
		members[name] = pf
	}
	if len(members) == 0 || len(members) > 8192 {
		return
	}
	r, engine, priority, fetch := b.rel, b.e, b.prio, b.fo
	folder := &discFolder{names: make([]string, 0, len(members)), display: make(map[string]string, len(members))}
	folder.open = func(ctx context.Context, name string) (*plan, error) {
		pf := members[name]
		if pf == nil {
			return nil, fs.ErrNotExist
		}
		if pf == p.vols[0] {
			return p, nil
		}
		b := builder{rel: r, e: engine, prio: priority, fo: fetch}
		return b.planPlainRaw(ctx, pf)
	}
	for name, member := range members {
		folder.names = append(folder.names, name)
		display := strings.Split(strings.ReplaceAll(b.rel.stableFileName(member), "\\", "/"), "/")
		depth := strings.Count(name, "/") + 1
		if len(display) >= depth {
			folder.display[name] = strings.Join(display[len(display)-depth:], "/")
		} else {
			folder.display[name] = "VIDEO_TS/" + display[len(display)-1]
		}
	}
	if members["VIDEO_TS/VIDEO_TS.IFO"] != nil && strings.HasPrefix(selected, "VIDEO_TS/") {
		p.disc = &disc{folder: folder, an: &iso.Analysis{Menus: iso.Menus{Format: "dvd", FirstPlay: discapi.DVD, TopMenu: discapi.DVD}}}
	} else if members["BDMV/INDEX.BDMV"] != nil && strings.HasPrefix(selected, "BDMV/") {
		p.disc = &disc{folder: folder, an: &iso.Analysis{Menus: b.inspectPostedBluRay(ctx, folder)}}
	}
}

func (b *builder) inspectPostedBluRay(ctx context.Context, folder *discFolder) iso.Menus {
	index, err := folder.open(ctx, "BDMV/INDEX.BDMV")
	if err != nil {
		return iso.Menus{Format: "bluray"}
	}
	read := func(p *plan) planReader {
		return planReader{ctx: ctx, e: b.e, rel: b.rel, p: p, prio: b.prio, fo: b.fo}
	}
	indexReader := read(index)
	menus := iso.DetectBluRayMenus(indexReader.ReadAt, false)
	if menus.TopMenu == discapi.BDJ && menus.FirstPlay == discapi.BDJ {
		return menus
	}
	slices.Sort(folder.names)
	count := 0
	for _, name := range folder.names {
		if !strings.HasPrefix(name, "BDMV/PLAYLIST/") || !strings.HasSuffix(name, ".MPLS") {
			continue
		}
		if ctx.Err() != nil || count >= 32 {
			break
		}
		count++
		p, err := folder.open(ctx, name)
		if err != nil || p.size <= 0 || p.size > 128<<10 {
			continue
		}
		data := make([]byte, p.size)
		if _, err := read(p).ReadAt(data, 0); err != nil {
			continue
		}
		if playlist, err := iso.ParseMPLS(data); err == nil && playlist.InteractiveGraphics {
			return iso.DetectBluRayMenus(indexReader.ReadAt, true)
		}
	}
	return menus
}
