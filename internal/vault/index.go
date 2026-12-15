package vault

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/namematch"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/store"
)

var vaultListCommonIndexes = []string{
	`CREATE INDEX vault_list_last_used ON vault_releases(last_used DESC, key DESC) WHERE dead=0`,
	`CREATE INDEX vault_list_added ON vault_releases(added DESC, key DESC) WHERE dead=0`,
	`CREATE INDEX vault_list_size ON vault_releases(size DESC, key DESC) WHERE dead=0`,
	`CREATE INDEX vault_list_uses ON vault_releases(uses DESC, key DESC) WHERE dead=0`,
	`CREATE INDEX vault_list_kind ON vault_releases(kind, key) WHERE dead=0`,
	`CREATE INDEX vault_list_health ON vault_releases(health, key) WHERE dead=0`,
	`CREATE INDEX vault_list_source ON vault_releases(source, key) WHERE dead=0`,
	`CREATE INDEX vault_list_kind_last_used ON vault_releases(kind, last_used DESC, key DESC) WHERE dead=0`,
	`CREATE INDEX vault_list_health_last_used ON vault_releases(health, last_used DESC, key DESC) WHERE dead=0`,
	`CREATE INDEX vault_list_kind_health_last_used ON vault_releases(kind, health, last_used DESC, key DESC) WHERE dead=0`,
}

func migrateVaultListPostgres(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, namematch.PostgresFoldFunction()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE vault_releases ADD COLUMN name_sort TEXT COLLATE "C" NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// Pure 7-bit ASCII rows fold identically via translate('A..Z','a..z') and namematch.Fold;
	// non-ASCII rows use namematch_fold(name), the exact SQL twin of namematch.Fold.
	if _, err := tx.ExecContext(ctx, `UPDATE vault_releases
		SET name_sort = CASE
			WHEN octet_length(name) = length(name) THEN translate(name, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
			ELSE namematch_fold(name)
		END
		WHERE name <> '' AND name_sort = ''`); err != nil {
		return err
	}
	for _, ddl := range vaultListCommonIndexes {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX vault_list_name ON vault_releases(name_sort COLLATE "C", key) WHERE dead=0`); err != nil {
		return err
	}
	// Populate planner statistics for the newly backfilled name_sort column
	// immediately so LIKE and sort plans do not fall back to unanalyzed defaults.
	if _, err := tx.ExecContext(ctx, `ANALYZE vault_releases`); err != nil {
		return err
	}
	return nil
}

func backfillVaultNameSortSQLite(ctx context.Context, tx *sql.Tx, batchSize int) error {
	// Pure 7-bit ASCII rows fold identically in SQLite C lower() and namematch.Fold.
	if _, err := tx.ExecContext(ctx, `UPDATE vault_releases SET name_sort = lower(name) WHERE name NOT GLOB '`+store.SQLiteNonASCIIGlob+`'`); err != nil {
		return err
	}
	// Fold non-ASCII rows in Go batches using the exact same helper as the write path.
	type item struct {
		key  string
		name string
	}
	stmt, err := tx.PrepareContext(ctx, `UPDATE vault_releases SET name_sort=? WHERE key=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	first := true
	var lastKey string
	for {
		var rows *sql.Rows
		if first {
			rows, err = tx.QueryContext(ctx,
				`SELECT key, name FROM vault_releases WHERE name GLOB '`+store.SQLiteNonASCIIGlob+`' ORDER BY key LIMIT ?`,
				batchSize,
			)
		} else {
			rows, err = tx.QueryContext(ctx,
				`SELECT key, name FROM vault_releases WHERE key>? AND name GLOB '`+store.SQLiteNonASCIIGlob+`' ORDER BY key LIMIT ?`,
				lastKey, batchSize,
			)
		}
		if err != nil {
			return err
		}
		batch := make([]item, 0, batchSize)
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.key, &it.name); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, it := range batch {
			if _, err := stmt.ExecContext(ctx, foldNameSort(it.name), it.key); err != nil {
				return err
			}
		}
		first = false
		lastKey = batch[len(batch)-1].key
		if len(batch) < batchSize {
			break
		}
	}
	return nil
}

