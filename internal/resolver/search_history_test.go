package resolver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// searchTrace is a decision over n candidates: the first is the winner and
// every seventh carries a copy another source returned.
func searchTrace(key core.RatingKey, n int) Trace {
	tr := Trace{At: time.Unix(1_800_000_000, 0), TitleKey: key, TitleName: "The Signal"}
	if key.Kind() == core.KindEpisode {
		tr.ShowKey = key.Parent().Parent()
	}
	for i := range n {
		c := CandidateTrace{ReleaseID: fmt.Sprintf("r%04d", i), Name: fmt.Sprintf("The.Signal.S01E01.1080p.WEB-DL.x264-G%04d", i),
			Indexer: "geek", IndexerID: "geek", Size: int64(1+i) << 20, Height: 1080, Score: float64(n - i), rank: i + 1}
		if i%7 == 3 {
			c.src.fallbacks = []core.Release{{ID: fmt.Sprintf("d%04d", i), Name: c.Name, Indexer: "slug", IndexerID: "slug", Size: c.Size}}
		}
		tr.Candidates = append(tr.Candidates, c)
	}
	if n > 0 {
		tr.Winner = tr.Candidates[0].ReleaseID
	}
	return tr
}

func storedSearch(t *testing.T, svc *Service, id int64) []SearchCandidate {
	t.Helper()
	rows, err := svc.HistorySearch(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// Sequence -> required result for the stored search, on SQLite and (with
// ETHER_TEST_POSTGRES) PostgreSQL.
func TestStoredSearchRoundTrip(t *testing.T) {
	for _, n := range []int{1, 50, 1000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			ctx := t.Context()
			db := store.OpenTest(t)
			svc := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{})
			defer svc.Close()
			key := core.EpisodeKey(77, 1, 1)
			svc.queueHistory(searchTrace(key, n), nil)
			if err := svc.flushBookkeeping(ctx); err != nil {
				t.Fatal(err)
			}
			items, total, err := svc.History(ctx, HistoryFilter{ShowKey: key.Parent().Parent()})
			if err != nil || total != 1 || len(items) != 1 {
				t.Fatalf("show listing %+v total=%d err=%v", items, total, err)
			}
			h := items[0]
			if !h.SearchStored || h.StoredCandidates != n || h.Candidates != n || h.ShowKey != key.Parent().Parent() || h.Background {
				t.Fatalf("listed record %+v", h)
			}
			entry, err := svc.HistoryEntry(ctx, h.ID)
			if err != nil || entry.Trace == nil || len(entry.Trace.Candidates) != min(n, maxTraceCandidates) {
				t.Fatalf("trace column changed: %+v %v", entry.Trace, err)
			}
			rows := storedSearch(t, svc, h.ID)
			dups := 0
			for i := range n {
				if i%7 == 3 {
					dups++
				}
			}
			if len(rows) != n+dups {
				t.Fatalf("stored %d rows, want %d", len(rows), n+dups)
			}
			if rows[0].ReleaseID != "r0000" || rows[0].Disposition != DispositionPicked {
				t.Fatalf("first row %+v", rows[0])
			}
			primary := 0
			for i, r := range rows {
				if r.DuplicateOf == 0 {
					want := DispositionLowerRanked
					if primary == 0 {
						want = DispositionPicked
					}
					if r.ReleaseID != fmt.Sprintf("r%04d", primary) || r.Disposition != want || r.Rank != primary+1 {
						t.Fatalf("row %d = %+v", i, r)
					}
					primary++
					continue
				}
				parent := rows[r.DuplicateOf-1]
				if r.Disposition != DispositionDuplicate || parent.Name != r.Name || r.IndexerID != "slug" || parent.IndexerID != "geek" {
					t.Fatalf("duplicate row %d = %+v of %+v", i, r, parent)
				}
			}
		})
	}
}

