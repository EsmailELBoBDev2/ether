package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

const arrLocalFileTimeout = 500 * time.Millisecond

func arrMediaTypeForSearch(t core.MediaType) (string, bool) {
	switch t {
	case core.TypeMovie:
		return string(core.TypeMovie), true
	case core.TypeEpisode:
		return string(core.TypeShow), true
	default:
		return "", false
	}
}

func arrPlaybackPath(item collections.ArrItem, season, episode int) string {
	if episode == 0 && item.HasFile {
		return collections.ArrFilePath(item.Path, item.MovieFile)
	}
	for _, file := range item.EpisodePaths {
		if file.Season == season && file.Episode == episode {
			return file.Path
		}
	}
	return ""
}

// Sonarr indexes TVDB's order, which can differ from the active catalogue
// order. Prefer the episode's provider ID when Ether has one.
func arrPlaybackCoordinates(item collections.ArrItem, req core.SearchRequest) (season, episode int) {
	if req.ArrEpisodeTVDB > 0 {
		for _, file := range item.EpisodePaths {
			if file.TVDB == req.ArrEpisodeTVDB {
				return file.Season, file.Episode
			}
		}
		for _, file := range item.EpisodePaths {
			if file.Season == req.Season && file.Episode == req.Episode && file.TVDB > 0 {
				return -1, -1 // same numbers, different episode ID
			}
		}
	}
	return req.Season, req.Episode
}

func arrFileGUID(row config.ArrIntegration, key core.RatingKey, season, episode int, raw string) string {
	return fmt.Sprintf("arr-file:%s:%s:%d:%d:%x", row.ID, key, season, episode,
		sha256.Sum256([]byte(arrMappingKey(row)+"\x00"+raw)))
}

func (a *App) arrFileByGUID(ctx context.Context, guid string) (config.ArrIntegration, string, error) {
	fields := strings.Split(guid, ":")
	if len(fields) != 6 || fields[0] != "arr-file" {
		return config.ArrIntegration{}, "", core.ErrNotAvailable
	}
	row, ok := a.arrConnection(fields[1])
	key, err := core.ParseRatingKey(fields[2])
	season, seasonErr := strconv.Atoi(fields[3])
	episode, episodeErr := strconv.Atoi(fields[4])
	if !ok || err != nil || seasonErr != nil || episodeErr != nil {
		return config.ArrIntegration{}, "", core.ErrNotAvailable
	}
	item, err := a.storedArrItem(ctx, row, key)
	if err != nil {
		return config.ArrIntegration{}, "", core.ErrNotAvailable
	}
	raw := arrPlaybackPath(item, season, episode)
	if arrFileGUID(row, key, season, episode, raw) != guid {
		return config.ArrIntegration{}, "", core.ErrNotAvailable
	}
	return row, raw, nil
}

func (a *App) openArrFile(ctx context.Context, guid string) (*os.File, error) {
	row, raw, err := a.arrFileByGUID(ctx, guid)
	if err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, arrLocalFileTimeout)
	defer cancel()
	f, err := a.checkArrFileContext(checkCtx, row, raw)
	if err != nil {
		return nil, core.ErrNotAvailable
	}
	if arrStreamLink(raw) || arrStreamLink(f.Name()) {
		_ = f.Close()
		return nil, core.ErrNotAvailable
	}
	return f, nil
}

// hasArrFile reports from the synced Arr snapshot, without touching the
// filesystem, whether the catalogue knows of a mapped Arr file for req.
func (a *App) hasArrFile(ctx context.Context, req core.SearchRequest) bool {
	if req.ArrTitleKey == 0 || req.ReleaseAliasesOnly || core.IsBackgroundCheck(ctx) || core.SpeculativeIndexerWork(ctx) {
		return false
	}
	wantMedia, ok := arrMediaTypeForSearch(req.Type)
	if !ok || a.cfg == nil || a.db == nil {
		return false
	}
	for _, row := range a.cfg.Read().ArrIntegrations {
		if row.Disabled || row.ArrPath == "" || row.EtherPath == "" || row.MediaType() != wantMedia {
			continue
		}
		_, item, err := a.storedArrPlaybackItem(ctx, row, req.ArrTitleKey)
		if err != nil {
			continue
		}
		season, episode := arrPlaybackCoordinates(item, req)
		if arrPlaybackPath(item, season, episode) != "" {
			return true
		}
	}
	return false
}

type arrLocalFileStat struct {
	fileName string
	size     int64
	strm     bool
	link     *url.URL
	ok       bool
}