func migrateVaultListSQLite(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE vault_releases ADD COLUMN name_sort TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := backfillVaultNameSortSQLite(ctx, tx, 1000); err != nil {
		return err
	}
	for _, ddl := range vaultListCommonIndexes {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX vault_list_name ON vault_releases(name_sort, key) WHERE dead=0`); err != nil {
		return err
	}
	return nil
}

func init() {
	store.RegisterAfter("vault", "search_unicode")
	store.Register("vault", 1, `
CREATE TABLE vault_releases(key TEXT PRIMARY KEY,kind TEXT NOT NULL,name TEXT NOT NULL,title_key TEXT NOT NULL,tmdb BIGINT NOT NULL,year INTEGER NOT NULL,season INTEGER NOT NULL,episode INTEGER NOT NULL,size BIGINT NOT NULL,segments INTEGER NOT NULL,pack TEXT NOT NULL,off BIGINT NOT NULL,len INTEGER NOT NULL,crc BIGINT NOT NULL,holders TEXT NOT NULL,source TEXT NOT NULL,added BIGINT NOT NULL,last_used BIGINT NOT NULL,uses INTEGER NOT NULL DEFAULT 1,health INTEGER NOT NULL DEFAULT 0,health_at BIGINT NOT NULL DEFAULT 0,dead INTEGER NOT NULL DEFAULT 0,private INTEGER NOT NULL,profile_fp TEXT NOT NULL,avoided BIGINT NOT NULL DEFAULT 0,searches_avoided BIGINT NOT NULL DEFAULT 0,info TEXT NOT NULL);
CREATE TABLE vault_aliases(indexer_id TEXT NOT NULL,release_id TEXT NOT NULL,key TEXT NOT NULL,PRIMARY KEY(indexer_id,release_id));
CREATE TABLE vault_members(key TEXT NOT NULL,member INTEGER NOT NULL,season INTEGER NOT NULL,episode INTEGER NOT NULL,size BIGINT NOT NULL,PRIMARY KEY(key,member));
CREATE TABLE vault_copies(key TEXT NOT NULL,node TEXT NOT NULL,pack TEXT NOT NULL,off BIGINT NOT NULL,len INTEGER NOT NULL,crc BIGINT NOT NULL,PRIMARY KEY(key,node));
CREATE INDEX vault_title ON vault_releases(title_key,season,episode);
CREATE INDEX vault_tmdb ON vault_releases(tmdb);
CREATE INDEX vault_members_ep ON vault_members(season,episode);
`)
	store.Register("vault", 2, `
ALTER TABLE vault_releases ADD COLUMN cache_id TEXT NOT NULL DEFAULT '';
CREATE INDEX vault_cache_id ON vault_releases(cache_id);
CREATE INDEX vault_alias_key ON vault_aliases(key,indexer_id,release_id);
UPDATE vault_releases SET cache_id=COALESCE((SELECT MIN(a.release_id) FROM vault_aliases a WHERE a.key=vault_releases.key AND a.indexer_id=vault_releases.source AND a.indexer_id<>'legacy:nzb'),'') WHERE kind='usenet' AND info NOT LIKE '%"fullSeason":true%';
`)
	store.Register("vault", 3, `
CREATE TABLE vault_tracks(
	key TEXT NOT NULL,
	season INTEGER NOT NULL DEFAULT 0,
	episode INTEGER NOT NULL DEFAULT 0,
	info_json TEXT NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY(key,season,episode)
);
CREATE INDEX vault_tracks_updated ON vault_tracks(updated_at);
`)
	store.Register("vault", 4, `
CREATE INDEX vault_nzb_name_size ON vault_releases(name,size) WHERE kind='usenet';
`)
	store.Register("vault", 5, `
CREATE INDEX vault_speed_sample ON vault_releases(added DESC, key) WHERE kind='usenet' AND dead=0 AND segments>0;
`)
	store.Register("vault", 6, `ALTER TABLE vault_releases ADD COLUMN owner_match INTEGER NOT NULL DEFAULT 0;`)
	store.Register("vault", 7, `
CREATE TABLE vault_member_episodes(key TEXT NOT NULL, member INTEGER NOT NULL, season INTEGER NOT NULL, episode INTEGER NOT NULL, PRIMARY KEY(key,season,episode,member));
`)
	store.Register("vault", 8, `
ALTER TABLE vault_releases ADD COLUMN catalog_key BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vault_releases ADD COLUMN title_type TEXT NOT NULL DEFAULT '';
ALTER TABLE vault_releases ADD COLUMN tvdb BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vault_releases ADD COLUMN imdb TEXT NOT NULL DEFAULT '';
CREATE INDEX vault_catalog_key ON vault_releases(catalog_key);
CREATE INDEX vault_tvdb ON vault_releases(tvdb);
CREATE INDEX vault_imdb ON vault_releases(imdb);
`)
	store.Register("vault", 9, `SELECT 1;`)
	store.RegisterSQLiteApply("vault", 9, migrateVaultListSQLite)
	store.RegisterPostgresApply("vault", 9, migrateVaultListPostgres)
	store.Register("vault", 10, `
CREATE VIRTUAL TABLE vault_releases_fts USING fts5(name_sort, content='vault_releases', tokenize='trigram');
INSERT INTO vault_releases_fts(vault_releases_fts) VALUES('rebuild');
CREATE TRIGGER vault_releases_fts_insert AFTER INSERT ON vault_releases BEGIN
 INSERT INTO vault_releases_fts(rowid, name_sort) VALUES (new.rowid, new.name_sort);
END;
CREATE TRIGGER vault_releases_fts_delete AFTER DELETE ON vault_releases BEGIN
 INSERT INTO vault_releases_fts(vault_releases_fts, rowid, name_sort) VALUES ('delete', old.rowid, old.name_sort);
END;
CREATE TRIGGER vault_releases_fts_update AFTER UPDATE OF name_sort ON vault_releases WHEN old.name_sort IS NOT new.name_sort BEGIN
 INSERT INTO vault_releases_fts(vault_releases_fts, rowid, name_sort) VALUES ('delete', old.rowid, old.name_sort);
 INSERT INTO vault_releases_fts(rowid, name_sort) VALUES (new.rowid, new.name_sort);
END;`)
	store.RegisterDialect("vault", 10, store.Postgres, store.PostgresTrigramDDL(
		`CREATE INDEX IF NOT EXISTS vault_list_name_trgm ON vault_releases USING gin (name_sort %1$s) WHERE dead=0`,
	))
}

func foldNameSort(name string) string {
	return namematch.Fold(name)
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// hasTrigramRun reports whether s contains at least one contiguous run of 3 or
// more runes free of SQL LIKE wildcards ('%' and '_').
func hasTrigramRun(s string) bool {
	run := 0
	for _, r := range s {
		if r == '%' || r == '_' {
			run = 0
			continue
		}
		run++
		if run >= 3 {
			return true
		}
	}
	return false
}

// nameSearchClause builds the FROM table expression and WHERE predicate(s) for
// a case-insensitive substring filter q over vault_releases.name_sort.
//
// On SQLite, any q with a 3+ rune non-wildcard run drives from the FTS5 trigram
// virtual table (vault_releases_fts) via CROSS JOIN so rare queries stay
// O(matches) rather than scanning the whole vault; shorter queries fall back to
// an exact LIKE over name_sort.
//
// On PostgreSQL, plain LIKE (whose default escape character is '\') binds
// directly to the partial pg_trgm GIN index vault_list_name_trgm for 3+ char
// queries when pg_trgm is installed, and falls back transparently to exact
// name_sort LIKE for shorter queries or servers without pg_trgm.
func (v *library) nameSearchClause(q string) (fromSQL string, whereParts []string, args []any, useFTS bool) {
	if q == "" {
		return "vault_releases", nil, nil, false
	}
	folded := foldNameSort(q)
	if store.DialectOf(v.DB) == store.SQLite {
		if !strings.ContainsAny(folded, `%_`) && utf8.RuneCountInString(folded) >= 3 {
			return "vault_releases_fts f CROSS JOIN vault_releases ON vault_releases.rowid=f.rowid",
				[]string{"f.name_sort LIKE ?"},
				[]any{"%" + folded + "%"},
				true
		}
		if hasTrigramRun(folded) {
			return "vault_releases_fts f CROSS JOIN vault_releases ON vault_releases.rowid=f.rowid",
				[]string{"f.name_sort LIKE ?", `vault_releases.name_sort LIKE ? ESCAPE '\'`},
				[]any{"%" + folded + "%", "%" + escapeLike(folded) + "%"},
				true
		}
		return "vault_releases",
			[]string{`name_sort LIKE ? ESCAPE '\'`},
			[]any{"%" + escapeLike(folded) + "%"},
			false
	}
	return "vault_releases",
		[]string{"name_sort LIKE ?"},
		[]any{"%" + escapeLike(folded) + "%"},
		false
}

