package identify

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// parsedName is what name parsing extracts from a file stem plus its
// folder context, before any search.
type parsedName struct {
	Title    string // movie title, or show title for an episode
	Year     int
	IsTV     bool
	Season   int // -1 when unknown
	Episodes []int
	Absolute []int
	AirDate  string
	Edition  string
	Height   int
	// MovieSignals is true when the name carries a year, scene/release
	// markers, or sits in a folder named like the file: evidence this
	// is meant to be a movie rather than a home video.
	MovieSignals bool
	AnimeStyle   bool
}

var (
	// Season folders: "Season 1", "Season 01", "Series 2", "Staffel 3",
	// "S01", "Specials", "Season 00". A bare 1-2 digit folder ("05")
	// counts only under a show folder (depth >= 1), so a movie folder
	// named "1942" or "300" is never a season.
	reSeasonFolder = regexp.MustCompile(`(?i)^(?:season|series|staffel|saison|temporada|s)\s*0*(\d{1,3})$`)
	reBareSeason   = regexp.MustCompile(`^0*(\d{1,2})$`)

	reSE         = regexp.MustCompile(`(?i)(?:^|[\s._\-(\[])(?:ep)?S(\d{1,4})E(\d{1,4})((?:\s*-?\s*E\s*\d{1,4}|\s*-\s*\d{1,4})*)`)
	reXEp        = regexp.MustCompile(`(?i)(?:^|[\s._\-(\[])(\d{1,2})x(\d{1,3})(?:$|[\s._\-)\]])`)
	reLoneXTitle = regexp.MustCompile(`(?i)^\d{1,3}x\d{1,3}$`)
	reDate       = regexp.MustCompile(`(?:^|[\s._\-])((?:19|20)\d{2})[-.](0[1-9]|1[0-2])[-.](0[1-9]|[12]\d|3[01])(?:$|[\s._\-])`)
	reYearPar    = regexp.MustCompile(`\((\d{4})\)`)
	reYearBare   = regexp.MustCompile(`(?:^|[\s._\-])((?:19|20)\d{2})(?:$|[\s._\-)\]])`)
	// Fansub / anime absolute: "[Group] Show - 101", "Show - 101 [1080p]".
	reFansubGroup = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*`)
	reAbsTail     = regexp.MustCompile(`[\s._]*[-–—][\s._]*(\d{1,4})\s*(?:v\d+)?\s*(?:\[|\(|$)`)
	reEpRangePart = regexp.MustCompile(`(?i)E?-?(\d{1,4})`)

	rePartSuffix = regexp.MustCompile(`(?i)[\s._\-]*(?:cd|dvd|disc|disk|part|pt)\s*[-._]?\s*(\d{1,2}|[a-d])$`)
	reQuality    = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|uhd|bluray|blu-ray|remux|webdl|web-dl|webrip|hdtv|dvdrip|x264|x265|h\.?264|h\.?265|hevc|av1)\b`)
)

// seasonFolderOf reports whether a folder component names a season.
// depth is the component's index in the path (0 = directly under root).
func seasonFolderOf(comp string, depth int) (int, bool) {
	c := strings.TrimSpace(comp)
	if strings.EqualFold(c, "specials") || strings.EqualFold(c, "special") {
		return 0, true
	}
	if m := reSeasonFolder.FindStringSubmatch(c); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n, true
	}
	if depth >= 1 {
		if m := reBareSeason.FindStringSubmatch(c); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n, true
		}
	}
	return -1, false
}

// extrasFolders maps a lower-cased folder name to its ExtraType.
var extrasFolders = map[string]string{
	"trailers":          "trailer",
	"trailer":           "trailer",
	"featurettes":       "featurette",
	"featurette":        "featurette",
	"behind the scenes": "behindthescenes",
	"deleted scenes":    "deleted",
	"interviews":        "interview",
	"scenes":            "scene",
	"shorts":            "short",
	"other":             "other",
	"extras":            "other",
	"extra":             "other",
}

// extraSuffixes are checked at the end of a file stem (Plex style).
var extraSuffixes = []struct{ suffix, typ string }{
	{"-behindthescenes", "behindthescenes"},
	{"-featurette", "featurette"},
	{"-trailer", "trailer"},
	{"-deleted", "deleted"},
	{"-interview", "interview"},
	{"-scene", "scene"},
	{"-short", "short"},
	{"-other", "other"},
}

