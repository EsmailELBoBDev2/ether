package app

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// The upgrade guardrail on PostgreSQL, from the releases users run.
//
// The same rule as TestUpgradeFromReleaseWorkBeforeListeningIsConstant:
// before the server listens an upgrade may change the schema and nothing
// else. A PostgreSQL server's open runs every pending migration in one
// transaction, and each lock a step takes is held until it commits, so
// writers wait for the whole of it. Starting from the schema each release's
// own code created (testdata/release-postgres), with every table filled at
// one size and at ten times that size, every step of that transaction must
// read and write the same number of rows at both sizes
// (store.AccountPostgresWork counts them, index builds and table rewrites
// included). How long each step ran is reported, never asserted.

// releaseListenDebtPostgres names, per release, the steps known to still do
// work before the server listens that follows the library's size on
// PostgreSQL. The guard fails on any other step, and on a listed step that
// no longer grows, so the list only shrinks.
var releaseListenDebtPostgres = map[string][]string{
	// PostgreSQL runs every migration but the deferred index sets
	// (DeferPostgresIndexes) in the transaction before listening: these
	// create indexes on and backfill tables with rows there. SQLite runs the
	// same migrations after listening (store.OnlineUpgrade); PostgreSQL has
	// no such plan yet.
	"v0.4.1": {
		"agent/4", "arr_download/6", "arr_sync/5", "arr_sync/6", "arr_sync/7", "availability/17",
		"availability_console_reads/1", "availability_retention/5", "availability_retention/6",
		"availability_retention/7", "catalog/95", "catalog/97", "catalog/98", "catalog_browse_sort/5",
		"catalog_calendar_dates/3", "catalog_calendar_home/3", "catalog_console_evidence_probe/1",
		"catalog_console_evidence_probe/2", "catalog_episode_parent_order/1", "catalog_episode_seek/1",
		"catalog_episode_seek/2", "catalog_episode_seek/3", "catalog_episode_show_sort/3",
		"catalog_franchise_member_page/1", "catalog_latest_show_episode/1",
		"catalog_plex_client_cover/1", "catalog_plex_deck_window/1", "catalog_plex_deck_window/2",
		"catalog_plex_leaves/1", "catalog_plex_release_page/1", "catalog_season_read_index/1",
		"catalog_short_literal/1", "catalog_snapshot_candidates/1", "collections/34",
		"collections_addon_imports/4", "collections_release_counts/1", "collections_studio_order/1",
		"collections_studio_order/2", "emby_plugin_facet_ids/1", "episodeorder_home_positions/1",
		"favorites/5", "frontend_clients/2", "identity_links/2", "livetv/41", "livetv/42", "livetv/43",
		"livetv_channel_guid/1", "localmedia/25", "localmedia/26", "localmedia/31", "localmedia/32",
		"localmedia/33", "localmedia_plex_parts/1", "network_index_rule_keywords/1",
		"plex_playqueue_client/1", "plex_shelf_generations/3", "plugin_candidate_plex_parts/1",
		"pluginitems/73", "pluginitems/74", "pluginitems_release_browse/1", "problems/6", "problems/7",
		"published_collection_seek/1", "resolver/26", "sessions/15", "sessions_play_caps/4",
		"state_history_lifetime_order/1", "state_lastviewed/2", "state_playlist_items_occurrence/1",
		"state_playlist_listing/1", "state_playlists_viewer_order/1", "state_plex_deck/1",
		"state_plex_deck/2", "state_resume_order/2", "state_resume_series_window/1",
		"state_watch_completed_date/1", "stats/36", "stats/45", "stats_report_rollup/1", "variants/3",
		"vault/18", "vault/23", "vela_profiles/3",
	},
	"v0.4.0": {
		"agent/4", "arr_download/3", "arr_download/4", "arr_download/6", "arr_sync/5", "arr_sync/6",
		"arr_sync/7", "auditlog/2", "auth/11", "availability/10", "availability/17",
		"availability_console_reads/1", "availability_gate/4", "availability_retention/5",
		"availability_retention/6", "availability_retention/7", "catalog/91", "catalog/92", "catalog/93",
		"catalog/95", "catalog/97", "catalog/98", "catalog_air_date_lookup/1", "catalog_aired_counts/2",
		"catalog_browse_shuffle/1", "catalog_browse_sort/1", "catalog_browse_sort/4",
		"catalog_browse_sort/5", "catalog_bulk/3", "catalog_calendar_dates/1",
		"catalog_calendar_dates/2", "catalog_calendar_dates/3", "catalog_calendar_home/3",
		"catalog_console_evidence_probe/1", "catalog_console_evidence_probe/2",
		"catalog_episode_parent_order/1", "catalog_episode_seek/1", "catalog_episode_seek/2",
		"catalog_episode_seek/3", "catalog_episode_show_sort/3", "catalog_franchise_member_page/1",
		"catalog_latest_show_episode/1", "catalog_plex_client_cover/1", "catalog_plex_deck_window/1",
		"catalog_plex_deck_window/2", "catalog_plex_leaves/1", "catalog_plex_release_page/1",
		"catalog_season_read_index/1", "catalog_short_literal/1", "catalog_snapshot_candidates/1",
		"collections/33", "collections/34", "collections_addon_imports/4",
		"collections_release_counts/1", "collections_removed_refs/1", "collections_studio_order/1",
		"collections_studio_order/2", "emby_plugin_facet_ids/1", "episodeorder/3", "episodeorder/4",
		"episodeorder_home_positions/1", "favorites/5", "flows/4", "flows/5", "frontend_clients/2",
		"identity_links/2", "livetv/33", "livetv/34", "livetv/35", "livetv/37", "livetv/39", "livetv/41",
		"livetv/42", "livetv/43", "livetv_channel_guid/1", "livetv_dvr/7", "livetv_dvr/8",
		"livetv_dvr/9", "localmedia/12", "localmedia/13", "localmedia/15", "localmedia/16",
		"localmedia/20", "localmedia/24", "localmedia/25", "localmedia/26", "localmedia/31",
		"localmedia/32", "localmedia/33", "localmedia_plex_parts/1", "markers/5",
		"network_index_rule_keywords/1", "newznab/16", "notify_delivery_claim/1", "onair/8",
		"personalize/17", "plex/3", "plex_playqueue_client/1", "plex_shelf_generations/3",
		"plexwatch_pms/8", "plexwatch_pms/9", "plugin_candidate_plex_parts/1", "pluginitems/52",
		"pluginitems/53", "pluginitems/54", "pluginitems/55", "pluginitems/56", "pluginitems/58",
		"pluginitems/61", "pluginitems/68", "pluginitems/71", "pluginitems/73", "pluginitems/74",
		"pluginitems_release_browse/1", "prerolls_conversion/1", "prerolls_frequency/1", "problems/5",
		"problems/6", "problems/7", "published_collection_seek/1", "resolver/17", "resolver/26",
		"segcache/4", "sessions/15", "sessions_play_caps/3", "sessions_play_caps/4", "simkl_delivery/1",
		"simkl_delivery/2", "state/19", "state_history_lifetime_order/1", "state_history_projection/1",
		"state_lastviewed/2", "state_playlist_items_occurrence/1", "state_playlist_listing/1",
		"state_playlists_viewer_order/1", "state_plex_deck/1", "state_plex_deck/2",
		"state_resume_order/2", "state_resume_series_window/1", "state_watch_completed_date/1",
		"stats/25", "stats/27", "stats/30", "stats/31", "stats/32", "stats/34", "stats/36", "stats/45",
		"stats_peak_streams/1", "stats_report_rollup/1", "trakt/8", "trakt_title_match/1", "variants/3",
		"vault/18", "vault/23", "vault/8", "vault_arr_retention/1", "viewer_episode_push_page/1",
		"watchlist/13", "watchlist/16", "watchlist/17", "watchlist/18", "watchlist_episodes/3",
		"watchlist_source_snapshot/1", "watchlist_title_match/2", "xtream_vod/2",
	},
}

