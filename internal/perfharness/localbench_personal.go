package perfharness

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia"
	_ "github.com/braedonsaunders/ether/internal/state"
	"github.com/braedonsaunders/ether/internal/store"
)

// RunLocalPersonalReadBench isolates page reads from filesystem and scan
// costs. Every synthetic file is indexed inside the same personal folder.
func RunLocalPersonalReadBench(ctx context.Context, outDir, pgURL string, scales []int, out io.Writer) error {
	for _, n := range scales {
		if err := runLocalPersonalScale(ctx, outDir, pgURL, n, out); err != nil {
			return fmt.Errorf("personal reads at %d files: %w", n, err)
		}
	}
	return nil
}

func runLocalPersonalScale(ctx context.Context, outDir, pgURL string, n int, out io.Writer) error {
	dir, err := os.MkdirTemp(outDir, "personal-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	db, dialect, err := store.OpenWith(ctx, store.Options{DataDir: dir, URL: pgURL})
	if err != nil {
		return err
	}
	defer db.Close()
	svc, err := localmedia.New(db, localmedia.Options{})
	if err != nil {
		return err
	}
	var existing int
	if err := db.QueryRowContext(ctx, "SELECT 1 FROM local_roots LIMIT 1").Scan(&existing); err != sql.ErrNoRows {
		if err != nil {
			return err
		}
		return fmt.Errorf("personal benchmark requires an empty database")
	}
	root, err := svc.CreateRoot(ctx, 7, filepath.Join(dir, "media"))
	if err != nil {
		return err
	}
	if err := seedRankedPersonalReadBench(ctx, db, dialect, root.ID, n); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO favorites_items(viewer_id,kind,subject_id,added_at) VALUES(1,'title',?,0)`, core.LocalKey(int64(n)).String()); err != nil {
		return err
	}

	if _, err := db.ExecContext(ctx, "ANALYZE"); err != nil {
		return err
	}
	fmt.Fprintf(out, "\n## %s, %d files\n\n", dialect, n)
	watched, unwatched, favorite := true, false, true
	ops := []struct {
		name string
		run  func() (int, error)
	}{
		{"folder count", func() (int, error) { return svc.CountPersonalItems(ctx, 7) }},
		{"console personal list", func() (int, error) {
			items, err := svc.ListPersonal(ctx, 7, 50, 0)
			return len(items), err
		}},
		{"console deep offset", func() (int, error) {
			items, err := svc.ListPersonal(ctx, 7, 50, n-50)
			return len(items), err
		}},
		{"folder metadata", func() (int, error) {
			f, err := svc.GetPersonalFolder(ctx, 1)
			return f.ChildCount, err
		}},
		{"Recently Added", func() (int, error) {
			items, err := svc.ListRecentPersonal(ctx, 7, 50)
			return len(items), err
		}},
	}
	for _, op := range []struct {
		name string
		q    localmedia.PersonalBrowse
	}{
		{"root folders", localmedia.PersonalBrowse{Folders: true}},
		{"folder videos", localmedia.PersonalBrowse{Scope: "Archive", Videos: true}},
		{"folder title continuation", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, After: core.LocalKey(int64(n) - 50)}},
		{"deep folder title offset", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, Offset: n - 50}},
		{"deep recursive date offset", localmedia.PersonalBrowse{Recursive: true, Videos: true, ByDate: true, Desc: true, Offset: n - 50}},
		{"folder videos newest", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, ByDate: true, Desc: true}},
		{"recursive videos", localmedia.PersonalBrowse{Recursive: true, Videos: true}},
		{"recursive videos oldest", localmedia.PersonalBrowse{Recursive: true, Videos: true, ByDate: true}},
		{"watched videos", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, Watched: &watched, ViewerID: 1}},
		{"unwatched videos", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, Watched: &unwatched, ViewerID: 1}},
		{"sparse personal favorite", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, Favorite: &favorite, ViewerID: 1}},
		{"dense unwatched tail", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, Watched: &unwatched, ViewerID: 2}},
		{"deep watched offset", localmedia.PersonalBrowse{Scope: "Archive", Videos: true, Watched: &watched, ViewerID: 2, Offset: n - 100}},
	} {
		ops = append(ops, struct {
			name string
			run  func() (int, error)
		}{op.name, func() (int, error) {
			op.q.Limit = 50
			page, err := svc.BrowsePersonal(ctx, 7, op.q)
			return len(page.Folders) + len(page.Items), err
		}})
	}
	fmt.Fprintln(out, "| Read | Results | p50 | p95 |\n| --- | ---: | ---: | ---: |")
	for _, op := range ops {
		var elapsed []time.Duration
		var count int
		for range 31 {
			start := time.Now()
			count, err = op.run()
			if err != nil {
				return fmt.Errorf("%s: %w", op.name, err)
			}
			elapsed = append(elapsed, time.Since(start))
		}
		fmt.Fprintf(out, "| %s | %d | %s | %s |\n", op.name, count, percentile50(elapsed), percentile95(elapsed))
	}
	return explainPersonalReadBench(ctx, db, dialect, n, out)
}

// Load the synthetic rows in bulk before building the same indexes used after
// a restore. File-by-file scan write throughput is measured by the scan gate.
func seedRankedPersonalReadBench(ctx context.Context, db *sql.DB, dialect store.Dialect, rootID int64, n int) error {
	restoreRank, err := benchSuspendTrigger(ctx, db, dialect, "local_personal_entries", "local_personal_entries_rank")
	if err != nil {
		return err
	}
	if err := seedPersonalReadBench(ctx, db, dialect, rootID, n); err != nil {
		return err
	}
	if err := restoreRank(); err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := localmedia.RebuildPersonalRanks(ctx, tx, dialect); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// Viewer 2 watched every video except the last 50. Seed its bucket
	// counts as the complement of those 50 known misses.
	restoreWatch, err := benchSuspendTrigger(ctx, db, dialect, "state_watch", "state_watch_personal_add")
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO state_watch(user_id,rating_key,view_count)
		SELECT 2,file_id+?,1 FROM local_personal WHERE file_id<=?`, int64(core.LocalKey(0)), n-50); err != nil {
		return err
	}
	if err := restoreWatch(); err != nil {
		return err
	}
	seedMisses := `CAST('' AS TEXT)`
	if dialect == store.Postgres {
		seedMisses += ` COLLATE "C"`
	}
	_, err = db.ExecContext(ctx, `INSERT INTO local_personal_rank_watch
		WITH RECURSIVE path(library_id,scope,kind,coverage,ordering,sort_key,prefix) AS (
			SELECT r.library_id,r.scope,r.kind,r.coverage,r.ordering,r.sort_key,`+seedMisses+`
			FROM local_personal_rank_rows r WHERE r.kind=1 AND r.ordering<>2 AND r.entry_id IN (`+benchRankMisses(n)+`)
			UNION ALL
			SELECT p.library_id,p.scope,p.kind,p.coverage,p.ordering,p.sort_key,substr(p.sort_key,1,length(p.prefix)+1)
			FROM path p CROSS JOIN local_personal_rank_counts c WHERE c.library_id=p.library_id AND c.scope=p.scope
				AND c.kind=p.kind AND c.coverage=p.coverage AND c.ordering=p.ordering AND c.prefix=p.prefix AND c.split=1
		), misses AS MATERIALIZED (
			SELECT library_id,scope,kind,coverage,ordering,prefix,COUNT(*) AS total
			FROM path GROUP BY library_id,scope,kind,coverage,ordering,prefix
		)
		SELECT c.library_id,c.scope,c.kind,c.coverage,c.ordering,c.prefix,2,c.total-COALESCE(m.total,0)
		FROM local_personal_rank_counts c LEFT JOIN misses m USING(library_id,scope,kind,coverage,ordering,prefix)
		WHERE c.kind=1 AND c.ordering<>2 AND c.total>COALESCE(m.total,0)`)

	return err
}

