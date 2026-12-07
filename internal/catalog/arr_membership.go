package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func arrLibrarySource(f core.Filter) string {
	if len(f.CatalogueSources) == 1 && core.IsArrCatalogueSource(f.CatalogueSources[0]) {
		return f.CatalogueSources[0]
	}
	return ""
}

// arrDownloadedSQL reads the same snapshot as the Arr playback source. The
// source and title key narrow the lookup before any file metadata is decoded.
func (c *Catalog) arrDownloadedSQL(alias string) string {
	return c.arrDownloadedFromSQL(alias, "?")
}

func (c *Catalog) arrDownloadedFromSQL(alias, source string) string {
	d := store.DialectOf(c.db)
	movie := "CAST(" + store.JSONText(d, "a.data", "hasFile") + " AS TEXT) IN ('1','true')"
	count := "json_extract(a.data,'$.statistics.episodeFileCount')"
	files := "json_each(a.data,'$.etherEpisodePaths') af"
	file := "af.value"
	if d == store.Postgres {
		count = "(a.data::jsonb->'statistics'->>'episodeFileCount')::bigint"
		files = "jsonb_array_elements(a.data::jsonb->'etherEpisodePaths') af(value)"
	}
	season := store.JSONInt(d, file, "season")
	episode := store.JSONInt(d, file, "episode")
	tvdb := "COALESCE(" + store.JSONInt(d, file, "tvdbId") + ",0)"
	identityMatch := " FROM catalog_titles ae WHERE ae.type='episode' AND ae.show_key=" + alias + ".show_key AND " + tvdb + ">0 AND ae.tvdb=" + tvdb
	matchingSeason := "(" + alias + ".type='season' AND " + alias + ".season=COALESCE((SELECT ae.season" + identityMatch + " ORDER BY ae.key LIMIT 1)," + season + "))"
	matchingEpisode := "(" + alias + ".type='episode' AND ((" + tvdb + ">0 AND " + tvdb + "=" + alias + ".tvdb) OR (" +
		season + "=" + alias + ".season AND " + episode + "=" + alias + ".episode AND (" + alias + ".tvdb=0 OR " + tvdb + "=0)" +
		" AND NOT EXISTS (SELECT 1" + identityMatch + "))))"
	hasChildFile := "EXISTS (SELECT 1 FROM " + files + " WHERE " + matchingSeason + " OR " + matchingEpisode + ")"
	parentKey := "CASE WHEN " + alias + ".type IN ('season','episode') THEN " + alias + ".show_key ELSE " + alias + ".key END"
	return "EXISTS (SELECT 1 FROM arr_titles a WHERE a.source_id=" + source + " AND a.key=" + parentKey + " AND (" +
		"(" + alias + ".type='movie' AND " + movie + ") OR " +
		"(" + alias + ".type='show' AND " + count + ">0) OR " +
		"(" + alias + ".type IN ('season','episode') AND " + hasChildFile + ")))"
}

// ArrLibraryDownloaded permits direct detail and playback for media in an
// Arr library, even when the caller only has a title key. Browse and search
// still evaluate their own library scope before returning results.
func (c *Catalog) ArrLibraryDownloaded(ctx context.Context, key core.RatingKey) bool {
	d := store.DialectOf(c.db)
	source := "json_extract(l.sources,'$[0]')"
	length := "json_array_length(l.sources)"
	if d == store.Postgres {
		source = "(l.sources::jsonb->>0)"
		length = "jsonb_array_length(l.sources::jsonb)"
	}
	downloaded := c.arrDownloadedFromSQL("t", source)
	var one int
	return c.db.QueryRowContext(ctx, "SELECT 1 FROM catalog_titles t WHERE t.key=? AND t.adult=0 AND EXISTS "+
		"(SELECT 1 FROM libraries l WHERE l.deleted=0 AND l.source='catalogue' AND "+length+"=1 AND "+source+" LIKE 'arr:%' AND "+downloaded+")", key).Scan(&one) == nil
}

// ArrChildren lists the mirrored children reported downloaded by the supplied
// sources. Parent metadata may use the normal read path, but file state is
// always taken from the synced snapshot.
func (c *Catalog) ArrChildren(ctx context.Context, parent core.Title, recursive bool, sources []string) ([]core.Title, error) {
	kind := core.TypeSeason
	show := parent.Key
	if parent.Type == core.TypeSeason || recursive {
		kind = core.TypeEpisode
	}
	if parent.Type == core.TypeSeason {
		show = parent.ShowKey
	}
	where := "t.show_key=? AND t.type=? AND t.adult=0"
	args := []any{show, kind}
	if parent.Type == core.TypeSeason {
		where += " AND t.season=?"
		args = append(args, parent.Season)
	}
	downloaded := make([]string, 0, len(sources))
	for _, source := range sources {
		downloaded = append(downloaded, c.arrDownloadedSQL("t"))
		args = append(args, source)
	}
	return c.queryPagedTitles(ctx, "SELECT "+prefixedCols("t")+" FROM catalog_titles t WHERE "+where+
		" AND ("+strings.Join(downloaded, " OR ")+") ORDER BY t.season,t.episode,t.key", args...)
}