// extraFromSuffix returns the extra type named by a stem suffix.
func extraFromSuffix(stem string) string {
	low := strings.ToLower(strings.Join(strings.FieldsFunc(stem, func(r rune) bool {
		return r == ' ' || r == '.' || r == '_'
	}), "-"))
	for _, e := range extraSuffixes {
		if strings.HasSuffix(low, e.suffix) {
			return e.typ
		}
	}
	return ""
}

// splitPart splits a stacked-part suffix (cd1, part 2, disc1, pt2, -a)
// off a stem, returning the shared base and the part number.
func splitPart(stem string) (base string, part int, ok bool) {
	m := rePartSuffix.FindStringSubmatchIndex(stem)
	if m == nil {
		return stem, 0, false
	}
	tok := stem[m[2]:m[3]]
	if n, err := strconv.Atoi(tok); err == nil {
		part = n
	} else {
		part = int(strings.ToLower(tok)[0]-'a') + 1
	}
	return strings.TrimRight(stem[:m[0]], " ._-"), part, true
}

// cleanTitleText turns a raw name fragment into a display/search
// title: tags removed, separators spaced, Radarr/Sonarr colon
// replacements (fullwidth colon, " - ") left readable.
func cleanTitleText(s string) string {
	s = stripTags(s)
	s = strings.ReplaceAll(s, "：", ": ")
	s = strings.ReplaceAll(s, "：", ": ")
	r := strings.NewReplacer(".", " ", "_", " ")
	s = r.Replace(s)
	s = strings.Trim(s, " -–—[]()")
	return strings.Join(strings.Fields(s), " ")
}

// titleYearFromFolder parses "Title (Year)" from a folder name.
func titleYearFromName(name string) (title string, year int) {
	clean := name
	if m := reYearPar.FindStringSubmatchIndex(clean); m != nil {
		year, _ = strconv.Atoi(clean[m[2]:m[3]])
		clean = clean[:m[0]]
	}
	return cleanTitleText(clean), year
}

// parseEpisodesFromStem extracts S/E, multi-episode ranges, 1x02 and
// date forms from a spaced stem. It returns the text before the match
// (the show title candidate) too.
func parseEpisodeMarker(stem string, folderSeason int) (season int, episodes []int, airDate, before string, ok bool) {
	season = -1
	if loc := reSE.FindStringSubmatchIndex(stem); loc != nil {
		season, _ = strconv.Atoi(stem[loc[2]:loc[3]])
		first, _ := strconv.Atoi(stem[loc[4]:loc[5]])
		episodes = []int{first}
		rest := ""
		if loc[6] >= 0 {
			rest = stem[loc[6]:loc[7]]
		}
		// "-E02", "E02", "-02": a range or a list. Expand a contiguous
		// range of at most 8 so E01-03 means 1,2,3.
		for _, pm := range reEpRangePart.FindAllStringSubmatch(rest, -1) {
			if n, err := strconv.Atoi(pm[1]); err == nil && n > 0 {
				episodes = append(episodes, n)
			}
		}
		if len(episodes) == 2 && episodes[1] > episodes[0] && episodes[1]-episodes[0] <= 8 &&
			strings.Contains(rest, "-") {
			firstEp, lastEp := episodes[0], episodes[1]
			full := []int{firstEp}
			for n := firstEp + 1; n <= lastEp; n++ {
				full = append(full, n)
			}
			episodes = full
		}
		return season, dedupe(episodes), "", stem[:loc[0]], true
	}
	if loc := reDate.FindStringSubmatchIndex(stem); loc != nil {
		airDate = stem[loc[2]:loc[3]] + "-" + stem[loc[4]:loc[5]] + "-" + stem[loc[6]:loc[7]]
		return -1, nil, airDate, stem[:loc[0]], true
	}
	if loc := reXEp.FindStringSubmatchIndex(stem); loc != nil {
		// "10x10" alone is a movie title, not season 10 episode 10: a
		// 1x02 marker needs a show title before it, or a season folder
		// around it, to count.
		if cleanTitleText(stem[:loc[0]]) != "" || folderSeason >= 0 {
			season, _ = strconv.Atoi(stem[loc[2]:loc[3]])
			ep, _ := strconv.Atoi(stem[loc[4]:loc[5]])
			return season, []int{ep}, "", stem[:loc[0]], true
		}
	}
	return -1, nil, "", "", false
}