func benchRankMisses(n int) string {
	var ids []string
	for i := max(1, n-49); i <= n; i++ {
		ids = append(ids, strconv.Itoa(i))
	}
	return strings.Join(ids, ",")
}

func benchSuspendTrigger(ctx context.Context, db *sql.DB, dialect store.Dialect, table, trigger string) (func() error, error) {
	later := "ALTER TABLE " + table + " ENABLE TRIGGER " + trigger
	now := "ALTER TABLE " + table + " DISABLE TRIGGER " + trigger
	if dialect == store.SQLite {
		if err := db.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?", trigger).Scan(&later); err != nil {
			return nil, err
		}
		now = "DROP TRIGGER " + trigger
	}
	if _, err := db.ExecContext(ctx, now); err != nil {
		return nil, err
	}
	return func() error { _, err := db.ExecContext(ctx, later); return err }, nil
}

func seedPersonalReadBench(ctx context.Context, db *sql.DB, dialect store.Dialect, rootID int64, n int) error {
	if _, err := db.ExecContext(ctx, `INSERT INTO local_personal_folders(id,library_id,path,parent_path,name) VALUES(1,7,'Archive','','Archive')`); err != nil {
		return err
	}
	series := `WITH RECURSIVE ids(i) AS (SELECT CAST(? AS INTEGER) UNION ALL SELECT i+1 FROM ids WHERE i<?) `
	if dialect == store.Postgres {
		series = `WITH ids(i) AS (SELECT generate_series(CAST(? AS INTEGER), CAST(? AS INTEGER))) `
	}
	for start := 1; start <= n; start += 1000 {
		if err := seedPersonalReadBatch(ctx, db, series, rootID, start, min(start+999, n)); err != nil {
			return err
		}
	}
	_, err := db.ExecContext(ctx, `INSERT INTO state_watch(user_id,rating_key,view_count) VALUES(1,?,1)`, int64(core.LocalKey(int64(n))))
	return err
}

