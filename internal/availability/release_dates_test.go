package availability

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releasepolicy"
	"github.com/braedonsaunders/ether/internal/store"
)

// datedCatalog answers for a film's release dates when it is asked.
type datedCatalog struct {
	*fakeCatalog
	theatrical bool
	asked      int
}

func (c *datedCatalog) ReadReleaseDates(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	c.asked++
	title := c.titles[key]
	title.HomeReleaseChecked, title.TheatricalReleaseKnown = true, c.theatrical
	c.titles[key] = title
	return &title, nil
}

type publicationValidator struct{ fakeValidator }

func (v *publicationValidator) FeedCandidate(_ context.Context, t *core.Title, r core.Release) (core.Release, string, error) {
	r.Info.Source = core.SourceWEBDL // the stored copy does not keep it
	return r, releasepolicy.MoviePublicationFor(t, time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)).Reject(r), nil
}

// A copy of a recent film is judged with the film's dates, which are read
// first when nobody has yet.
func TestFoundCopiesReadTheFilmsDatesFirst(t *testing.T) {
	for _, theatrical := range []bool{true, false} {
		x := setup(t)
		cat := &datedCatalog{fakeCatalog: x.cat, theatrical: theatrical}
		x.s.d.Catalog, x.s.d.Validator = cat, &publicationValidator{}
		x.f.pages = [][]core.Release{{x.release("web")}}
		if err := x.s.Cycle(t.Context()); err != nil {
			t.Fatal(err)
		}
		status, err := x.s.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		want := "verified"
		if theatrical {
			want = "policy"
		}
		if cat.asked != 1 || status.Counts[want] != 1 {
			t.Fatalf("in cinemas=%v: asked %d times, %v, want one %s", theatrical, cat.asked, status.Counts, want)
		}
	}
}

// Updating from v0.4.1 closes only films known to run in cinemas. A film whose
// dates were never read plays as before and keeps an earlier mark that it is out
// at home, but gets no new one.
func TestUpgradeKeepsFilmsWithUnreadDates(t *testing.T) {
	ctx, db := t.Context(), store.OpenTest(t)
	now := time.Now().Unix()
	const day = 86400
	for _, film := range []struct {
		key, home, cinema           int64
		checked, theatrical, stored int
	}{
		{key: 1, stored: 0},                                                                         // never read
		{key: 2, stored: 1, checked: 1, theatrical: 1},                                              // in cinemas
		{key: 3, stored: 1, checked: 1, theatrical: 0},                                              // only on TV
		{key: 4, stored: 1, checked: 1, theatrical: 1, home: now + 2*day},                           // out in two days
		{key: 5, stored: 1, checked: 1, theatrical: 1, home: now + 9*day},                           // out later
		{key: 6, stored: 1, checked: 1, theatrical: 1, home: now + 90*day, cinema: now - 15000*day}, // a new edition of an old film
		{key: 7, stored: 1, checked: 1, theatrical: 1, home: now + 9*day, cinema: now - 200*day},    // out later, no new edition
	} {
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		key := int64(core.MovieKey(film.key))
		if film.cinema == 0 {
			film.cinema = now - 7*day
		}
		exec(`INSERT INTO catalog_titles(key,type,title,released_ts) VALUES(?,'movie','Film',?)`, key, film.cinema)
		if film.stored == 1 {
			exec(`INSERT INTO catalog_home_release(key,checked,theatrical) VALUES(?,?,?)`, key, film.checked, film.theatrical)
		}
		if film.home != 0 {
			exec(`INSERT INTO catalog_home_release_dates(key,country,kind,released_ts) VALUES(?,'US',4,?)`, key, film.home)
		}
		exec(`INSERT INTO catalog_home_release_sources(key) VALUES(?)`, key)
		exec(`INSERT INTO availability_gate(policy,rating_key,first_playable_at,updated_at,closed) VALUES('p',?,?,?,0)`, key, now, now)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	d := store.DialectOf(db)
	if _, _, err := moviePublicationChunk(d)(ctx, tx, ""); err != nil {
		t.Fatal(err)
	}
	for film, open := range map[int64]bool{1: true, 2: false, 3: true, 4: true, 5: false, 6: true, 7: false} {
		key := int64(core.MovieKey(film))
		var gates, marks int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM availability_gate WHERE rating_key=?),(SELECT COUNT(*) FROM catalog_home_release_sources WHERE key=?)`, key, key).Scan(&gates, &marks); err != nil {
			t.Fatal(err)
		}
		kept, err := withoutPendingMovies(ctx, tx, d, []int64{key})
		if err != nil {
			t.Fatal(err)
		}
		if (marks == 1) != open {
			t.Errorf("film %d: earlier home copy mark kept=%v, want %v", film, marks == 1, open)
		}
		if marked := open && film != 1; (gates == 1) != open || (len(kept) == 1) != marked {
			t.Errorf("film %d: open=%v marked=%v, want %v and %v", film, gates == 1, len(kept) == 1, open, marked)
		}
	}
}
