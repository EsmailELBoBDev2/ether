package stats

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestHistorySearchBeforeLimit(t *testing.T) {
	db := store.OpenTest(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	started := now.AddDate(0, 0, -8).Unix()
	svc := New(db, Options{Now: func() time.Time { return now }})
	if _, err := db.Exec(`INSERT INTO stats_plays
		(id,user_id,rating_key,username,title,platform,device,decision,started,updated,watched_ms)
		VALUES ('older',7,1,'Sam Rivera','Éclair at 100%','iOS','Kitchen iPad','directplay',?,?,1000)`, started, started); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`WITH RECURSIVE recent(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM recent WHERE n<500)
		INSERT INTO stats_plays (id,user_id,rating_key,username,title,platform,device,decision,started,updated,watched_ms)
		SELECT 'recent-' || CAST(n AS TEXT),8,2,'Taylor','Another title','web','Browser','directplay',
			CAST(? AS BIGINT)+n,CAST(? AS BIGINT)+n,1000 FROM recent`, started, started); err != nil {
		t.Fatal(err)
	}
	handler := svc.Handler()
	for _, tc := range []struct {
		path string
		rows int
	}{
		{"/history", 500},
		{"/history?q=%20%C3%89CLAIR%20", 1},
		{"/history?q=RIVERA&user=7", 1},
		{"/history?q=Kitchen+iPad", 1},
		{"/history?q=%25", 1},
		{"/history?q=rivera&user=8", 0},
		{"/history?q=rivera&days=7", 0},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			var rows []Play
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body)
			}
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != tc.rows {
				t.Fatalf("got %d plays, want %d", len(rows), tc.rows)
			}
			if tc.rows == 1 && rows[0].ID != "older" {
				t.Fatalf("play = %q, want older", rows[0].ID)
			}
		})
	}
}