func dedupe(in []int) []int {
	seen := map[int]bool{}
	out := in[:0]
	for _, n := range in {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// parseStem parses one file stem. folderTitle/folderYear and
// folderSeason carry the context of the folders above the file; for
// episodes the show folder beats the file name.
func parseStem(stem, folderTitle string, folderYear, folderSeason int) parsedName {
	p := parsedName{Season: -1}
	raw := stripTags(stem)

	// Edition: {edition-…} tag first, then releaseparse's name rules.
	p.Edition = parseEditionTag(stem)

	// Fansub group prefix marks anime style.
	work := raw
	if reFansubGroup.MatchString(work) {
		p.AnimeStyle = true
		work = reFansubGroup.ReplaceAllString(work, "")
	}

	info := releaseparse.Parse(raw)
	if p.Edition == "" {
		p.Edition = releaseparse.ParseEdition(raw)
		if p.Edition == "" {
			p.Edition = info.Edition
		}
	}
	p.Height = info.Height

	season, episodes, airDate, before, hasMarker := parseEpisodeMarker(work, folderSeason)
	// A lone "10x10" token is a title, not an episode marker, however
	// releaseparse reads it.
	loneXTitle := reLoneXTitle.MatchString(strings.TrimSpace(reYearPar.ReplaceAllString(work, "")))
	if !hasMarker && len(info.Episodes) > 0 && !loneXTitle {
		hasMarker = true
		episodes = info.Episodes
		if len(info.Seasons) > 0 {
			season = info.Seasons[0]
		}
	}
	if airDate == "" && info.AirDate != "" {
		airDate = info.AirDate
		hasMarker = true
	}
	if len(info.AbsoluteEpisodes) > 0 {
		p.Absolute = info.AbsoluteEpisodes
	}
	// Anime absolute tail: "Show - 101", possibly with [1080p] after.
	if !hasMarker && len(p.Absolute) == 0 {
		if loc := reAbsTail.FindStringSubmatchIndex(work); loc != nil {
			if n, err := strconv.Atoi(work[loc[2]:loc[3]]); err == nil && n > 0 {
				title := cleanTitleText(work[:loc[0]])
				// Only treat a trailing number as absolute when the
				// name is anime-styled or the number is beyond any
				// plausible year/sequel reading in a show folder.
				if p.AnimeStyle || folderSeason >= 0 || n > 100 {
					p.Absolute = []int{n}
					before = work[:loc[0]]
					_ = title
				}
			}
		}
	}

	isTV := hasMarker || len(p.Absolute) > 0 || folderSeason >= 0
	p.IsTV = isTV
	p.Season = season
	p.Episodes = episodes
	p.AirDate = airDate
	if p.Season < 0 && folderSeason >= 0 {
		p.Season = folderSeason
	}
	if p.AnimeStyle || releaseparse.AnimeReleaseStyle(raw, info) {
		p.AnimeStyle = true
	}

	// Title.
	switch {
	case isTV && folderTitle != "":
		// The show folder beats the file name for episodes.
		p.Title = folderTitle
		p.Year = folderYear
	case isTV:
		t := cleanTitleText(before)
		if t == "" {
			t = info.Title
		}
		// A year may sit in the "before" text: "Show (2013) S01E01".
		tt, y := titleYearFromName(t)
		p.Title, p.Year = tt, y
		if p.Year == 0 {
			p.Year = info.Year
		}
	default:
		// Clean-name movie path first: "Title (Year) [- label]".
		if m := reYearPar.FindStringSubmatchIndex(work); m != nil {
			p.Year, _ = strconv.Atoi(work[m[2]:m[3]])
			p.Title = cleanTitleText(work[:m[0]])
		} else if info.Title != "" {
			p.Title = info.Title
			p.Year = info.Year
		} else {
			p.Title = cleanTitleText(work)
		}
		if p.Title == "" && folderTitle != "" {
			p.Title, p.Year = folderTitle, folderYear
		}
		// Folder named exactly like the file (movie-per-folder layout)
		// is the stronger title source when the file adds only
		// quality labels after the folder's title.
		if folderTitle != "" && folderYear != 0 && p.Year == 0 {
			p.Year = folderYear
		}
	}
	// A 4-digit season from releaseparse on a date show is the year,
	// not a season.
	if p.Season > 1900 {
		p.Season = folderSeason
	}

	p.MovieSignals = p.Year > 0 || info.Source != "" || info.Height > 0 ||
		info.Group != "" || reQuality.MatchString(raw) ||
		(folderTitle != "" && releaseparse.NormalizeTitle(folderTitle) == releaseparse.NormalizeTitle(p.Title))
	return p
}