func (a *App) inspectArrLocalFile(ctx context.Context, row config.ArrIntegration, raw string) arrLocalFileStat {
	checkCtx, cancel := context.WithTimeout(ctx, arrLocalFileTimeout)
	defer cancel()
	open := a.arrFileChecks.openFunc()
	readSTRM := a.arrDownloads != nil && !arrBackgroundFileCheck(ctx)
	ch := make(chan arrLocalFileStat, 1)
	go func() {
		f, err := open(row, raw)
		a.recordArrFileOpen(row, raw, f, err)
		if err != nil {
			ch <- arrLocalFileStat{}
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			ch <- arrLocalFileStat{}
			return
		}
		fileName, size := f.Name(), fi.Size()
		strm := arrStreamLink(raw) || arrStreamLink(filepath.Base(fileName))
		var link *url.URL
		if strm && size <= maxArrSTRMBytes && readSTRM {
			link, _ = readArrSTRM(f)
		}
		ch <- arrLocalFileStat{fileName: fileName, size: size, strm: strm, link: link, ok: true}
	}()
	select {
	case res := <-ch:
		return res
	case <-checkCtx.Done():
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			failed := unreachableArrFile{path: mappedArrHostPath(row, raw)}
			a.arrFileChecks.record(row, raw, failed)
			if a.log != nil {
				a.log.Debug("Mapped Arr file timed out", "connection", row.ID, "path", failed.path)
			}
		}
		return arrLocalFileStat{}
	}
}

func arrBackgroundFileCheck(ctx context.Context) bool {
	return core.IsBackgroundCheck(ctx) || core.SpeculativeIndexerWork(ctx)
}

func (a *App) arrLocalReleases(ctx context.Context, req core.SearchRequest) []core.Release {
	if req.ArrTitleKey == 0 || req.ReleaseAliasesOnly || core.IsBackgroundCheck(ctx) || core.SpeculativeIndexerWork(ctx) {
		return nil
	}
	wantMedia, ok := arrMediaTypeForSearch(req.Type)
	if !ok || a.cfg == nil || a.db == nil {
		return nil
	}
	var out []core.Release
	for _, row := range a.cfg.Read().ArrIntegrations {
		if row.Disabled || row.ArrPath == "" || row.EtherPath == "" || row.MediaType() != wantMedia {
			continue
		}
		key, item, err := a.storedArrPlaybackItem(ctx, row, req.ArrTitleKey)
		if err != nil {
			continue
		}
		season, episode := arrPlaybackCoordinates(item, req)
		raw := arrPlaybackPath(item, season, episode)
		if raw == "" || (arrBackgroundFileCheck(ctx) && arrStreamLink(raw)) {
			continue
		}
		st := a.inspectArrLocalFile(ctx, row, raw)
		if !st.ok || (arrBackgroundFileCheck(ctx) && st.strm) {
			continue
		}
		name, size := filepath.Base(st.fileName), st.size
		var grabID string
		if st.link != nil && a.arrDownloads != nil {
			if grabbed, owned, err := resolveArrSTRM(ctx, a, row.ID, st.link); owned && err == nil {
				grabID = grabbed.ID
			}
		}
		if st.strm {
			if size > maxArrSTRMBytes {
				a.arrFileChecks.record(row, raw, unreachableArrFile{path: st.fileName})
				continue
			}
			name = strings.TrimSuffix(name, filepath.Ext(name))
			size = 0
		}
		info := releaseparse.Parse(name)
		info.Title, info.Year = req.Title, req.Year
		category := 2000
		if req.Type == core.TypeEpisode {
			info.Seasons, info.Episodes = []int{req.Season}, []int{req.Episode}
			info.AirDate, info.FullSeason = "", false
			category = 5000
		}
		guid := arrFileGUID(row, key, season, episode, raw)
		out = append(out, core.Release{ID: fmt.Sprintf("arr:%x", sha256.Sum256([]byte(guid))), GUID: guid,
			Name: name, ArrGrabID: grabID, Indexer: row.Name, Protocol: "direct", Size: size, Info: info, Category: category,
			TitleIDs: req.IDs, TitleIDsEchoed: true, PubDate: time.Now(), Grabs: 1_000_000,
		})
	}
	return out
}

// arrTitleFileIssue checks the same mapped paths playback opens. A stream link
// can still fail later if its provider no longer serves the release.
func (a *App) arrTitleFileIssue(ctx context.Context, row config.ArrIntegration, item collections.ArrItem) string {
	if row.ArrPath == "" {
		return "mapping"
	}
	paths := []string{}
	if item.HasFile {
		paths = append(paths, arrPlaybackPath(item, 0, 0))
	}
	for _, file := range item.EpisodePaths {
		paths = append(paths, file.Path)
	}
	for _, raw := range paths {
		if ctx.Err() != nil {
			return ""
		}
		f, err := a.checkArrFileContext(ctx, row, raw)
		if err != nil {
			continue
		}
		if arrStreamLink(raw) || arrStreamLink(f.Name()) {
			link, linkErr := readArrSTRM(f)
			err = linkErr
			if err == nil {
				_, owned, resolveErr := resolveArrSTRM(ctx, a, row.ID, link)
				err = resolveErr
				if err == nil && ((owned && a.sources == nil) || (!owned && a.debrid == nil)) {
					err = core.ErrSourceUnavailable
				}
			}
		}
		_ = f.Close()
		if err == nil {
			return ""
		}
	}
	if len(paths) == 0 {
		return "unknown"
	}
	return "unreachable"
}