// Rows written before full search history, as an older binary writes them,
// still list and open, and say that no search was stored.
func TestHistoryLegacyRowsStillRead(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	svc := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{})
	defer svc.Close()
	tr := searchTrace(core.MovieKey(603), 3)
	raw, _ := json.Marshal(tr)
	if _, err := db.ExecContext(ctx, `INSERT INTO resolver_history(resolved_at, rating_key, title_name, profile, release_id, release_name, indexer, size, error, failover, pinned, candidates, trace)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, time.Now().Unix(), int64(tr.TitleKey), "The Signal", "1080p", tr.Winner, "", "geek", 1, "", 0, 0, 3, string(raw)); err != nil {
		t.Fatal(err)
	}
	items, total, err := svc.History(ctx, HistoryFilter{})
	if err != nil || total != 1 || items[0].SearchStored || items[0].StoredCandidates != 0 || items[0].Candidates != 3 {
		t.Fatalf("legacy listing %+v total=%d err=%v", items, total, err)
	}
	entry, err := svc.HistoryEntry(ctx, items[0].ID)
	if err != nil || entry.Trace == nil || len(entry.Trace.Candidates) != 3 {
		t.Fatalf("legacy entry %+v err=%v", entry, err)
	}
	if rows := storedSearch(t, svc, items[0].ID); rows != nil {
		t.Fatalf("legacy row has a stored search: %+v", rows)
	}
	h := svc.ConsoleHandler(ConsoleDeps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/history/%d?candidates=all", items[0].ID), nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"searchStored":false`) || strings.Contains(rec.Body.String(), `"search":`) {
		t.Fatalf("legacy API %d %s", rec.Code, rec.Body.String())
	}
}

// Background searches keep one row per title, replaced by the next one;
// foreground searches append. Old readers see foreground rows only.
func TestBackgroundSearchKeepsOneRowPerTitle(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	svc := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{})
	defer svc.Close()
	a, b := core.MovieKey(603), core.MovieKey(604)
	queue := func(key core.RatingKey, background bool, winner int) {
		tr := searchTrace(key, 5)
		tr.Speculative, tr.Winner = background, tr.Candidates[winner].ReleaseID
		svc.queueHistory(tr, nil)
		if err := svc.flushBookkeeping(ctx); err != nil {
			t.Fatal(err)
		}
	}
	queue(a, true, 0)
	queue(a, false, 1)
	queue(a, true, 2)
	queue(b, true, 3)
	queue(a, true, 4)
	queue(a, false, 1)
	items, total, err := svc.History(ctx, HistoryFilter{})
	if err != nil || total != 2 || items[0].Background || items[1].Background {
		t.Fatalf("default listing %+v total=%d err=%v", items, total, err)
	}
	items, total, err = svc.History(ctx, HistoryFilter{TitleKey: a, Background: true})
	if err != nil || total != 3 {
		t.Fatalf("title listing with background %+v total=%d err=%v", items, total, err)
	}
	var background []HistoryRecord
	for _, h := range items {
		if h.Background {
			background = append(background, h)
		}
	}
	if len(background) != 1 || background[0].ReleaseID != "r0004" || !background[0].SearchStored {
		t.Fatalf("background rows for the title: %+v", background)
	}
	var rows, searches int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM resolver_history`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM resolver_history_candidates`).Scan(&searches); err != nil {
		t.Fatal(err)
	}
	if rows != 4 || searches != 4 {
		t.Fatalf("%d rows and %d stored searches, want 4 and 4 (replaced searches removed)", rows, searches)
	}
	if got := svc.lastSearchedTrace(ctx, a, time.Unix(1_900_000_000, 0)); got == nil || got.Speculative || got.Winner != "r0001" {
		t.Fatalf("support capture did not read the latest foreground search: %+v", got)
	}
	// Past the age limit, foreground rows go and each title keeps its
	// background row.
	later := time.Unix(1_800_000_000, 0).Add(100 * 24 * time.Hour)
	svc.now = func() time.Time { return later }
	tr := searchTrace(b, 5)
	tr.At = later
	svc.queueHistory(tr, nil)
	if err := svc.flushBookkeeping(ctx); err != nil {
		t.Fatal(err)
	}
	items, _, err = svc.History(ctx, HistoryFilter{Background: true})
	var kept []string
	for _, h := range items {
		kept = append(kept, fmt.Sprintf("%d/%t", h.TitleKey, h.Background))
	}
	if err != nil || fmt.Sprint(kept) != fmt.Sprintf("[%d/false %d/true %d/true]", b, a, b) {
		t.Fatalf("after the age limit: %v %v", kept, err)
	}
}