// postgresRowSlack is how many more rows a step may touch on the larger
// library without following its size: a step that reads a fixed number of
// rows (a settings row, a page of keys) reads the same number at both.
const postgresRowSlack = 64

// postgresSeedTimeout bounds one seed statement.
const postgresSeedTimeout = 60 * time.Second

func TestUpgradeFromReleaseWorkBeforeListeningIsConstantPostgres(t *testing.T) {
	dsn := os.Getenv(store.TestPostgresEnv)
	if dsn == "" {
		t.Skip("ETHER_TEST_POSTGRES is not set")
	}
	for _, release := range guardReleases {
		t.Run(release, func(t *testing.T) {
			small := releaseWorkBeforeListeningPostgres(t, dsn, release, 1)
			large := releaseWorkBeforeListeningPostgres(t, dsn, release, 10)
			if len(large) == 0 {
				t.Fatalf("upgrading a %s schema ran no migration before listening; the fixture no longer exercises the guard", release)
			}
			before := map[string]store.PostgresStepWork{}
			for _, step := range small {
				before[step.Step] = step
			}
			debt := map[string]bool{}
			for _, step := range releaseListenDebtPostgres[release] {
				debt[step] = true
			}
			var grown []string
			var smallRows, largeRows int64
			var smallHeld, largeHeld time.Duration
			for _, step := range small {
				smallRows += step.Rows
				smallHeld += step.Held
			}
			for _, step := range large {
				largeRows += step.Rows
				largeHeld += step.Held
				was, ok := before[step.Step]
				if !ok {
					t.Errorf("%s ran before listening on the larger library only", step.Step)
					continue
				}
				if step.Rows <= upgradeWorkFactor*was.Rows+postgresRowSlack {
					continue
				}
				if debt[step.Step] {
					t.Logf("known debt from %s: %s rows %d -> %d", release, step.Step, was.Rows, step.Rows)
					delete(debt, step.Step)
					continue
				}
				grown = append(grown, fmt.Sprintf("%s: rows %d -> %d, held %s -> %s", step.Step, was.Rows, step.Rows,
					was.Held.Round(time.Millisecond), step.Held.Round(time.Millisecond)))
			}
			for name := range debt {
				t.Errorf("%s no longer grows before listening from %s; remove it from releaseListenDebtPostgres", name, release)
			}
			t.Logf("before listening: %d steps; %d rows, held %s on the small library; %d rows, held %s on one ten times its size",
				len(large), smallRows, smallHeld.Round(time.Millisecond), largeRows, largeHeld.Round(time.Millisecond))
			longest := append([]store.PostgresStepWork(nil), large...)
			sort.Slice(longest, func(i, j int) bool { return longest[i].Held > longest[j].Held })
			for _, step := range longest[:min(len(longest), 12)] {
				t.Logf("| %s | %d rows | held %s |", step.Step, step.Rows, step.Held.Round(time.Millisecond))
			}
			if len(grown) != 0 {
				sort.Strings(grown)
				t.Fatalf("upgrading a %s schema did more work before the server listens on a larger library. Before the server listens an "+
					"upgrade may change the schema and nothing else; defer the index (deferredPostgresIndexes) or move the work to chunks "+
					"that run afterwards:\n%s", release, strings.Join(grown, "\n"))
			}
		})
	}
}

