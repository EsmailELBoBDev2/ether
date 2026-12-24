package livetv

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func guideCleanupFixture(t *testing.T, now func() time.Time) (*Service, func(string) int) {
	t.Helper()
	db := store.OpenTest(t)
	s := testService(t, Options{DB: db, Now: now})
	return s, func(query string) (n int) {
		t.Helper()
		if err := db.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

// waitGuideCleanup returns when no old guide is left.
func waitGuideCleanup(t *testing.T, s *Service) {
	t.Helper()
	for old := 1; old != 0; time.Sleep(time.Millisecond) {
		if err := s.o.DB.QueryRowContext(t.Context(), oldGuides).Scan(&old); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	storedProgrammes = `SELECT COUNT(*) FROM livetv_programmes`
	oldGuides        = `SELECT COUNT(*) FROM livetv_guide_generations WHERE active=0`
)

// Refresh after refresh of a large guide stores one guide, also after one was
// cut off in the middle and when a source goes. Runs on PostgreSQL too with
// ETHER_TEST_POSTGRES set.
func TestGuideRefreshesKeepOneGuide(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Hour)
	s, count := guideCleanupFixture(t, nil)
	refresh := func(ctx context.Context, id string, round int) error {
		m3u, xml := bigGuide(base.Add(time.Duration(round)*time.Minute), 3, 60, func(int, int) string { return "TV-G" })
		_, err := s.ImportSource(ctx, Source{ID: id, Name: id, Playlist: m3u, Guide: xml})
		return err
	}
	const guide = 3 * 60
	if err := refresh(t.Context(), "other", 0); err != nil {
		t.Fatal(err)
	}
	for round := range 10 {
		if round == 5 {
			// A refresh that stops after its first rows leaves the others.
			ctx, cancel := context.WithCancel(t.Context())
			at := base.Add(20 * time.Second)
			var ps []Programme
			for i := range 3 * guideImportBatch {
				start := at.Add(time.Duration(i) * time.Minute)
				ps = append(ps, Programme{ChannelID: "ch0", Start: start, End: start.Add(time.Minute)})
			}
			plan, err := planProgrammes(ps)
			if err != nil {
				t.Fatal(err)
			}
			write, size, page := s.guideWriter(ctx, "big")
			if _, err := applyProgrammes(ctx, s.o.DB, write, size, page, "big", plan, base, nil, nil, func(int) { cancel() }); err == nil {
				t.Fatal("the refresh was not cut off")
			}
			cancel()
			if n := count(storedProgrammes); n <= 2*guide || n >= 2*guide+len(ps) {
				t.Fatalf("%d programmes stored after a refresh that was cut off", n)
			}
		}
		if err := refresh(t.Context(), "big", round); err != nil {
			t.Fatal(err)
		}
		if n, old := count(storedProgrammes), count(oldGuides); n != 2*guide || old != 0 {
			t.Fatalf("refresh %d left %d programmes and %d old guides", round+1, n, old)
		}
	}
	// Without its last source Live TV is off, and its guide goes all the same.
	for left, id := range []string{"big", "other"} {
		if err := s.DeleteSource(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		waitGuideCleanup(t, s)
		if n, want := count(storedProgrammes), (1-left)*guide; n != want {
			t.Fatalf("%d programmes stored after source %q went, want %d", n, id, want)
		}
	}
}

// A refresh writes the airings that changed and no others, whatever their
// number. Nobody sees an empty guide while it does.
func TestGuideRefreshWritesOnlyWhatChanged(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Hour)
	s, count := guideCleanupFixture(t, nil)
	if store.DialectOf(s.o.DB) != store.SQLite {
		t.Skip("reads rowids")
	}
	const channels, each, changed = 5, 100, 250 // more than one batch
	refresh := func(rating string) {
		t.Helper()
		m3u, xml := bigGuide(base, channels, each, func(c, p int) string {
			if c*each+p < changed {
				return rating
			}
			return "TV-G"
		})
		if _, err := s.ImportSource(t.Context(), Source{ID: "big", Name: "big", Playlist: m3u, Guide: xml}); err != nil {
			t.Fatal(err)
		}
	}
	refresh("TV-G")
	for _, q := range []string{
		`CREATE TABLE test_writes(kind TEXT)`,
		`CREATE TRIGGER test_insert AFTER INSERT ON livetv_programmes BEGIN INSERT INTO test_writes VALUES('insert'); END`,
		`CREATE TRIGGER test_update AFTER UPDATE ON livetv_programmes BEGIN INSERT INTO test_writes VALUES('update'); END`,
		`CREATE TRIGGER test_delete AFTER DELETE ON livetv_programmes BEGIN INSERT INTO test_writes VALUES('delete'); END`,
	} {
		if _, err := s.o.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	refresh("TV-MA")
	if n, all := count(`SELECT COUNT(*) FROM test_writes WHERE kind='update'`), count(`SELECT COUNT(*) FROM test_writes`); n != changed || all != changed {
		t.Fatalf("a refresh with %d changes updated %d programmes with %d writes", changed, n, all)
	}
	if n := count(`SELECT COUNT(*) FROM livetv_active_programmes WHERE source_id='big'`); n != channels*each {
		t.Fatalf("%d programmes shown, want %d", n, channels*each)
	}
}

// A provider that moves its times replaces every airing. At no moment of the
// refresh has a channel two airings at one time: what is on now decides what a
// viewer with limits may watch. A channel somebody watches comes first, and
// what a viewer may see counts as changed once for all airings, at the end.
func TestMovedTimesNeverStandBesideTheOldOnes(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Hour)
	s, count := guideCleanupFixture(t, nil)
	const channels, each = 4, 130 // more than one turn for a channel
	guide := func(moved time.Duration) (string, string) {
		return bigGuide(base.Add(moved), channels, each, func(int, int) string { return "TV-G" })
	}
	refresh := func(moved time.Duration) {
		t.Helper()
		m3u, xml := guide(moved)
		if _, err := s.ImportSource(t.Context(), Source{ID: "big", Name: "big", Playlist: m3u, Guide: xml}); err != nil {
			t.Fatal(err)
		}
	}
	const (
		epoch   = `SELECT generation FROM viewer_policy_generation WHERE id=1`
		doubled = `SELECT COUNT(*) FROM livetv_programmes a JOIN livetv_programmes b
			ON b.source_id=a.source_id AND b.channel_id=a.channel_id AND b.start_ms>a.start_ms AND b.start_ms<a.end_ms`
	)
	refresh(0)
	before := count(epoch)
	refresh(0)
	if after := count(epoch); after != before {
		t.Fatalf("an unchanged guide moved the viewer policy from %d to %d", before, after)
	}
	refresh(5 * time.Minute)
	// One step for the source, whose uploaded guide is another one, and one
	// for all its airings.
	if after := count(epoch); after != before+2 {
		t.Fatalf("a changed guide moved the viewer policy from %d to %d, want two steps", before, after)
	}

	_, xml := guide(10 * time.Minute)
	g, err := ParseXMLTV(strings.NewReader(xml))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planProgrammes(g.Programmes)
	if err != nil {
		t.Fatal(err)
	}
	ordered := []string{}
	turns := 0
	write := func(_ int, write func(*sql.Tx) error) error {
		tx, err := s.o.DB.BeginTx(t.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := write(tx); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		turns++
		if n := count(doubled); n != 0 {
			t.Fatalf("after turn %d, %d airings overlap the next one", turns, n)
		}
		var channel string
		if err := s.o.DB.QueryRowContext(t.Context(), `SELECT channel_id FROM livetv_programmes
			WHERE start_ms=? ORDER BY channel_id LIMIT 1`, base.Add(10*time.Minute).UnixMilli()).Scan(&channel); err != nil {
			return err
		}
		ordered = append(ordered, channel)
		return nil
	}
	first := g.Programmes[len(g.Programmes)-1].ChannelID
	got, err := applyProgrammes(t.Context(), s.o.DB, write, fixedGuideBatch(40), 100, "big", plan, base, nil, map[string]bool{first: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProgrammesWritten != channels*each || got.ProgrammesDeleted != channels*each || turns < 2*channels {
		t.Fatalf("wrote %+v in %d turns", got, turns)
	}
	if ordered[0] != first {
		t.Fatalf("channel %q was written before the watched %q", ordered[0], first)
	}
	if n := count(storedProgrammes); n != channels*each {
		t.Fatalf("%d programmes stored, want %d", n, channels*each)
	}
}

// A refresh that is killed after any of its turns has told nobody what it
// changed. The next one does, also when it finds nothing left to write.
func TestKilledRefreshIsSignalledByTheNext(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Hour)
	s, count := guideCleanupFixture(t, nil)
	const epoch = `SELECT generation FROM viewer_policy_generation WHERE id=1`
	m3u, xml := bigGuide(base, 2, 50, func(int, int) string { return "TV-G" })
	src := Source{ID: "big", Name: "big", Playlist: m3u, Guide: xml}
	refresh := func() {
		t.Helper()
		if _, err := s.ImportSource(t.Context(), src); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	g, err := ParseXMLTV(strings.NewReader(xml))
	if err != nil {
		t.Fatal(err)
	}
	killed := errors.New("killed")
	for stop, cut := 1, true; cut; stop++ {
		// Every row differs from what the provider sends.
		if _, err := s.o.DB.ExecContext(t.Context(), `UPDATE livetv_programmes SET data=data||' '`); err != nil {
			t.Fatal(err)
		}
		plan, err := planProgrammes(g.Programmes)
		if err != nil {
			t.Fatal(err)
		}
		before, turns := count(epoch), 0
		write := markGuideWrites(t.Context(), func(_ int, write func(*sql.Tx) error) error {
			if turns++; turns > stop {
				return killed
			}
			tx, err := s.o.DB.BeginTx(t.Context(), nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := write(tx); err != nil {
				return err
			}
			return tx.Commit()
		}, "big")
		_, err = applyProgrammes(t.Context(), s.o.DB, write, fixedGuideBatch(30), 100, "big", plan, base, nil, nil, nil)
		if cut = err != nil; cut && !errors.Is(err, killed) {
			t.Fatal(err)
		}
		if n := count(epoch); n != before {
			t.Fatalf("a refresh signalled before its end, after turn %d", stop)
		}
		refresh()
		if n := count(epoch); n != before+1 {
			t.Fatalf("a refresh killed after turn %d was signalled %d times", stop, n-before)
		}
		if n := count(`SELECT COUNT(*) FROM livetv_source_refresh WHERE id LIKE 'unsignalled-guide:%'`); n != 0 {
			t.Fatalf("%d marks left", n)
		}
	}
	before := count(epoch)
	if err := s.signalUnfinishedGuides(t.Context()); err != nil || count(epoch) != before {
		t.Fatalf("a start signalled without a mark, %v", err)
	}
	if _, err := s.o.DB.ExecContext(t.Context(), `INSERT INTO livetv_source_refresh(id,updated_ms) VALUES('unsignalled-guide:big',0)`); err != nil {
		t.Fatal(err)
	}
	if err := s.signalUnfinishedGuides(t.Context()); err != nil || count(epoch) != before+1 {
		t.Fatalf("a start did not signal a killed refresh, %v", err)
	}
}

// A server that already stores old guides beside the current one, as the betas
// of 0.4.2 left them, goes on with the current one and removes the others. A
// refresh does not wait for that, and neither does a source whose only guide is
// being removed.
func TestRefreshBesideOldGuides(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	s, count := guideCleanupFixture(t, nil)
	if store.DialectOf(s.o.DB) != store.SQLite {
		t.Skip("PostgreSQL stores no old guides")
	}
	const channels, each = 3, 60
	refresh := func(minutes int) {
		t.Helper()
		m3u, xml := bigGuide(now.Add(time.Duration(minutes)*time.Minute), channels, each, func(int, int) string { return "TV-G" })
		if _, err := s.ImportSource(t.Context(), Source{ID: "big", Name: "big", Playlist: m3u, Guide: xml}); err != nil {
			t.Fatal(err)
		}
		if n := count(`SELECT COUNT(*) FROM livetv_active_programmes WHERE source_id='big'`); n != channels*each {
			t.Fatalf("%d programmes shown, want %d", n, channels*each)
		}
	}
	exec := func(queries ...string) {
		t.Helper()
		for _, q := range queries {
			if _, err := s.o.DB.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
	}
	refresh(0)
	exec(`INSERT INTO livetv_guide_generations(storage_id,source_id,active) VALUES('current','big',1),('big','big',0)`,
		`INSERT INTO livetv_programmes(source_id,channel_id,start_ms,end_ms,data,title_key)
			SELECT 'current',channel_id,start_ms,end_ms,data,title_key FROM livetv_programmes WHERE source_id='big'`)
	refresh(1)
	if n := count(`SELECT COUNT(*) FROM livetv_programmes WHERE source_id='current'`); n != channels*each {
		t.Fatalf("%d programmes in the guide of before, want %d", n, channels*each)
	}
	waitGuideCleanup(t, s)
	exec(`UPDATE livetv_guide_generations SET active=0`,
		`INSERT INTO livetv_guide_generations(storage_id,source_id) VALUES('big','big')`)
	refresh(2)
	waitGuideCleanup(t, s)
	refresh(3)
	if n := count(storedProgrammes); n != channels*each {
		t.Fatalf("%d programmes stored, want %d", n, channels*each)
	}
}

// A server that already stores several old guides removes them all by itself.
func TestSeveralOldGuidesAreRemoved(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	s, count := guideCleanupFixture(t, nil)
	if store.DialectOf(s.o.DB) != store.SQLite {
		t.Skip("PostgreSQL stores no old guides")
	}
	const channels, each = 3, 60
	m3u, xml := bigGuide(now, channels, each, func(int, int) string { return "TV-G" })
	if _, err := s.ImportSource(t.Context(), Source{ID: "big", Name: "big", Playlist: m3u, Guide: xml}); err != nil {
		t.Fatal(err)
	}
	waitGuideCleanup(t, s)

	release, err := s.acquireRefresh(t.Context(), "big") // holds the background pass
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"old-1", "old-2", "old-3"} {
		for _, q := range []string{
			`INSERT INTO livetv_guide_generations(storage_id,source_id,active) VALUES('` + old + `','big',0)`,
			`INSERT INTO livetv_programmes(source_id,channel_id,start_ms,end_ms,data)
				SELECT '` + old + `',channel_id,start_ms,end_ms,data FROM livetv_programmes WHERE source_id='big'`,
		} {
			if _, err := s.o.DB.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := count(storedProgrammes); n != 4*channels*each {
		t.Fatalf("%d programmes stored", n)
	}
	release()
	s.startGuideCleanup()
	waitGuideCleanup(t, s)
	if n, old := count(storedProgrammes), count(oldGuides); n != channels*each || old != 0 {
		t.Fatalf("%d programmes and %d old guides left, want %d and none", n, old, channels*each)
	}
	if n := count(`SELECT COUNT(*) FROM livetv_active_programmes WHERE source_id='big'`); n != channels*each {
		t.Fatalf("the guide shows %d programmes, want %d", n, channels*each)
	}
}

// A guide whose removal a restart cut off goes after the next start, also when
// no channel is left.
func TestOldGuideIsRemovedAfterRestart(t *testing.T) {
	db := store.OpenTest(t)
	if store.DialectOf(db) != store.SQLite {
		t.Skip("PostgreSQL stores no old guides")
	}
	for _, q := range []string{
		`INSERT INTO livetv_guide_generations(storage_id,source_id,active) VALUES('old','gone',0)`,
		`INSERT INTO livetv_programmes(source_id,channel_id,start_ms,end_ms,data) VALUES('old','ch',1,2,'{}')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	waitGuideCleanup(t, testService(t, Options{DB: db}))
	var n int
	if err := db.QueryRowContext(t.Context(), storedProgrammes).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d programmes left, %v", n, err)
	}
}

// A copy, backup or check that keeps the write-ahead log over its budget holds
// a large import up only for its allowance.
func TestGuideImportGoesOnWhileTheLogIsHeld(t *testing.T) {
	ctx := store.WithSQLiteBackgroundWriter(t.Context())
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer store.BeginLongRead(db, "test")()
	reader, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	var n int
	if err := reader.QueryRowContext(ctx, storedProgrammes).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE test_log AS SELECT zeroblob(80*1024*1024) AS filler`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if store.WaitWALBudget(short, db) == nil {
		t.Fatal("the log is not held")
	}
	s := testService(t, Options{DB: db})
	if _, err := db.ExecContext(ctx, `INSERT INTO livetv_sources(id,data) VALUES('new','{}')`); err != nil {
		t.Fatal(err)
	}
	rows := make([]int64, 3*guideImportBatch)
	for i := range rows {
		rows[i] = int64(i)
	}
	write, size := s.sqliteGuideWriter(ctx, "new", 20*time.Millisecond)
	if err := writeGuideRows(write, size, rows, func(tx *sql.Tx, rows []int64) error {
		var args []any
		for _, at := range rows {
			args = append(args, "new", "ch", at, at+1, "{}")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO livetv_programmes(source_id,channel_id,start_ms,end_ms,data) VALUES `+batchValues("(?,?,?,?,?)", len(rows)), args...)
		return err
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, storedProgrammes).Scan(&n); err != nil || n != len(rows) {
		t.Fatalf("%d of %d programmes stored, %v", n, len(rows), err)
	}
}