// Each disposition comes from a decision the resolver recorded; a row whose
// fate was not recorded says so instead of guessing.
func TestSearchDispositions(t *testing.T) {
	grabErr := errors.New("nzb fetch: indexer answered with an HTML page (912 bytes)")
	cases := []struct {
		name  string
		trace Trace
		c     CandidateTrace
		want  string
	}{
		{"winner", Trace{Winner: "w"}, CandidateTrace{ReleaseID: "w", rank: 2}, DispositionPicked},
		{"failover exclusion", Trace{Winner: "w"}, CandidateTrace{Rejected: true, Reason: "excluded (already tried)"}, DispositionExcludedFailover},
		{"validation budget", Trace{}, CandidateTrace{Attempted: true, err: errHealthBudget}, DispositionSkippedBudget},
		{"grab failed", Trace{}, CandidateTrace{Attempted: true, Rejected: true, FetchDuration: time.Second, err: grabErr, Reason: grabErr.Error()}, DispositionFailedGrab},
		{"health failed", Trace{}, CandidateTrace{Attempted: true, Rejected: true, HealthChecked: true, Reason: "health: unhealthy"}, DispositionFailedHealth},
		{"marked bad", Trace{}, CandidateTrace{Rejected: true, Reason: "marked bad: missing articles"}, DispositionKnownBad},
		{"owner block", Trace{}, CandidateTrace{Rejected: true, Reason: "Blocked for this title by the owner"}, DispositionKnownBad},
		{"recent failure", Trace{}, CandidateTrace{Rejected: true, Reason: "source recently failed health check; retrying later"}, DispositionKnownBad},
		{"policy", Trace{}, CandidateTrace{Rejected: true, Reason: "cam not allowed"}, DispositionRejectedPolicy},
		{"ranked below the winner", Trace{Winner: "w"}, CandidateTrace{rank: 3}, DispositionLowerRanked},
		{"rank not recorded", Trace{Winner: "w"}, CandidateTrace{}, DispositionNotPicked},
		{"checked, another picked", Trace{Winner: "w"}, CandidateTrace{Attempted: true, HealthChecked: true, Healthy: true}, DispositionNotPicked},
		{"limit reached, no winner", Trace{Outcome: core.AttemptOutcome{Code: "more_candidates"}}, CandidateTrace{}, DispositionSkippedBudget},
		{"deadline, no winner", Trace{Outcome: core.AttemptOutcome{Code: "timeout"}}, CandidateTrace{}, DispositionSkippedBudget},
		{"nothing recorded", Trace{}, CandidateTrace{}, DispositionNotTried},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := tc.trace
			winner := CandidateTrace{ReleaseID: "w", rank: 1}
			tr.Candidates = []CandidateTrace{tc.c, winner}
			recordCandidateOutcomes(&tr)
			got := (&Service{}).searchCandidates(tr, tr.Candidates)
			if got[0].Disposition != tc.want {
				t.Fatalf("disposition %q, want %q (outcome %+v)", got[0].Disposition, tc.want, tr.Candidates[0].Outcome)
			}
		})
	}
}

// linkStripper is an indexer that strips its own credentials from links of
// releases it issued, as the indexer manager does, and leaves others alone.
type linkStripper struct{ fakeIndexer }

func (l *linkStripper) EnabledIndexers() []core.IndexerSearchStatus {
	return []core.IndexerSearchStatus{{IndexerID: "geek", Indexer: "geek"}}
}

func (l *linkStripper) EnabledIndexerStatuses(string) []core.IndexerSearchStatus {
	return l.EnabledIndexers()
}

func (l *linkStripper) StripLinkAuth(r core.Release) core.Release {
	if r.IndexerID != "geek" {
		return r
	}
	u, _ := url.Parse(r.NZBURL)
	q := u.Query()
	q.Del("apikey")
	u.RawQuery = q.Encode()
	r.NZBURL = u.String()
	return r
}

