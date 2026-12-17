package personalize

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const (
	homeImpressionWindow = 30 * time.Second
	maxHomeRowsPerWindow = 256
	maxHomeItemsPerRow   = 1000
)

type homeWindowKey struct {
	viewer, window int64
}

type homeObservation struct {
	Day                            int
	At                             int64
	App, Session, Hub, Kind, Title string
	Position                       int
	Recommendation                 bool
	Keys                           []core.RatingKey
}

type homeWindow struct {
	rows   []homeObservation
	seen   map[[sha256.Size]byte]struct{}
	sealed bool
}

func (r *recorder) recordHome(imp impression) {
	key := homeWindowKey{imp.userID, time.Now().UnixNano() / int64(homeImpressionWindow)}
	at := imp.observationTime()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	window := r.home[key]
	if window == nil {
		if len(r.home) >= cap(r.ch) {
			return
		}
		window = &homeWindow{seen: make(map[[sha256.Size]byte]struct{})}
		r.home[key] = window
	}
	if window.sealed {
		return
	}
	for _, row := range imp.rows {
		if len(window.rows) >= maxHomeRowsPerWindow {
			break
		}
		keys := row.keys[:min(len(row.keys), maxHomeItemsPerRow)]
		if len(keys) == 0 {
			continue
		}
		obs := homeObservation{
			App: imp.app, Hub: row.hubID, Kind: row.kind, Title: row.title,
			Position: row.position, Recommendation: !row.skipAnalytics && recommendationKind(row.kind), Keys: keys,
		}
		content, _ := json.Marshal(obs)
		hash := sha256.Sum256(content)
		if _, seen := window.seen[hash]; seen {
			continue
		}
		window.seen[hash] = struct{}{}
		obs.Day, obs.At, obs.Session = dayOf(at, r.store.loc), ms(at), imp.hc.SessionID
		window.rows = append(window.rows, obs)
	}
}

// flushHome seals each selected window once and writes one packed row per
// viewer and window. The same prepared payload survives a transient failure.
func (r *recorder) flushHome(ctx context.Context, viewer int64) {
	current := time.Now().UnixNano() / int64(homeImpressionWindow)
	r.mu.Lock()
	batch := map[homeWindowKey]*homeWindow{}
	for key, window := range r.home {
		if key.window >= current && viewer != -1 && key.viewer != viewer {
			continue
		}
		window.sealed = true
		if len(window.rows) != 0 {
			batch[key] = window
		} else if key.window < current {
			delete(r.home, key)
		}
	}
	r.mu.Unlock()
	for key, window := range batch {
		payload, err := json.Marshal(window.rows)
		if err == nil {
			err = store.RetryWrite(ctx, time.Second, func(attempt context.Context) error {
				_, err := store.WorkDB(attempt, r.store.db).ExecContext(attempt, `INSERT INTO personalize_home_impressions
					(user_id, window_id, observed_at, payload) VALUES (?,?,?,?)
					ON CONFLICT(user_id, window_id) DO NOTHING`, key.viewer, key.window, window.rows[0].At, string(payload))
				return err
			})
		}
		if err != nil {
			r.log.Warn("personalize: Home impressions still pending", "err", err)
			return
		}
		r.mu.Lock()
		window.rows = nil
		window.seen = nil
		if key.window < current {
			delete(r.home, key)
		}
		r.mu.Unlock()
	}
}

