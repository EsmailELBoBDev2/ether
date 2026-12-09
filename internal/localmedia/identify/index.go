package identify

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// index holds one Identify call's view of a root.
type index struct {
	opts        Options
	entries     []Entry // normalised
	byDir       map[string][]Entry
	nfoByDir    map[string][]Entry
	nfoCache    map[string]nfoData
	searchCache map[searchKey][]Candidate
	subsByKey   map[string][]Sidecar // dir + "\x00" + lower video stem -> sidecars
	subsFolder  map[string][]subFile // dir of a Subs folder's parent -> files inside
}

type subFile struct {
	rel      string
	subDir   string // "" for Subs/file, else the Subs/<episode>/ component
	nameStem string
}

func newIndex(entries []Entry, opts Options) *index {
	ix := &index{
		opts:        opts,
		byDir:       map[string][]Entry{},
		nfoByDir:    map[string][]Entry{},
		nfoCache:    map[string]nfoData{},
		searchCache: map[searchKey][]Candidate{},
		subsByKey:   map[string][]Sidecar{},
		subsFolder:  map[string][]subFile{},
	}
	if ix.opts.Arr == nil {
		ix.opts.Arr = map[string]ArrInfo{}
	} else {
		// Normalise Arr keys the same way as paths.
		norm := make(map[string]ArrInfo, len(ix.opts.Arr))
		for k, v := range ix.opts.Arr {
			norm[normalizePath(k)] = v
		}
		ix.opts.Arr = norm
	}
	for _, e := range entries {
		e.RelPath = normalizePath(e.RelPath)
		ix.entries = append(ix.entries, e)
		ix.byDir[dirOf(e.RelPath)] = append(ix.byDir[dirOf(e.RelPath)], e)
		if e.Kind == KindNFO || extOf(baseOf(e.RelPath)) == "nfo" {
			ix.nfoByDir[dirOf(e.RelPath)] = append(ix.nfoByDir[dirOf(e.RelPath)], e)
		}
	}
	ix.indexSubtitles()
	return ix
}

func (ix *index) indexSubtitles() {
	for _, e := range ix.entries {
		if !isSubtitleFile(e.RelPath, e.Kind) || extOf(baseOf(e.RelPath)) == "idx" {
			continue
		}
		dir := dirOf(e.RelPath)
		comps := splitPath(dir)
		// Subs/, Subtitles/, Sub/ folders: the videos live one level up;
		// scene packs add one more level named after the episode stem.
		if len(comps) > 0 && isSubsFolder(comps[len(comps)-1]) {
			parent := strings.Join(comps[:len(comps)-1], "/")
			ix.subsFolder[parent] = append(ix.subsFolder[parent], subFile{rel: e.RelPath, nameStem: stemOf(baseOf(e.RelPath))})
			continue
		}
		if len(comps) > 1 && isSubsFolder(comps[len(comps)-2]) {
			parent := strings.Join(comps[:len(comps)-2], "/")
			ix.subsFolder[parent] = append(ix.subsFolder[parent], subFile{
				rel: e.RelPath, subDir: comps[len(comps)-1], nameStem: stemOf(baseOf(e.RelPath)),
			})
			continue
		}
		base := subtitleBase(e.RelPath)
		key := dir + "\x00" + strings.ToLower(base)
		ix.subsByKey[key] = append(ix.subsByKey[key], parseSubtitleName(e.RelPath, base))
	}
}

func isSubsFolder(c string) bool {
	switch strings.ToLower(c) {
	case "subs", "sub", "subtitles", "subtitle":
		return true
	}
	return false
}