// No credential, signed link, token or response body reaches a stored search.
func TestStoredSearchKeepsNoSecrets(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	svc := New(&linkStripper{}, fakeHealth{}, db, testCfg(), Options{})
	defer svc.Close()
	secrets := []string{"GEEKAPIKEY123", "SLUGAPIKEY456", "PASSKEY789", "HEADERTOKEN", "SIGNEDSIG", "BODYKEY", "BEARERTOKEN99"}
	usenet := core.Release{ID: "u1", Name: "A.1080p-G", IndexerID: "geek", Indexer: "geek", NZBURL: "https://geek.example/api?t=get&id=u1&apikey=GEEKAPIKEY123"}
	unknown := core.Release{ID: "u2", Name: "B.1080p-G", IndexerID: "slug", Indexer: "slug", NZBURL: "https://slug.example/getnzb/u2?apikey=SLUGAPIKEY456"}
	pathKey := core.Release{ID: "u3", Name: "C.1080p-G", IndexerID: "slug", Indexer: "slug", NZBURL: "https://slug.example/dl/SLUGAPIKEY456/u3.nzb"}
	torrent := core.Release{ID: "t1", Name: "D.1080p-G", IndexerID: "geek", Protocol: core.ProtocolTorrent, InfoHash: "ABCDEF0123456789ABCDEF0123456789ABCDEF01",
		MagnetURL: "magnet:?xt=urn:btih:abcdef&tr=https%3A%2F%2Ftracker.example%2Fannounce%3Fpasskey%3DPASSKEY789",
		NZBURL:    "https://tracker.example/download/1?passkey=PASSKEY789"}
	stream := core.Release{ID: "s1", Name: "E.1080p-G", IndexerID: "geek", Protocol: core.ProtocolHTTP,
		StreamURL: "https://cdn.example/v.mkv?sig=SIGNEDSIG", StreamHeaders: map[string]string{"Authorization": "Bearer HEADERTOKEN"}}
	usenet.Fallbacks = []core.Release{unknown}
	tr := Trace{At: time.Now(), TitleKey: core.MovieKey(603), Winner: "u1"}
	for i, rel := range []core.Release{usenet, pathKey, torrent, stream} {
		c := CandidateTrace{ReleaseID: rel.ID, Name: rel.Name, IndexerID: rel.IndexerID, Indexer: rel.Indexer, src: sourceOf(rel), rank: i + 1}
		if rel.ID == "u3" {
			c.Attempted, c.Rejected, c.FetchDuration = true, true, time.Second
			c.Reason = "nzb fetch: 403 Authorization: Bearer BEARERTOKEN99 <html><body>apikey=BODYKEY</body></html>"
		}
		tr.Candidates = append(tr.Candidates, c)
	}
	svc.queueHistory(tr, nil)
	if err := svc.flushBookkeeping(ctx); err != nil {
		t.Fatal(err)
	}
	var blob []byte
	if err := db.QueryRowContext(ctx, `SELECT data FROM resolver_history_candidates`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	dec, _ := searchDecoder()
	raw, err := dec.DecodeAll(blob[1:], nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("stored search holds %s: %s", secret, raw)
		}
	}
	if strings.Contains(string(raw), "<html") || strings.Contains(string(raw), "magnet:") || strings.Contains(string(raw), "cdn.example") {
		t.Fatalf("stored search holds a body or a non-NZB link: %s", raw)
	}
	rows, err := decodeSearch(blob)
	if err != nil || len(rows) != 5 {
		t.Fatalf("rows %+v err=%v", rows, err)
	}
	links := map[string]string{}
	for _, r := range rows {
		links[r.ReleaseID] = r.Link
	}
	if links["u1"] != "https://geek.example/api?id=u1&t=get" || links["u2"] != "" || links["u3"] != "" || links["t1"] != "" || links["s1"] != "" {
		t.Fatalf("links %v", links)
	}
	if rows[0].Disposition != DispositionPicked || rows[1].DuplicateOf != 1 || rows[3].InfoHash != strings.ToLower(torrent.InfoHash) {
		t.Fatalf("rows %+v", rows)
	}
}