// releaseWorkBeforeListeningPostgres upgrades the release's schema, holding
// scale units of library, as a server opens it, and returns what each step
// of the migration transaction did.
func releaseWorkBeforeListeningPostgres(t *testing.T, dsn, release string, scale int) []store.PostgresStepWork {
	t.Helper()
	url := postgresSchemaURL(t, dsn)
	began := time.Now()
	releaseSchemaPostgres(t, url, release)
	created := time.Now()
	seedEveryTablePostgres(t, url, scale)
	seeded := time.Now()
	ctx, steps := store.AccountPostgresWork(context.Background())
	options := serverStoreOptions(true)
	options.URL, options.Logger = url, quietLog()
	db, _, err := store.OpenWith(ctx, options)
	if err != nil {
		t.Fatalf("size %d: upgrade: %v", scale, err)
	}
	defer db.Close()
	t.Logf("size %d: schema %s, seed %s, upgrade %s", scale, created.Sub(began).Round(time.Millisecond),
		seeded.Sub(created).Round(time.Millisecond), time.Since(seeded).Round(time.Millisecond))
	return steps()
}

// releaseSchemaPostgres creates, in the empty schema url selects, the schema
// the release's own code created.
func releaseSchemaPostgres(t *testing.T, url, release string) {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("testdata", "release-postgres", release+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db := openPostgresURL(t, url)
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The dump names pg_trgm's operator classes unqualified; the test
	// installs the extension in a schema of its own.
	if _, err := tx.ExecContext(ctx, `SELECT set_config('search_path', current_schema()||',ether_test_extensions', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(dump)); err != nil {
		t.Fatalf("create the %s schema: %v", release, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// guardPostgresColumn is a column the PostgreSQL seed writes.
type guardPostgresColumn struct {
	name, typ string
	category  byte // pg_type.typcategory
	key       bool // in the primary key or a unique index
	fallback  bool // has a default (or is an identity) the seed can leave to the table
}

// guardOverridesPostgres are guardOverrides in PostgreSQL's dialect.
var guardOverridesPostgres = map[string]map[string]string{
	"catalog_titles": {
		"type":     `(CASE i%4 WHEN 0 THEN 'movie' WHEN 1 THEN 'show' WHEN 2 THEN 'season' ELSE 'episode' END)`,
		"show_key": `(CASE WHEN i%4=0 THEN 0 ELSE 2000000000000000+i END)`,
		"adult":    "0",
	},
	"vault_releases":   {"kind": `(CASE i%2 WHEN 0 THEN 'usenet' ELSE 'torrent' END)`},
	"resolver_history": {"release_id": `'k'||lpad(i::text,7,'0')`},
	"state_history":    {"completed": "1"},
	"state_watch":      {"view_count": "1"},
	// The PostgreSQL shared settings are a document a migration reads.
	"clusterconfig_shared": {"doc": "'{}'"},
	"vela_skins":           {"kind": `(CASE i%2 WHEN 0 THEN 'pack' ELSE 'document' END)`},
	// A kind declares a numeric field its items' facets read.
	"plugin_kinds": {"decl": `'{"fields":[{"key":"n","type":"number"}]}'`},
	"sessions_source_offers": {
		"id": "2147483647+i", "namespace": "'sessions.source-offer'", "item_id": "i",
		"kind": `(CASE i%2 WHEN 0 THEN 'version' ELSE 'detail' END)`, "revision": `(CASE i%2 WHEN 0 THEN '' ELSE 'r'||i END)`,
	},
}

// seedEveryTablePostgres is seedEveryTable on PostgreSQL: rowsFor(table)
// times scale rows in every table of the schema url selects, values a
// function of the row's number. Unlike the SQLite seed it writes with the
// release's triggers and foreign keys off (session_replication_role): the
// release's PostgreSQL triggers write a few rows per row seeded, slowly
// (1,500 catalog_genres rows took 11 s), which would take hours at ten times
// the size, and every table they would fill is seeded directly. A table a
// statement cannot fill within postgresSeedTimeout is left empty and listed.
// Planner statistics are taken at the end.
func seedEveryTablePostgres(t *testing.T, url string, scale int) {
	t.Helper()
	ctx := context.Background()
	db := openPostgresURL(t, url)
	defer db.Close()
	tables := guardPostgresStrings(t, db, `SELECT c.relname FROM pg_class c WHERE c.relnamespace=to_regnamespace(current_schema())
		AND c.relkind IN ('r','p') AND NOT c.relispartition AND c.relname NOT IN ('schema_migrations','schema_migration_progress') ORDER BY c.relname`)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatalf("seed without triggers: %v", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = %d`, postgresSeedTimeout.Milliseconds())); err != nil {
		t.Fatal(err)
	}
	left := map[string]error{}
	for _, table := range tables {
		left[table] = nil
	}
	for round := 0; round < 4 && len(left) != 0; round++ {
		wrote := false
		for _, table := range tables {
			if _, ok := left[table]; !ok {
				continue
			}
			columns := guardPostgresColumns(t, tx, table)
			rows := guardTableRows
			if guardLibraryTables.MatchString(table) {
				rows = guardLibraryRows
			}
			tableBegan := time.Now()
			written, err := guardSeedTablePostgres(t, tx, table, columns, rows*scale)
			if took := time.Since(tableBegan); took > 2*time.Second && os.Getenv("ETHER_GUARD_SEED_TIMES") != "" {
				t.Logf("seed %s: %d rows in %s", table, written, took.Round(time.Millisecond))
			}
			// No error and no row: a one-row table that already has its
			// row (guardSeedTablePostgres).
			if err == nil || len(columns) == 0 {
				delete(left, table)
				wrote = wrote || written > 0
				continue
			}
			left[table] = err
		}
		if !wrote {
			break
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if scale == 1 && testing.Verbose() && len(left) != 0 {
		var empty []string
		for table, err := range left {
			empty = append(empty, fmt.Sprintf("%s (%v)", table, err))
		}
		sort.Strings(empty)
		t.Logf("the seed could not write %d tables: %s", len(empty), strings.Join(empty, "; "))
	}
	// Only this schema's tables: ANALYZE alone takes every schema's.
	for _, table := range guardPostgresStrings(t, db, `SELECT tablename FROM pg_tables WHERE schemaname=current_schema() ORDER BY tablename`) {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`ANALYZE %q`, table)); err != nil {
			t.Fatalf("analyse %s: %v", table, err)
		}
	}
}