func init() {
	const table = `
CREATE TABLE personalize_home_impressions (
 user_id BIGINT NOT NULL,
 window_id BIGINT NOT NULL,
 observed_at BIGINT NOT NULL,
 payload TEXT NOT NULL,
 PRIMARY KEY(user_id, window_id)
);
CREATE INDEX personalize_home_impressions_retention ON personalize_home_impressions(observed_at);
`
	const views = `
CREATE VIEW personalize_home_rows AS
 SELECT h.user_id, CAST(ROW(Day) AS BIGINT) AS day, CAST(ROW(At) AS BIGINT) AS observed_at,
 ROW(App) AS app, ROW(Session) AS session_id, ROW(Hub) AS hub_id, ROW(Kind) AS kind,
 ROW(Title) AS title, CAST(ROW(Position) AS BIGINT) AS position,
 CASE WHEN ROW(Recommendation) IN ('true','1') THEN 1 ELSE 0 END AS recommendation,
 ROW(Keys) AS item_keys
 FROM personalize_home_impressions h ROWS_JOIN;
CREATE VIEW personalize_home_items AS
 SELECT r.*, CAST(ITEM_VALUE AS BIGINT) AS item_key, position * 1000 + ITEM_INDEX AS rank
 FROM personalize_home_rows r ITEMS_JOIN
 WHERE CAST(ITEM_VALUE AS BIGINT) <> 0;
CREATE VIEW personalize_home_cohorts AS
 SELECT day,user_id,hub_id,app,kind,title,position,observed_at
 FROM (
   SELECT r.*, ROW_NUMBER() OVER (
     PARTITION BY day,user_id,hub_id,app ORDER BY observed_at,position,title,kind
   ) AS first_row
   FROM personalize_home_rows r WHERE recommendation=1
 ) first_exposure WHERE first_row=1;
CREATE VIEW personalize_report_cohorts AS
 SELECT day,user_id,hub_id,app,kind,title,position,play_id,completed,watched_ms
 FROM personalize_recommendation_days
 UNION ALL
 SELECT h.day,h.user_id,h.hub_id,h.app,h.kind,h.title,h.position+1,0,0,0
 FROM personalize_home_cohorts h
 WHERE NOT EXISTS (SELECT 1 FROM personalize_recommendation_days d
   WHERE d.day=h.day AND d.user_id=h.user_id AND d.hub_id=h.hub_id AND d.app=h.app);
CREATE VIEW personalize_report_titles AS
 SELECT kind,day,user_id,item_key,impressions,plays FROM personalize_recommendation_titles
 UNION ALL
 SELECT c.kind,i.day,i.user_id,i.item_key,1,0
 FROM (SELECT DISTINCT day,user_id,hub_id,app,item_key FROM personalize_home_items) i
 JOIN personalize_report_cohorts c USING(day,user_id,hub_id,app)
 WHERE NOT EXISTS (SELECT 1 FROM personalize_recommendation_entries e
   WHERE e.day=i.day AND e.user_id=i.user_id AND e.hub_id=i.hub_id AND e.app=i.app AND e.item_key=i.item_key);

`
	sqlite := strings.NewReplacer(
		"ROWS_JOIN", "CROSS JOIN json_each(h.payload) j",
		"ITEMS_JOIN", "CROSS JOIN json_each(r.item_keys) k",
		"ITEM_VALUE", "k.value", "ITEM_INDEX", "k.key",
	)
	// Generate the JSON field expressions independently of SQL parentheses.
	expand := func(dialect store.Dialect) string {
		query := views
		for _, field := range []string{"Day", "At", "App", "Session", "Hub", "Kind", "Title", "Position", "Recommendation", "Keys"} {
			expr := "CAST(json_extract(j.value, '$." + field + "') AS TEXT)"
			if dialect == store.Postgres {
				expr = "(j.value ->> '" + field + "')"
			}
			query = strings.ReplaceAll(query, "ROW("+field+")", expr)
		}
		if dialect == store.Postgres {
			return strings.NewReplacer(
				"ROWS_JOIN", "CROSS JOIN LATERAL json_array_elements(CAST(h.payload AS JSON)) j(value)",
				"ITEMS_JOIN", "CROSS JOIN LATERAL json_array_elements_text(CAST(r.item_keys AS JSON)) WITH ORDINALITY k(value, ordinal)",
				"ITEM_VALUE", "k.value", "ITEM_INDEX", "(k.ordinal - 1)",
			).Replace(query)
		}
		return sqlite.Replace(query)
	}
	store.Register("personalize", 18, table+expand(store.SQLite))
	store.RegisterDialect("personalize", 18, store.Postgres, table+expand(store.Postgres))
}