// A full queue drops history writes instead of waiting; the next written
// row records how many were lost before it.
func TestDroppedHistoryLeavesVisibleGap(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	svc := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{})
	defer svc.Close()
	release := holdBookkeeping(t, svc)
	const queued = 300
	for i := range queued {
		svc.queueHistory(searchTrace(core.MovieKey(int64(1000+i)), 2), nil)
	}
	release()
	if err := svc.flushBookkeeping(ctx); err != nil {
		t.Fatal(err)
	}
	items, total, err := svc.History(ctx, HistoryFilter{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	lost := 0
	for _, h := range items {
		lost += h.UnrecordedBefore
	}
	if total >= queued || lost == 0 || total+lost != queued {
		t.Fatalf("%d written and %d recorded as lost, want %d in all with some lost", total, lost, queued)
	}
}

// A large stored search never pushes a selected release out of a full queue:
// with only selected releases waiting, the search keeps its compact row and
// reports that its candidates were not stored.
func TestLargeSearchNeverDisplacesSelectedRelease(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	svc := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{})
	defer svc.Close()
	release := holdBookkeeping(t, svc)
	foreground := context.WithValue(ctx, requestBookkeepingKey{}, true)
	var written atomic.Int64
	const choices = 255
	for range choices {
		svc.persistChoice(foreground, func(context.Context) error { written.Add(1); return nil })
	}
	svc.queueHistory(searchTrace(core.MovieKey(9), 1000), nil)
	release()
	if err := svc.flushBookkeeping(ctx); err != nil {
		t.Fatal(err)
	}
	items, _, err := svc.History(ctx, HistoryFilter{})
	if written.Load() != choices || err != nil || len(items) != 1 || items[0].SearchStored || items[0].StoredCandidates != 0 {
		t.Fatalf("%d of %d selected releases written; history %+v %v", written.Load(), choices, items, err)
	}
}

// countingIndexer counts NZB fetches as well as searches.
type countingIndexer struct {
	fakeIndexer
	fetches atomic.Int64
}

func (c *countingIndexer) FetchNZB(ctx context.Context, r core.Release) ([]byte, error) {
	c.fetches.Add(1)
	return c.fakeIndexer.FetchNZB(ctx, r)
}

// Storing the full search never makes Play wait or read: a Play resolve over
// 50 or 1,000 candidates returns while the history worker is stuck, runs no
// history statement on its own context, makes one search, one NZB fetch and
// one health check, and the search is stored once the worker runs.
func TestPlayResolveUnchangedBySearchHistory(t *testing.T) {
	for _, n := range []int{50, 1000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			db := store.OpenTest(t)
			var releases []core.Release
			for i := range n {
				releases = append(releases, rel(fmt.Sprintf("r%04d", i), fmt.Sprintf("The.Signal.1999.1080p.WEB-DL.DDP5.1.H.264-G%04d", i), 8000+int64(i)))
			}
			idx := &countingIndexer{fakeIndexer: fakeIndexer{releases: releases}}
			checks := &atomic.Int64{}
			svc := New(idx, fakeHealth{checks: checks}, db, testCfg(), Options{})
			defer svc.Close()
			release := holdBookkeeping(t, svc)
			defer release()
			ctx, stats := store.WithQueryStats(ctx)
			stats.TrackAllStatements()
			if res, err := svc.Resolve(ctx, core.ResolveRequest{Title: matrixTitle(), Client: webCaps()}); err != nil || res == nil {
				t.Fatalf("resolve %+v %v", res, err)
			}
			var rows int
			if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM resolver_history`).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("history written before the worker ran: %d %v", rows, err)
			}
			if idx.searches.Load() != 1 || idx.fetches.Load() != 1 || checks.Load() != 1 || stats.Writes() != 0 {
				t.Fatalf("Play made %d searches, %d fetches, %d checks, %d writes", idx.searches.Load(), idx.fetches.Load(), checks.Load(), stats.Writes())
			}
			for _, st := range stats.Statements() {
				if strings.Contains(st.SQL, "resolver_history") {
					t.Fatalf("Play ran a history statement: %s", st.SQL)
				}
			}
			release()
			if err := svc.flushBookkeeping(t.Context()); err != nil {
				t.Fatal(err)
			}
			items, _, err := svc.History(t.Context(), HistoryFilter{})
			if err != nil || len(items) != 1 || items[0].StoredCandidates != n || !items[0].SearchStored {
				t.Fatalf("stored search after release %+v %v", items, err)
			}
		})
	}
}
