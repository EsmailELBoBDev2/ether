package mediabrowser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
)

func TestBrowseResponseExpiresAtScopedRelease(t *testing.T) {
	now := time.Unix(100, 0)
	boundary := now.Add(time.Minute)
	builds := 0
	host := frontend.Host{
		Now:           func() time.Time { return now },
		PageFreshness: func() frontend.PageFreshness { return frontend.PageFreshness{} },
		BrowseBoundary: func(context.Context, time.Time) (time.Time, error) {
			t.Fatal("scoped release should not call the catalogue fallback")
			return time.Time{}, nil
		},
	}
	handler := newBrowseCache().wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		builds++
		responseexpiry.ReportScope(r.Context())
		if now.Before(boundary) {
			responseexpiry.Note(r.Context(), boundary)
			_, _ = w.Write([]byte(`{"TotalRecordCount":3048}`))
			return
		}
		_, _ = w.Write([]byte(`{"TotalRecordCount":3051}`))
	}), host, nil)
	get := func(want string, wantBuilds int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/Items?ParentId=clips&Limit=0", nil))
		if !strings.Contains(w.Body.String(), want) || builds != wantBuilds {
			t.Fatalf("body=%s builds=%d, want %s and %d builds", w.Body, builds, want, wantBuilds)
		}
	}
	get("3048", 1)
	now = boundary.Add(-time.Nanosecond)
	get("3048", 1)
	now = boundary
	get("3051", 2)
	get("3051", 2)
}