const columns = "key,kind,name,title_key,tmdb,year,season,episode,size,segments,source,added,last_used,uses,health,health_at,private,profile_fp,info,cache_id,owner_match,catalog_key,title_type,tvdb,imdb"

const (
	distinctSourceFirstSQL = `SELECT source FROM vault_releases WHERE dead=0 ORDER BY source ASC LIMIT 1`
	distinctSourceNextSQL  = `SELECT source FROM vault_releases WHERE dead=0 AND source>? ORDER BY source ASC LIMIT 1`
)

func scan(row interface{ Scan(...any) error }) (Entry, error) {
	var x Entry
	var added, used, health int64
	var raw string
	var private, ownerMatch int
	e := row.Scan(&x.Key, &x.Kind, &x.Name, &x.TitleKey, &x.Binding.IDs.TMDB, &x.Year, &x.Season, &x.Episode, &x.Size, &x.Segments, &x.Source, &added, &used, &x.Uses, &x.Health, &health, &private, &x.ProfileFP, &raw, &x.CacheID, &ownerMatch, &x.Binding.Key, &x.Binding.Type, &x.Binding.IDs.TVDB, &x.Binding.IDs.IMDB)
	x.OwnerMatch = ownerMatch != 0
	if errors.Is(e, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	if e != nil {
		return x, e
	}
	x.Private = private != 0
	x.Added = time.Unix(added, 0)
	x.LastUsed = time.Unix(used, 0)
	if health != 0 {
		x.HealthAt = time.Unix(health, 0)
	}
	e = json.Unmarshal([]byte(raw), &x.Info)
	return x, e
}

type pageRow struct {
	entry    Entry
	nameSort string
}

func scanPageRow(row interface{ Scan(...any) error }) (pageRow, error) {
	var out pageRow
	var added, used, health int64
	var raw string
	var private, ownerMatch int
	e := row.Scan(&out.entry.Key, &out.entry.Kind, &out.entry.Name, &out.entry.TitleKey, &out.entry.Binding.IDs.TMDB, &out.entry.Year, &out.entry.Season, &out.entry.Episode, &out.entry.Size, &out.entry.Segments, &out.entry.Source, &added, &used, &out.entry.Uses, &out.entry.Health, &health, &private, &out.entry.ProfileFP, &raw, &out.entry.CacheID, &ownerMatch, &out.entry.Binding.Key, &out.entry.Binding.Type, &out.entry.Binding.IDs.TVDB, &out.entry.Binding.IDs.IMDB, &out.nameSort)
	out.entry.OwnerMatch = ownerMatch != 0
	if errors.Is(e, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if e != nil {
		return out, e
	}
	out.entry.Private = private != 0
	out.entry.Added = time.Unix(added, 0)
	out.entry.LastUsed = time.Unix(used, 0)
	if health != 0 {
		out.entry.HealthAt = time.Unix(health, 0)
	}
	e = json.Unmarshal([]byte(raw), &out.entry.Info)
	return out, e
}

// SpeedSampleKeys returns a bounded window of recent NZBs, largest first.
func (v *library) SpeedSampleKeys(ctx context.Context) ([]Key, error) {
	rows, err := v.DB.QueryContext(ctx, `SELECT key FROM (
        SELECT key,size,added FROM vault_releases
        WHERE kind='usenet' AND dead=0 AND segments>0
        ORDER BY added DESC,key LIMIT 32
    ) recent ORDER BY size DESC,added DESC,key LIMIT 4`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []Key
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (v *library) Entry(ctx context.Context, k Key) (Entry, error) {
	return scan(v.DB.QueryRowContext(ctx, "SELECT "+columns+" FROM vault_releases WHERE key=? AND dead=0", k))
}
func (v *library) entries(ctx context.Context, where string, args ...any) ([]Entry, error) {
	return v.queryEntries(ctx, "SELECT "+columns+" FROM vault_releases WHERE dead=0 AND "+where, args...)
}
func (v *library) queryEntries(ctx context.Context, query string, args ...any) ([]Entry, error) {
	rows, e := v.DB.QueryContext(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		x, e := scan(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
func (v *library) queryPageRows(ctx context.Context, query string, args ...any) ([]pageRow, error) {
	rows, e := v.DB.QueryContext(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []pageRow
	for rows.Next() {
		x, e := scanPageRow(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
func (v *library) Search(ctx context.Context, r core.SearchRequest) ([]Entry, error) {
	q, a := matchBinding(BindingForSearch(r), releaseparse.NormalizeTitle(r.Title), r.Year, false)
	if r.Episode > 0 {
		q += ` AND (
			(season=? AND episode=?)
			OR EXISTS(SELECT 1 FROM vault_members m WHERE m.key=vault_releases.key AND m.season=? AND m.episode=?)
			OR EXISTS(SELECT 1 FROM vault_member_episodes m WHERE m.key=vault_releases.key AND m.season=? AND m.episode=?)
		)`
		a = append(a, r.Season, r.Episode, r.Season, r.Episode, r.Season, r.Episode)
	}
	return v.entries(ctx, q+" ORDER BY last_used DESC,key", a...)
}

func (v *library) buildListQuery(q string, k Kind, h *Health, limit int, cursor string) (string, []any) {
	fromSQL, qWhere, qArgs, _ := v.nameSearchClause(q)
	where := append([]string{"dead=0", "key>?"}, qWhere...)
	a := append([]any{cursor}, qArgs...)
	if k != "" {
		where = append(where, "kind=?")
		a = append(a, k)
	}
	if h != nil {
		where = append(where, "health=?")
		a = append(a, *h)
	}
	if limit <= 0 {
		limit = 100
	}
	query := "SELECT " + columns + " FROM " + fromSQL + " WHERE " + strings.Join(where, " AND ") + " ORDER BY key LIMIT ?"
	a = append(a, limit)
	return query, a
}

func (v *library) List(ctx context.Context, q string, k Kind, h *Health, limit int, cursor string) ([]Entry, error) {
	query, args := v.buildListQuery(q, k, h, limit, cursor)
	return v.queryEntries(ctx, query, args...)
}

type listCursor struct {
	Sort ListSort `json:"s"`
	Desc bool     `json:"d"`
	Key  Key      `json:"k"`
	Str  string   `json:"v,omitempty"`
	Int  int64    `json:"n,omitempty"`
}

func encodeListCursor(c listCursor) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeListCursor(token string) (listCursor, error) {
	var c listCursor
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return c, ErrInvalidCursor
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, ErrInvalidCursor
	}
	return c, nil
}

func cursorForEntry(sortBy ListSort, desc bool, e Entry, nameSort string, names map[string]string) listCursor {
	c := listCursor{Sort: sortBy, Desc: desc, Key: e.Key}
	switch sortBy {
	case SortLastUsed:
		c.Int = e.LastUsed.Unix()
	case SortAdded:
		c.Int = e.Added.Unix()
	case SortSize:
		c.Int = e.Size
	case SortUses:
		c.Int = int64(e.Uses)
	case SortHealth:
		c.Int = int64(e.Health)
	case SortKind:
		c.Str = string(e.Kind)
	case SortName:
		c.Str = nameSort
	case SortSource:
		c.Str = sourceSortKey(e.Source, names)
	}
	return c
}

func parseListPageParams(q ListQuery) (ListSort, *listCursor, int, error) {
	sortBy, ok := ParseListSort(string(q.Sort))
	if !ok {
		return "", nil, 0, errors.New("vault: invalid sort")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	var cur *listCursor
	if q.Cursor != "" {
		decoded, err := decodeListCursor(q.Cursor)
		if err != nil || decoded.Sort != sortBy || decoded.Desc != q.Desc || decoded.Key == "" {
			return "", nil, 0, ErrInvalidCursor
		}
		cur = &decoded
	}
	return sortBy, cur, limit, nil
}

func (v *library) buildListPageQuery(q ListQuery) (string, []any, ListSort, int, error) {
	sortBy, cur, limit, err := parseListPageParams(q)
	if err != nil {
		return "", nil, "", 0, err
	}
	dirSQL, cmpOp := "ASC", ">"
	if q.Desc {
		dirSQL, cmpOp = "DESC", "<"
	}
	fromSQL, qWhere, qArgs, useFTS := v.nameSearchClause(q.Q)
	nameSortCol := "name_sort"
	if useFTS {
		nameSortCol = "vault_releases.name_sort"
	}
	where := append([]string{"dead=0"}, qWhere...)
	args := append([]any(nil), qArgs...)
	if q.Kind != "" {
		where = append(where, "kind=?")
		args = append(args, q.Kind)
	}
	if q.Health != nil {
		where = append(where, "health=?")
		args = append(args, *q.Health)
	}
	selectCols := columns
	var orderExpr string
	switch sortBy {
	case SortLastUsed:
		orderExpr = "last_used"
		if cur != nil {
			where = append(where, "(last_used, key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Int, cur.Key)
		}
	case SortAdded:
		orderExpr = "added"
		if cur != nil {
			where = append(where, "(added, key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Int, cur.Key)
		}
	case SortSize:
		orderExpr = "size"
		if cur != nil {
			where = append(where, "(size, key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Int, cur.Key)
		}
	case SortUses:
		orderExpr = "uses"
		if cur != nil {
			where = append(where, "(uses, key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Int, cur.Key)
		}
	case SortHealth:
		orderExpr = "health"
		if cur != nil {
			where = append(where, "(health, key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Int, cur.Key)
		}
	case SortKind:
		orderExpr = "kind"
		if cur != nil {
			where = append(where, "(kind, key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Str, cur.Key)
		}
	case SortName:
		selectCols = columns + "," + nameSortCol
		orderExpr = nameSortCol
		if cur != nil {
			where = append(where, "("+nameSortCol+", key) "+cmpOp+" (?, ?)")
			args = append(args, cur.Str, cur.Key)
		}
	}
	query := "SELECT " + selectCols + " FROM " + fromSQL + " WHERE " + strings.Join(where, " AND ") + " ORDER BY " + orderExpr + " " + dirSQL + ", key " + dirSQL + " LIMIT ?"
	args = append(args, limit+1)
	return query, args, sortBy, limit, nil
}

type sourceBucket struct {
	label   string
	sources []string
}

func groupSourceBuckets(rawSources []string, names map[string]string, desc bool) []sourceBucket {
	byLabel := make(map[string][]string, len(rawSources))
	for _, raw := range rawSources {
		label := sourceSortKey(raw, names)
		byLabel[label] = append(byLabel[label], raw)
	}
	buckets := make([]sourceBucket, 0, len(byLabel))
	for label, srcs := range byLabel {
		buckets = append(buckets, sourceBucket{label: label, sources: srcs})
	}
	slices.SortFunc(buckets, func(a, b sourceBucket) int {
		cmp := strings.Compare(a.label, b.label)
		if desc {
			return -cmp
		}
		return cmp
	})
	return buckets
}

// distinctSources walks vault_list_source via loose index skip-scan (one index
// point-seek per distinct source value, independent of vault size).
func (v *library) distinctSources(ctx context.Context) ([]string, error) {
	var first string
	err := v.DB.QueryRowContext(ctx, distinctSourceFirstSQL).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []string{first}
	last := first
	for {
		var next string
		err := v.DB.QueryRowContext(ctx, distinctSourceNextSQL, last).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, next)
		last = next
	}
}

func (v *library) buildSourceBucketQuery(src string, afterKey Key, q ListQuery, limit int) (string, []any) {
	dirSQL, cmpOp := "ASC", ">"
	if q.Desc {
		dirSQL, cmpOp = "DESC", "<"
	}
	fromSQL, qWhere, qArgs, _ := v.nameSearchClause(q.Q)
	where := []string{"dead=0", "source=?"}
	args := []any{src}
	if afterKey != "" {
		where = append(where, "key"+cmpOp+"?")
		args = append(args, afterKey)
	}
	where = append(where, qWhere...)
	args = append(args, qArgs...)
	if q.Kind != "" {
		where = append(where, "kind=?")
		args = append(args, q.Kind)
	}
	if q.Health != nil {
		where = append(where, "health=?")
		args = append(args, *q.Health)
	}
	query := "SELECT " + columns + " FROM " + fromSQL + " WHERE " + strings.Join(where, " AND ") + " ORDER BY key " + dirSQL + " LIMIT ?"
	args = append(args, limit)
	return query, args
}

func (v *library) listPageBySource(ctx context.Context, q ListQuery, cur *listCursor, limit int) (ListPageResult, error) {
	rawSources, err := v.distinctSources(ctx)
	if err != nil {
		return ListPageResult{}, err
	}
	if len(rawSources) == 0 {
		return ListPageResult{}, nil
	}
	buckets := groupSourceBuckets(rawSources, q.SourceNames, q.Desc)
	need := limit + 1
	out := make([]Entry, 0, need)
	for _, bucket := range buckets {
		if cur != nil {
			if !q.Desc && bucket.label < cur.Str {
				continue
			}
			if q.Desc && bucket.label > cur.Str {
				continue
			}
		}
		rem := need - len(out)
		if rem <= 0 {
			break
		}
		var afterKey Key
		if cur != nil && bucket.label == cur.Str {
			afterKey = cur.Key
		}
		var batch []Entry
		if len(bucket.sources) == 1 {
			query, args := v.buildSourceBucketQuery(bucket.sources[0], afterKey, q, rem)
			batch, err = v.queryEntries(ctx, query, args...)
			if err != nil {
				return ListPageResult{}, err
			}
		} else {
			for _, src := range bucket.sources {
				query, args := v.buildSourceBucketQuery(src, afterKey, q, rem)
				rows, err := v.queryEntries(ctx, query, args...)
				if err != nil {
					return ListPageResult{}, err
				}
				batch = append(batch, rows...)
			}
			slices.SortFunc(batch, func(a, b Entry) int {
				cmp := strings.Compare(string(a.Key), string(b.Key))
				if q.Desc {
					return -cmp
				}
				return cmp
			})
			if len(batch) > rem {
				batch = batch[:rem]
			}
		}
		out = append(out, batch...)
		if len(out) >= need {
			break
		}
	}
	var next string
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next, err = encodeListCursor(listCursor{
			Sort: SortSource,
			Desc: q.Desc,
			Key:  last.Key,
			Str:  sourceSortKey(last.Source, q.SourceNames),
		})
		if err != nil {
			return ListPageResult{}, err
		}
	}
	return ListPageResult{Entries: out, NextCursor: next}, nil
}

func (v *library) ListPage(ctx context.Context, q ListQuery) (ListPageResult, error) {
	sortBy, cur, limit, err := parseListPageParams(q)
	if err != nil {
		return ListPageResult{}, err
	}
	if sortBy == SortSource {
		return v.listPageBySource(ctx, q, cur, limit)
	}
	query, args, sortBy, limit, err := v.buildListPageQuery(q)
	if err != nil {
		return ListPageResult{}, err
	}
	if sortBy == SortName {
		rows, err := v.queryPageRows(ctx, query, args...)
		if err != nil {
			return ListPageResult{}, err
		}
		var next string
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[limit-1]
			next, err = encodeListCursor(cursorForEntry(sortBy, q.Desc, last.entry, last.nameSort, q.SourceNames))
			if err != nil {
				return ListPageResult{}, err
			}
		}
		entries := make([]Entry, len(rows))
		for i, row := range rows {
			entries[i] = row.entry
		}
		return ListPageResult{Entries: entries, NextCursor: next}, nil
	}
	entries, err := v.queryEntries(ctx, query, args...)
	if err != nil {
		return ListPageResult{}, err
	}
	var next string
	if len(entries) > limit {
		entries = entries[:limit]
		next, err = encodeListCursor(cursorForEntry(sortBy, q.Desc, entries[limit-1], "", q.SourceNames))
		if err != nil {
			return ListPageResult{}, err
		}
	}
	return ListPageResult{Entries: entries, NextCursor: next}, nil
}

func (v *library) ByAlias(ctx context.Context, i, id string) (Key, bool, error) {
	var k Key
	e := v.DB.QueryRowContext(ctx, `SELECT a.key FROM vault_aliases a JOIN vault_releases r ON a.key=r.key WHERE a.indexer_id=? AND a.release_id=? AND (r.dead=0 OR (r.kind='usenet' AND r.dead<>?))`, i, id, quotaEvicted).Scan(&k)
	if errors.Is(e, sql.ErrNoRows) {
		return "", false, nil
	}
	return k, e == nil, e
}

// Include historical tombstones so a missing pack cannot trigger another grab.
func (v *library) ByNZBName(ctx context.Context, name string, size int64) (Key, bool, error) {
	var key Key
	var matches int
	err := v.DB.QueryRowContext(ctx, `SELECT COALESCE(min(key),''),count(*) FROM
		(SELECT key FROM vault_releases WHERE kind='usenet' AND dead<>? AND name=? AND size=? LIMIT 2) matches`, quotaEvicted, name, size).Scan(&key, &matches)
	return key, err == nil && matches == 1, err
}

func (v *library) Kept(ctx context.Context, rels []core.Release) ([]bool, error) {
	keys, err := v.keysByPosition(ctx, rels)
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(keys))
	for i, key := range keys {
		out[i] = key != ""
	}
	return out, nil
}

func (v *library) KeysFor(ctx context.Context, rels []core.Release) (map[string]Key, error) {
	keys, err := v.keysByPosition(ctx, rels)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Key)
	for i, key := range keys {
		if key != "" {
			out[rels[i].ID] = key
		}
	}
	return out, nil
}

func (v *library) keysByPosition(ctx context.Context, rels []core.Release) ([]Key, error) {
	out := make([]Key, len(rels))
	if len(rels) == 0 {
		return out, nil
	}
	var vals []string
	var a []any
	for pos, r := range rels {
		i := r.IndexerID
		if i == "" {
			i = LegacyAliasIndexer
		}
		base := r.ID
		if r.Target != nil && r.Target.PackID != "" {
			base = r.Target.PackID
		}
		k := KeyOf(r)
		if k == "" && strings.HasPrefix(r.ContentID, "nzb:") {
			k = Key(r.ContentID)
		}
		if k == "" && r.Protocol == core.ProtocolTorrent && strings.TrimSpace(r.InfoHash) != "" {
			k = TorrentKey(r.InfoHash)
		}
		vals = append(vals, "(CAST(? AS INTEGER),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS TEXT))")
		a = append(a, pos, r.ID, i, k, base)
	}
	rows, e := v.DB.QueryContext(ctx, "WITH candidates(pos,id,idx,k,base) AS (VALUES "+strings.Join(vals, ",")+`) SELECT c.pos, r.key FROM candidates c LEFT JOIN vault_aliases a ON a.indexer_id=c.idx AND (a.release_id=c.id OR (c.base<>'' AND a.release_id=c.base)) JOIN vault_releases r ON r.key=CASE WHEN c.k<>'' THEN c.k ELSE a.key END OR (c.idx='vault' AND c.k='' AND c.base<>'' AND r.cache_id=c.base) WHERE r.dead=0`, a...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var pos int
		var k Key
		if e = rows.Scan(&pos, &k); e != nil {
			return nil, e
		}
		if k != "" {
			out[pos] = k
		}
	}
	return out, rows.Err()
}

type vaultTracksRecord struct {
	FactsVersion int            `json:"factsVersion"`
	Info         core.MediaInfo `json:"info"`
}

func sanitizeVaultMedia(info core.MediaInfo) core.MediaInfo {
	c := core.CloneMediaInfo(info)
	c.Estimated = false
	c.Keyframes, c.KeyframesSource = nil, ""
	if len(c.Streams) > 0 {
		embedded := make([]core.StreamInfo, 0, len(c.Streams))
		for _, st := range c.Streams {
			if st.External {
				continue
			}
			embedded = append(embedded, st)
		}
		c.Streams = embedded
	}
	return c
}

func decodeVaultMedia(raw string) (core.MediaInfo, bool) {
	if raw == "" {
		return core.MediaInfo{}, false
	}
	var rec vaultTracksRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return core.MediaInfo{}, false
	}
	if rec.FactsVersion != core.ProbeFactsVersion || rec.Info.Estimated || rec.Info.Video() == nil {
		return core.MediaInfo{}, false
	}
	return rec.Info, true
}

func (v *library) Tracks(ctx context.Context, key Key, season, episode int) (core.MediaInfo, bool, error) {
	if key == "" {
		return core.MediaInfo{}, false, nil
	}
	// The database is shared by vault instances. Read the indexed row so
	// another instance's inserts, updates and deletes are visible here.
	var raw string
	err := v.DB.QueryRowContext(ctx, `SELECT info_json FROM vault_tracks WHERE key=? AND season=? AND episode=?`, key, season, episode).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return core.MediaInfo{}, false, nil
	}
	if err != nil {
		return core.MediaInfo{}, false, err
	}
	info, ok := decodeVaultMedia(raw)
	return info, ok, nil
}

func (v *library) SetTracks(ctx context.Context, key Key, season, episode int, info core.MediaInfo) error {
	if key == "" || info.Estimated || info.Video() == nil {
		return nil
	}
	clean := sanitizeVaultMedia(info)
	raw, err := json.Marshal(vaultTracksRecord{FactsVersion: core.ProbeFactsVersion, Info: clean})
	if err != nil {
		return err
	}
	_, err = v.DB.ExecContext(ctx, `INSERT INTO vault_tracks(key,season,episode,info_json,updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(key,season,episode) DO UPDATE SET info_json=excluded.info_json,updated_at=excluded.updated_at`,
		key, season, episode, string(raw), v.Now().Unix())
	return err
}

func (v *library) update(ctx context.Context, k Key, set string, a ...any) error {
	r, e := v.DB.ExecContext(ctx, "UPDATE vault_releases SET "+set+" WHERE key=? AND dead=0", append(a, k)...)
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if n == 0 && e == nil {
		return ErrNotFound
	}
	return e
}
func (v *library) MarkHealth(ctx context.Context, k Key, h Health) error {
	if err := v.update(ctx, k, "health=?,health_at=?", h, v.Now().Unix()); err != nil {
		return err
	}
	if h == HealthDead && v.Events != nil {
		var kind, titleKey, releaseName string
		if v.DB != nil {
			_ = v.DB.QueryRowContext(ctx, `SELECT kind, title_key, name FROM vault_releases WHERE key=?`, k).Scan(&kind, &titleKey, &releaseName)
		}
		v.publishEvent(events.EventVaultRecordDead, events.VaultRecordDeadPayload{
			VaultKey:    string(k),
			Kind:        kind,
			TitleKey:    titleKey,
			ReleaseName: releaseName,
			Reason:      "health_check_failed",
		}, events.WithCorrelation(events.Correlation{TitleID: titleKey}))
	}
	return nil
}
func (v *library) MarkChosen(ctx context.Context, k Key, fp string) error {
	return v.update(ctx, k, "profile_fp=?", fp)
}
func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}
func (v *library) Touch(ctx context.Context, k Key, avoided bool) error {
	return v.update(ctx, k, "uses=uses+1,last_used=?,avoided=avoided+?", v.Now().Unix(), flag(avoided))
}
func (v *library) Purge(ctx context.Context, k Key) error {
	entry, err := v.Entry(ctx, k)
	if err != nil {
		return err
	}
	if entry.Kind == KindUsenet {
		return ErrNZBRetained
	}
	if err := v.update(ctx, k, "dead=1"); err != nil {
		return err
	}
	_, _ = v.DB.ExecContext(ctx, `DELETE FROM vault_tracks WHERE key=?`, k)
	return nil
}
func (v *library) Stats(ctx context.Context) (Stats, error) {
	s := Stats{CapBytes: v.capBytes()}
	e := v.DB.QueryRowContext(ctx, `SELECT count(CASE WHEN dead=0 THEN 1 END),COALESCE(sum(CASE WHEN dead=0 THEN len ELSE 0 END),0),COALESCE(sum(avoided),0),COALESCE(sum(searches_avoided),0) FROM vault_releases`).Scan(&s.Releases, &s.Bytes, &s.GrabsAvoided, &s.SearchesAvoided)
	return s, e
}

func (v *library) SearchAvoided(ctx context.Context, k Key) error {
	return v.update(ctx, k, "searches_avoided=searches_avoided+1")
}
