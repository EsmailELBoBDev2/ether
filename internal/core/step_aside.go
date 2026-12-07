package core

// StepAsideHeld is an immutable snapshot of matched movies, shows, and episodes
// held across external servers configured to step aside.
type StepAsideHeld struct {
	Rev          uint64
	Movies       map[RatingKey]struct{}
	Episodes     map[RatingKey]struct{}
	Shows        []RatingKey
	EpisodeShows map[RatingKey]RatingKey
}

// StepAsideCompleteness finds which shows and seasons the connected servers
// hold in full. Specials do not keep an otherwise complete show visible.
func StepAsideCompleteness(held map[RatingKey]struct{}, airedByShow map[RatingKey][]RatingKey, includeAllocated bool) (map[RatingKey]struct{}, map[RatingKey]struct{}) {
	fullShows := make(map[RatingKey]struct{})
	fullSeasons := make(map[RatingKey]struct{})
	for showKey, eps := range airedByShow {
		if len(eps) == 0 {
			continue
		}
		var regTotal, regHeld int
		var specTotal, specHeld int
		seasonTotal := map[int]int{}
		seasonHeld := map[int]int{}
		for _, ep := range eps {
			if includeAllocated && ep.Allocated() {
				regTotal++
				if _, ok := held[ep]; ok {
					regHeld++
				}
				continue
			}
			season, epNum := ep.Season(), ep.Episode()
			if epNum <= 0 || season < 0 {
				continue
			}
			_, held := held[ep]
			seasonTotal[season]++
			if held {
				seasonHeld[season]++
			}
			if season > 0 {
				regTotal++
				if held {
					regHeld++
				}
			} else {
				specTotal++
				if held {
					specHeld++
				}
			}
		}
		if (regTotal > 0 && regHeld == regTotal) || (regTotal == 0 && specTotal > 0 && specHeld == specTotal) {
			fullShows[showKey] = struct{}{}
		}
		for season, total := range seasonTotal {
			if total > 0 && seasonHeld[season] == total {
				fullSeasons[SeasonKey(showKey.TMDB(), season)] = struct{}{}
			}
		}
	}

	return fullShows, fullSeasons
}