func guardPostgresColumns(t *testing.T, tx *sql.Tx, table string) []guardPostgresColumn {
	t.Helper()
	rows, err := tx.Query(`SELECT a.attname, format_type(a.atttypid, a.atttypmod), ty.typcategory,
			(a.atthasdef OR a.attidentity<>''),
			EXISTS(SELECT 1 FROM pg_index i WHERE i.indrelid=a.attrelid AND (i.indisunique OR i.indisprimary) AND a.attnum=ANY(i.indkey))
		FROM pg_attribute a JOIN pg_type ty ON ty.oid=a.atttypid
		WHERE a.attrelid=to_regclass(quote_ident(current_schema())||'.'||quote_ident($1)) AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated=''
		ORDER BY a.attnum`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var columns []guardPostgresColumn
	for rows.Next() {
		var c guardPostgresColumn
		var category string
		if err := rows.Scan(&c.name, &c.typ, &category, &c.fallback, &c.key); err != nil {
			t.Fatal(err)
		}
		c.category = category[0]
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

// guardSeedTablePostgres writes rows rows into table and reports how many it
// kept, trying plainer values when the table refuses the first ones.
func guardSeedTablePostgres(t *testing.T, tx *sql.Tx, table string, columns []guardPostgresColumn, rows int) (int, error) {
	t.Helper()
	ctx := context.Background()
	var failed error
	// A table that refuses every row but one (a CHECK (id=1) settings row)
	// takes that one, as SQLite's INSERT OR IGNORE keeps it.
	for attempt, plain := range []bool{false, true, true} {
		if attempt == 2 {
			rows = 1
		}
		var names, values []string
		for _, c := range columns {
			override, overridden := guardOverridesPostgres[table][c.name]
			if c.fallback && !c.key && !overridden {
				continue
			}
			value := guardSeedValuePostgres(c, plain)
			if overridden {
				value = override
			}
			names = append(names, `"`+c.name+`"`)
			values = append(values, "("+value+")::"+c.typ)
		}
		// OVERRIDING SYSTEM VALUE writes a GENERATED ALWAYS identity.
		query := fmt.Sprintf(`INSERT INTO %q(%s) OVERRIDING SYSTEM VALUE SELECT %s FROM generate_series(1::bigint, %d) AS g(i) ON CONFLICT DO NOTHING`,
			table, strings.Join(names, ","), strings.Join(values, ","), rows)
		if len(names) == 0 {
			query = fmt.Sprintf(`INSERT INTO %q DEFAULT VALUES ON CONFLICT DO NOTHING`, table)
		}
		if _, err := tx.ExecContext(ctx, `SAVEPOINT seed`); err != nil {
			t.Fatal(err)
		}
		var written int64
		result, err := tx.ExecContext(ctx, query)
		if err == nil {
			written, err = result.RowsAffected()
		}
		// A one-row table the release's migrations filled already keeps
		// its row.
		if err == nil && (written > 0 || attempt == 2) {
			if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT seed`); err != nil {
				t.Fatal(err)
			}
			return int(written), nil
		}
		failed = err
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT seed`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT seed`); err != nil {
			t.Fatal(err)
		}
	}
	return 0, failed
}

// guardSeedValuePostgres is the SQL for column c's value in row i, cast to
// the column's type by the caller.
func guardSeedValuePostgres(c guardPostgresColumn, plain bool) string {
	switch c.category {
	case 'N': // numeric
		switch {
		case c.typ == "bigint" && guardKeyColumn.MatchString(c.name):
			return guardRatingKey
		case plain && !c.key:
			return "i%2"
		case strings.Contains(c.typ, "double") || strings.Contains(c.typ, "real") || strings.Contains(c.typ, "numeric"):
			return "i*1.0"
		case c.typ == "smallint":
			return "i%32000"
		}
		return "i"
	case 'B':
		if plain {
			return "false"
		}
		return "i%2=0"
	case 'D':
		return "now()-(i||' seconds')::interval"
	case 'A':
		return "'{}'"
	case 'U':
		if strings.Contains(c.typ, "json") {
			return "'{}'"
		}
		if c.typ == "bytea" {
			return "convert_to('b'||lpad(i::text,7,'0'),'UTF8')"
		}
		if c.typ == "uuid" {
			return "md5(i::text)"
		}
		if c.typ == "tsvector" {
			return "''"
		}
		if c.typ == "xid8" {
			return "i::text"
		}
	}
	if !c.key && guardJSONColumn.MatchString(c.name) {
		return "'{}'"
	}
	if plain && !c.key {
		return "''"
	}
	return "'k'||lpad(i::text,7,'0')"
}

func guardPostgresStrings(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
