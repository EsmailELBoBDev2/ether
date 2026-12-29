package mediacheck

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type mediaTest struct {
	play Play
	down bool
}

func (m *mediaTest) get(t *testing.T, handler http.HandlerFunc, want int) {
	t.Helper()
	w := httptest.NewRecorder()
	k := Keeper{Down: func() bool { return m.down }, Alone: func() bool { return true }, Now: func() time.Time { return time.Unix(1, 0) }, Window: 45 * time.Second}
	k.Serve(handler, w, httptest.NewRequest("GET", "/piece", nil), &m.play, "grant", false)
	if w.Code != want || want == 503 && w.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d, want %d", w.Code, want)
	}
}

func TestMissingSegmentBesideRead(t *testing.T) {
	m := new(mediaTest)
	piece := func(w http.ResponseWriter, r *http.Request) {
		if err := Check(r.Context(), "viewer", func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(200)
	}
	m.get(t, piece, 200)
	m.get(t, func(w http.ResponseWriter, r *http.Request) {
		m.get(t, http.NotFound, 404)
		piece(w, r)
	}, 200)
	m.down = true
	m.get(t, piece, 200)
}

func TestSurfaceFallbackReplaysBothAnswers(t *testing.T) {
	m := new(mediaTest)
	denied := errors.New("other surface")
	handler := func(w http.ResponseWriter, r *http.Request) {
		first := Check(r.Context(), "first", func(context.Context) error { return denied })
		second := Check(r.Context(), "second", func(context.Context) error { return nil })
		if first != denied || second != nil {
			t.Fatalf("answers %v, %v", first, second)
		}
		w.WriteHeader(206)
	}
	m.get(t, handler, 206)
	m.down = true
	m.get(t, handler, 206)
}

func TestFallbackDoesNotPublishIncompleteAnswers(t *testing.T) {
	m := new(mediaTest)
	handler := func(w http.ResponseWriter, r *http.Request) {
		_ = Check(r.Context(), "policy", func(context.Context) error { return sql.ErrConnDone })
		w.WriteHeader(200)
	}
	m.get(t, handler, 200)
	m.down = true
	m.get(t, handler, 503)
}

// A look at a playlist asks less than its pieces do, and must not replace their answers.
func TestAHeadLeavesTheKeptAnswers(t *testing.T) {
	var play Play
	down := false
	k := Keeper{Down: func() bool { return down }, Alone: func() bool { return true }, Now: func() time.Time { return time.Unix(1, 0) }, Window: 45 * time.Second}
	get := func(method string, questions ...string) int {
		w := httptest.NewRecorder()
		k.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, q := range questions {
				if Check(r.Context(), q, func(context.Context) error { return nil }) != nil {
					w.WriteHeader(http.StatusForbidden)
					return
				}
			}
			w.WriteHeader(http.StatusOK)
		}), w, httptest.NewRequest(method, "/piece", nil), &play, "grant", false)
		return w.Code
	}
	get("GET", "viewer", "connection")
	get("HEAD", "viewer")
	down = true
	if code := get("GET", "viewer", "connection"); code != http.StatusOK {
		t.Errorf("a piece after a HEAD got %d in the outage, want 200", code)
	}
}

// A refusal that was not kept is asked once more, one that was kept is not.
func TestOnlyANewRefusalIsAskedAgain(t *testing.T) {
	var play Play
	refused := errors.New("no")
	k := Keeper{Down: func() bool { return false }, Alone: func() bool { return false }, Now: func() time.Time { return time.Unix(1, 0) }, Window: 45 * time.Second,
		Reach: func(context.Context) error { return nil }}
	for i, want := range []int{2, 1} {
		reads := 0
		k.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := Check(r.Context(), "other surface", func(context.Context) error { reads++; return refused }); err != refused {
				t.Fatal(err)
			}
			w.WriteHeader(200)
		}), httptest.NewRecorder(), httptest.NewRequest("GET", "/piece", nil), &play, "grant", false)
		if reads != want {
			t.Fatalf("piece %d read %d times, want %d", i, reads, want)
		}
	}
}

// A database that hangs doesn't hold a piece of a play with a kept yes. The
// question goes on without it, and a no that comes late ends the kept yes.
func TestAPieceDoesNotWaitForAHangingDatabase(t *testing.T) {
	var play Play
	down := false
	k := Keeper{Down: func() bool { return down }, Alone: func() bool { return true }, Now: func() time.Time { return time.Unix(1, 0) }, Window: 45 * time.Second,
		Patience: time.Millisecond, Reach: func(context.Context) error { return nil }}
	get := func(read func(context.Context) error) int {
		w := httptest.NewRecorder()
		k.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := Check(r.Context(), "viewer", read); err != nil {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
		}), w, httptest.NewRequest("GET", "/piece", nil), &play, "grant", false)
		return w.Code
	}
	if code := get(func(context.Context) error { return nil }); code != http.StatusOK {
		t.Fatalf("the first piece got %d", code)
	}
	refused, answers := errors.New("no"), make(chan struct{})
	asked := make(chan context.Context, 1)
	hangs := func(ctx context.Context) error {
		select {
		case asked <- ctx:
		default:
		}
		select {
		case <-answers:
			return refused
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for len(asked) == 0 { // a piece may be gone before its question begins
		if code := get(hangs); code != http.StatusOK {
			t.Fatalf("a piece got %d while the database hangs", code)
		}
	}
	if ctx := <-asked; ctx.Err() != nil {
		t.Fatal("the question was given up with the piece")
	}
	close(answers)
	down = true
	for get(hangs) == http.StatusOK {
		time.Sleep(time.Millisecond)
	}
}

type fileWriter struct {
	*httptest.ResponseRecorder
	copied bool
}

func (w *fileWriter) ReadFrom(r io.Reader) (int64, error) {
	w.copied = true
	return io.Copy(w.ResponseRecorder, r)
}

func TestPieceKeepsReaderFrom(t *testing.T) {
	w := &fileWriter{ResponseRecorder: httptest.NewRecorder()}
	k := Keeper{Down: func() bool { return false }}
	k.Serve(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		_, err := io.Copy(out, io.LimitReader(strings.NewReader("file"), 4))
		if err != nil {
			t.Fatal(err)
		}
	}), w, httptest.NewRequest("GET", "/file", nil), new(Play), "grant", false)
	if !w.copied || w.Body.String() != "file" {
		t.Fatal("file did not reach ReaderFrom")
	}
}
