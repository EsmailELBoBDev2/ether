package ratings

// Source describes a score Ether can show on a poster.
type Source struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Mark  string `json:"mark"`
}

var posterSources = []struct {
	Source
	omdb, mdblist bool
}{
	{Source{"tmdb", "TMDB", "TMDB"}, false, true},
	{Source{"imdb", "IMDb", "IMDb"}, true, true},
	{Source{"tomatoes", "Rotten Tomatoes critics", "RT"}, true, true},
	{Source{"popcorn", "Rotten Tomatoes audience", "RT Audience"}, false, true},
	{Source{"metacritic", "Metacritic", "MC"}, true, true},
	{Source{"trakt", "Trakt", "Trakt"}, false, true},
	{Source{"letterboxd", "Letterboxd", "LB"}, false, true},
}

func PosterSources(cfg Settings, catalogue bool) []Source {
	omdb := cfg.Enabled && ((cfg.Provider == "omdb" && cfg.APIKey != "") ||
		(cfg.BackupProvider == "omdb" && cfg.BackupAPIKey != ""))
	mdblist := cfg.Enabled && ((cfg.Provider == "mdblist" && cfg.APIKey != "") ||
		(cfg.BackupProvider == "mdblist" && cfg.BackupAPIKey != ""))
	out := make([]Source, 0, len(posterSources))
	for i, src := range posterSources {
		if (i == 0 && catalogue) || (omdb && src.omdb) || (mdblist && src.mdblist) {
			out = append(out, src.Source)
		}
	}
	return out
}

func PosterMark(id string) string {
	for _, src := range posterSources {
		if src.ID == id {
			return src.Mark
		}
	}
	return ""
}