func seedPersonalReadBatch(ctx context.Context, db *sql.DB, series string, rootID int64, start, end int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, series+`INSERT INTO local_files(id,root_id,relpath,dir,kind,mtime,match_state,created_at,updated_at)
		SELECT i,?,'Archive/'||i||'.mp4','Archive',1,i,'personal',0,0 FROM ids`, start, end, rootID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, series+`INSERT INTO local_personal(file_id,folder_chain,title,library_id,parent_path,mtime)
		SELECT i,'["Archive"]','clip '||substr('0000000'||i,length('0000000'||i)-6),7,'Archive',i FROM ids`, start, end); err != nil {
		return err
	}
	return tx.Commit()
}

func explainPersonalReadBench(ctx context.Context, db *sql.DB, dialect store.Dialect, n int, out io.Writer) error {
	probes := []struct {
		name, query string
		args        []any
	}{
		{"direct and recursive totals", `SELECT COALESCE(SUM(total),0) FROM local_personal_counts WHERE library_id=7 AND scope='Archive' AND kind=1`, nil},
		{"folder children", `SELECT COALESCE(SUM(total),0) FROM local_personal_counts WHERE library_id=7 AND scope='Archive' AND direct=1`, nil},
		{"folder browse", `SELECT e.entry_id FROM local_personal_entries e WHERE e.library_id=7 AND e.scope='' AND e.kind=0 AND e.direct=1 ORDER BY e.title,e.entry_id LIMIT 50`, nil},
		{"rank bucket descent", `SELECT prefix,total,split FROM local_personal_rank_counts
			WHERE library_id=7 AND scope='Archive' AND kind=1 AND coverage=1 AND ordering=0 AND parent=''
			ORDER BY prefix`, nil},
		{"deep title leaf seek", `SELECT entry_id FROM local_personal_rank_rows
			WHERE library_id=7 AND scope='Archive' AND kind=1 AND coverage=1 AND ordering=0 AND sort_key>=?
			ORDER BY sort_key LIMIT 50 OFFSET 40`, []any{fmt.Sprintf("%x", fmt.Sprintf("clip %07d", n-90))}},
		{"direct videos by title", `SELECT e.entry_id FROM local_personal_entries e WHERE e.library_id=7 AND e.scope='Archive' AND e.kind=1 AND e.direct=1 AND (e.title,e.entry_id)>(?,?) ORDER BY e.title,e.entry_id LIMIT 50`, []any{fmt.Sprintf("clip %07d", n-50), n - 50}},
		{"direct videos newest", `SELECT e.entry_id FROM local_personal_entries e WHERE e.library_id=7 AND e.scope='Archive' AND e.kind=1 AND e.direct=1 ORDER BY e.mtime DESC,e.entry_id DESC LIMIT 50`, nil},
		{"recursive videos by date", `SELECT e.entry_id FROM local_personal_entries e WHERE e.library_id=7 AND e.scope='' AND e.kind=1 ORDER BY e.mtime,e.entry_id LIMIT 50`, nil},
		{"Recently Added", `SELECT p.file_id FROM local_personal p JOIN local_files f ON f.id=p.file_id WHERE p.library_id=7 ORDER BY p.mtime DESC,p.file_id DESC LIMIT 50`, nil},
		{"console personal list", `SELECT p.file_id FROM local_personal p JOIN local_files f ON f.id=p.file_id WHERE p.library_id=7 ORDER BY p.folder_chain,p.title,p.file_id LIMIT 50`, nil},
		{"viewer rank count", `SELECT c.prefix,c.total,
			COALESCE((SELECT w.total FROM local_personal_rank_watch w
			WHERE w.library_id=c.library_id AND w.scope=c.scope AND w.kind=c.kind AND w.coverage=c.coverage
				AND w.ordering=c.ordering AND w.prefix=c.prefix AND w.user_id=2 LIMIT 1),0),c.split
		FROM local_personal_rank_counts c
		WHERE c.library_id=7 AND c.scope='Archive' AND c.kind=1 AND c.coverage=1 AND c.ordering=0 AND c.parent=''
		ORDER BY c.prefix`, nil},
		{"dense unwatched leaf anti-join", `SELECT r.entry_id FROM local_personal_rank_rows r
		WHERE r.library_id=7 AND r.scope='Archive' AND r.kind=1 AND r.coverage=1 AND r.ordering=0 AND r.sort_key>=? AND r.sort_key<?
		AND NOT EXISTS(SELECT 1 FROM state_watch w WHERE w.user_id=2 AND w.rating_key=r.entry_id+? AND w.view_count>0 LIMIT 1 OFFSET 0)
		ORDER BY r.sort_key LIMIT 50`, []any{fmt.Sprintf("%x", fmt.Sprintf("clip %07d", n-49)), fmt.Sprintf("%x", fmt.Sprintf("clip %07d", n)) + "~", int64(core.LocalKey(0))}},
	}
	prefix := "EXPLAIN QUERY PLAN "
	if dialect == store.Postgres {
		prefix = "EXPLAIN (ANALYZE, BUFFERS) "
	}
	for _, probe := range probes {
		fmt.Fprintf(out, "\n%s\n\n```text\n", probe.name)
		rows, err := db.QueryContext(ctx, prefix+probe.query, probe.args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var line string
			if dialect == store.Postgres {
				err = rows.Scan(&line)
			} else {
				var id, parent, unused int
				err = rows.Scan(&id, &parent, &unused, &line)
			}
			if err != nil {
				_ = rows.Close()
				return err
			}
			fmt.Fprintln(out, line)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		fmt.Fprintln(out, "```")
	}
	return nil
}