// sidecarsFor returns the subtitles belonging to one video entry.
func (ix *index) sidecarsFor(rel string) []Sidecar {
	dir := dirOf(rel)
	stem := stemOf(baseOf(rel))
	var out []Sidecar
	out = append(out, ix.subsByKey[dir+"\x00"+strings.ToLower(stem)]...)
	for _, sf := range ix.subsFolder[dir] {
		if sf.subDir != "" {
			// Subs/<episode name>/2_English.srt
			if strings.EqualFold(stemOf(sf.subDir), stem) || strings.EqualFold(sf.subDir, baseOf(rel)) {
				out = append(out, parseSubtitleName(sf.rel, ""))
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(sf.nameStem), strings.ToLower(stem)) {
			out = append(out, parseSubtitleName(sf.rel, stem))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out
}

// item is one unit to identify: a single video/disc, or a stacked set.
type item struct {
	rel   string // representative (first part)
	parts []string
	disc  bool
}

func (ix *index) collectItems() []item {
	type group struct {
		parts []struct {
			rel string
			num int
		}
		disc bool
	}
	groups := map[string]*group{}
	var order []string
	add := func(key, rel string, num int, disc bool) {
		g, ok := groups[key]
		if !ok {
			g = &group{disc: disc}
			groups[key] = g
			order = append(order, key)
		}
		g.parts = append(g.parts, struct {
			rel string
			num int
		}{rel, num})
	}
	for _, e := range ix.entries {
		switch e.Kind {
		case KindDisc:
			add("disc\x00"+e.RelPath, e.RelPath, 0, true)
		case KindVideo, KindStrm:
			stem := stemOf(baseOf(e.RelPath))
			base, num, isPart := splitPart(stem)
			if isPart && base != "" {
				add("part\x00"+dirOf(e.RelPath)+"\x00"+strings.ToLower(base), e.RelPath, num, false)
			} else {
				add("one\x00"+e.RelPath, e.RelPath, 0, false)
			}
		}
	}
	var items []item
	for _, key := range order {
		g := groups[key]
		// A "part" group with a single file is just that file (a film
		// genuinely named "… Part 1" with no Part 2 next to it).
		sort.Slice(g.parts, func(i, j int) bool {
			if g.parts[i].num != g.parts[j].num {
				return g.parts[i].num < g.parts[j].num
			}
			return g.parts[i].rel < g.parts[j].rel
		})
		it := item{rel: g.parts[0].rel, disc: g.disc}
		if len(g.parts) > 1 {
			for _, p := range g.parts {
				it.parts = append(it.parts, p.rel)
			}
		}
		items = append(items, it)
	}
	return items
}

// folderContext describes the folders above an item.
type folderContext struct {
	dirComps     []string // components of the item's directory
	season       int      // -1 when no season folder
	seasonAt     int      // index of the season component, -1
	titleFolder  string   // relpath of the title folder ("" = root)
	titleName    string   // parsed title text of that folder
	titleYear    int
	extraType    string // set when inside an extras folder
	extraOwnerAt int    // index of the extras component, -1
}

func contextFor(rel string, disc bool) folderContext {
	fc := folderContext{season: -1, seasonAt: -1, extraOwnerAt: -1}
	comps := splitPath(dirOf(rel))
	if disc {
		// A disc entry's relpath is the disc folder itself; its own
		// name joins the context unless it is just BDMV/VIDEO_TS.
		name := baseOf(rel)
		upper := strings.ToUpper(name)
		if upper != "BDMV" && upper != "VIDEO_TS" && !strings.HasSuffix(strings.ToLower(name), ".iso") {
			comps = append(comps, name)
		} else if strings.HasSuffix(strings.ToLower(name), ".iso") {
			// .iso files are files: relpath's dir is the context.
		}
	}
	fc.dirComps = comps
	for i, c := range comps {
		if et, ok := extrasFolders[strings.ToLower(c)]; ok && i == len(comps)-1 {
			fc.extraType = et
			fc.extraOwnerAt = i
		}
		if s, ok := seasonFolderOf(c, i); ok {
			fc.season, fc.seasonAt = s, i
		}
	}
	// Title folder: above the season folder when there is one, above
	// the extras folder for extras, else the item's own folder.
	titleAt := len(comps) - 1
	if fc.extraOwnerAt >= 0 {
		titleAt = fc.extraOwnerAt - 1
	} else if fc.seasonAt >= 0 {
		titleAt = fc.seasonAt - 1
	}
	if titleAt >= 0 {
		fc.titleFolder = strings.Join(comps[:titleAt+1], "/")
		fc.titleName, fc.titleYear = titleYearFromName(comps[titleAt])
	}
	return fc
}

// identifyItem produces the Proposal for one item.
func (ix *index) identifyItem(ctx context.Context, it item) (Proposal, error) {
	rel := it.rel
	fc := contextFor(rel, it.disc)
	p := Proposal{RelPath: rel, Season: -1, Source: "none", Parts: it.parts}

	nameForParse := stemOf(baseOf(rel))
	if it.disc {
		nameForParse = baseOf(rel)
		if up := strings.ToUpper(nameForParse); up == "BDMV" || up == "VIDEO_TS" {
			nameForParse = baseOf(dirOf(rel))
		}
		nameForParse = stemOf(nameForParse) // drop .iso
	}
	// For a stacked set parse the shared base, not "… cd1".
	if len(it.parts) > 0 {
		if base, _, ok := splitPart(nameForParse); ok {
			nameForParse = base
		}
	}

	parsed := parseStem(nameForParse, fc.titleName, fc.titleYear, fc.season)
	p.Title, p.Year = parsed.Title, parsed.Year
	p.Season, p.Episodes, p.Absolute, p.AirDate = parsed.Season, parsed.Episodes, parsed.Absolute, parsed.AirDate
	p.Edition = parsed.Edition
	p.Sidecars = ix.sidecarsFor(rel)

	// Extras are never matched as their own movie. Arr does not manage
	// extras either, so this comes first.
	if fc.extraType != "" || extraFromSuffix(stemOf(baseOf(rel))) != "" {
		p.Kind = KindExtra
		p.ExtraType = fc.extraType
		if p.ExtraType == "" {
			p.ExtraType = extraFromSuffix(stemOf(baseOf(rel)))
		}
		// Owner is the title folder: the folder above the extras
		// folder, so extras are shared across editions of the title.
		p.ExtraOf = fc.titleFolder
		p.Confidence = 1
		return p, nil
	}

	// 1. Arr: authoritative. No parsing-based identity, no search.
	if arr, ok := ix.opts.Arr[rel]; ok {
		return ix.arrProposal(p, arr, parsed), nil
	}
	for _, part := range it.parts {
		if arr, ok := ix.opts.Arr[part]; ok {
			return ix.arrProposal(p, arr, parsed), nil
		}
	}

	// Kind from signals gathered so far.
	if parsed.IsTV {
		p.Kind = KindEpisode
	} else {
		p.Kind = KindMovie
	}

	// 2. ID tags, nearest name first: file, then title folder, then
	// the remaining folder chain inside-out.
	var ids IDs
	ids.merge(parseIDTags(baseOf(rel)))
	for i := len(fc.dirComps) - 1; i >= 0; i-- {
		ids.merge(parseIDTags(fc.dirComps[i]))
	}
	if !ids.empty() {
		p.Candidates = []Candidate{{IDs: ids, Title: parsed.Title, Year: parsed.Year, Kind: searchKind(parsed), Score: 1}}
		p.Confidence, p.Source = 1, "tag"
		ix.finishEpisodeNumbers(&p, parsed, ids)
		ix.setVersionGroup(&p, parsed, fc)
		return p, nil
	}

	// 3. NFO.
	if nd, ok := ix.nfoFor(it, fc, parsed); ok && nd.HasIDs {
		p.Candidates = []Candidate{{IDs: nd.IDs, Title: parsed.Title, Year: parsed.Year, Kind: searchKind(parsed), Score: 1}}
		p.Confidence, p.Source = 1, "nfo"
		if nd.Season >= 0 {
			p.Season = nd.Season
		}
		if nd.Episode >= 0 && len(p.Episodes) == 0 {
			p.Episodes = []int{nd.Episode}
			p.Kind = KindEpisode
		}
		if nd.Aired != "" && p.AirDate == "" {
			p.AirDate = nd.Aired
		}
		ix.finishEpisodeNumbers(&p, parsed, nd.IDs)
		ix.setVersionGroup(&p, parsed, fc)
		return p, nil
	}

	// 4. Parse + scored search.
	cands, err := ix.search(ctx, parsed)
	if err != nil {
		return Proposal{}, err
	}
	p.Candidates = cands
	p.Source = "parse+search"
	if len(cands) > 0 {
		p.Confidence = cands[0].Score
	}
	accepted := len(cands) > 0 && p.Confidence >= ConfidenceBar &&
		(len(cands) == 1 || cands[0].Score-cands[1].Score > 0.05 || sameIDs(cands[0].IDs, cands[1].IDs))

	looksLikeTitle := parsed.IsTV || parsed.MovieSignals
	if !accepted {
		if looksLikeTitle {
			p.NeedsLook = true
		} else {
			// No movie or TV signals and no confident match: a
			// personal item, keeping its folder chain.
			p.Kind = KindPersonal
			p.Title = cleanTitleText(nameForParse)
			p.PersonalPath = fc.dirComps
			p.Candidates = nil
			p.Confidence = 0
			p.Source = "none"
			return p, nil
		}
	}
	if accepted && len(cands) > 0 {
		ix.finishEpisodeNumbers(&p, parsed, cands[0].IDs)
	}
	ix.setVersionGroup(&p, parsed, fc)
	return p, nil
}

func searchKind(p parsedName) string {
	if p.IsTV {
		return "tv"
	}
	return "movie"
}

func sameIDs(a, b IDs) bool {
	return a == b && !a.empty()
}

func (ix *index) arrProposal(p Proposal, arr ArrInfo, parsed parsedName) Proposal {
	p.Source = "arr"
	p.Confidence = 1
	p.NeedsLook = false
	kind := arr.Kind
	if kind == "" {
		if arr.Season >= 0 || len(arr.Episodes) > 0 || len(arr.Absolute) > 0 || arr.AirDate != "" || parsed.IsTV {
			kind = KindEpisode
		} else {
			kind = KindMovie
		}
	}
	p.Kind = kind
	if arr.Season != 0 || kind == KindEpisode {
		p.Season = arr.Season
	}
	if len(arr.Episodes) > 0 {
		p.Episodes = arr.Episodes
	}
	if len(arr.Absolute) > 0 {
		p.Absolute = arr.Absolute
	}
	if arr.AirDate != "" {
		p.AirDate = arr.AirDate
	}
	if !arr.IDs.empty() {
		p.Candidates = []Candidate{{IDs: arr.IDs, Title: parsed.Title, Year: parsed.Year, Kind: searchKind(parsed), Score: 1}}
	}
	ix.finishEpisodeNumbers(&p, parsed, arr.IDs)
	return p
}

// finishEpisodeNumbers maps anime absolute numbers through the
// injected mapper. Without a mapper, absolute numbers stay absolute:
// they are never guessed into seasons.
func (ix *index) finishEpisodeNumbers(p *Proposal, parsed parsedName, ids IDs) {
	if len(p.Absolute) == 0 || ix.opts.AbsoluteMapper == nil {
		return
	}
	var eps []int
	season := -1
	for _, abs := range p.Absolute {
		s, e, ok := ix.opts.AbsoluteMapper(ids, abs)
		if !ok {
			return
		}
		if season == -1 {
			season = s
		} else if s != season {
			return // spans seasons; leave absolute untouched
		}
		eps = append(eps, e)
	}
	p.Season = season
	p.Episodes = eps
}

// setVersionGroup groups the files of one movie in one folder (4K and
// 1080p, Plex " - label" suffixes) under one key. Episodes and
// personal items get no group.
func (ix *index) setVersionGroup(p *Proposal, parsed parsedName, fc folderContext) {
	if p.Kind != KindMovie {
		return
	}
	key := releaseparse.NormalizeTitle(parsed.Title)
	if key == "" {
		return
	}
	// The accepted candidate's TMDB id is the stablest grouping when
	// two folders hold the same film under different name spellings.
	if len(p.Candidates) > 0 && p.Candidates[0].IDs.TMDB > 0 && !p.NeedsLook {
		p.VersionGroup = "tmdb:" + strconv.FormatInt(p.Candidates[0].IDs.TMDB, 10)
		return
	}
	p.VersionGroup = dirOf(p.RelPath) + "\x00" + key + "\x00" + strconv.Itoa(parsed.Year)
}

// nfoFor finds and parses the NFO that identifies an item: movie.nfo
// or <stem>.nfo beside a movie, tvshow.nfo in the show folder for an
// episode (plus the episode's own nfo for numbers). IDs from an
// episodedetails file are episode-level and are not used as show IDs.
func (ix *index) nfoFor(it item, fc folderContext, parsed parsedName) (nfoData, bool) {
	if ix.opts.ReadNFO == nil {
		return nfoData{}, false
	}
	read := func(rel string) (nfoData, bool) {
		if d, ok := ix.nfoCache[rel]; ok {
			return d, true
		}
		data, err := ix.opts.ReadNFO(rel)
		if err != nil {
			return nfoData{}, false
		}
		d := parseNFO(data)
		ix.nfoCache[rel] = d
		return d, true
	}
	find := func(dir, name string) (string, bool) {
		for _, e := range ix.nfoByDir[dir] {
			if strings.EqualFold(baseOf(e.RelPath), name) {
				return e.RelPath, true
			}
		}
		return "", false
	}

	dir := dirOf(it.rel)
	out := nfoData{Season: -1, Episode: -1}
	found := false
	if parsed.IsTV {
		// Episode nfo first for season/episode/aired numbers.
		if rel, ok := find(dir, stemOf(baseOf(it.rel))+".nfo"); ok {
			if d, ok := read(rel); ok && d.Root == "episodedetails" {
				out.Season, out.Episode, out.Aired = d.Season, d.Episode, d.Aired
				found = true
			}
		}
		// tvshow.nfo in the title folder (or the file's own folder for
		// flat layouts) carries the show IDs.
		for _, d := range []string{fc.titleFolder, dir} {
			if rel, ok := find(d, "tvshow.nfo"); ok {
				if nd, ok := read(rel); ok {
					out.IDs.merge(nd.IDs)
					out.HasIDs = !out.IDs.empty()
					found = true
					break
				}
			}
		}
		return out, found
	}
	// Movies and discs: <stem>.nfo, then movie.nfo, in the item's
	// folder (for a disc folder, inside it and beside it).
	dirs := []string{dir}
	if it.disc {
		dirs = []string{it.rel, dir}
	}
	names := []string{stemOf(baseOf(it.rel)) + ".nfo", "movie.nfo"}
	for _, d := range dirs {
		for _, n := range names {
			if rel, ok := find(d, n); ok {
				if nd, ok := read(rel); ok {
					return nd, true
				}
			}
		}
	}
	return nfoData{}, false
}
