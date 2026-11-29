package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("plugins_proposals", 1, `CREATE TABLE plugins_proposals(id TEXT PRIMARY KEY, plugin TEXT NOT NULL, plugin_id TEXT NOT NULL, status TEXT NOT NULL, created INTEGER NOT NULL);`)
	store.Register("plugins_proposals", 2, `
ALTER TABLE plugins_proposals ADD COLUMN decision_note TEXT NOT NULL DEFAULT '';
ALTER TABLE plugins_proposals ADD COLUMN delivered INTEGER NOT NULL DEFAULT 1;
UPDATE plugins_proposals SET delivered=0 WHERE status='pending';
`)
	store.Register("plugins_proposals", 3, `
ALTER TABLE plugins_proposals ADD COLUMN delivery_active INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugins_proposals ADD COLUMN delivery_attempts INTEGER NOT NULL DEFAULT 0;
`)
}

// saveActionProposal replaces the plugin's opaque proposal ID with a host ID.
func (m *Manager) saveActionProposal(ctx context.Context, plugin string, body []byte) ([]byte, error) {
	if len(body) > 1<<20 {
		return nil, errors.New("plugin action result too large")
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(body, &result); err != nil || result == nil {
		return nil, errors.New("invalid plugin action result")
	}
	if raw, ok := result["proposal"]; ok && string(raw) != "null" {
		var p map[string]json.RawMessage
		if json.Unmarshal(raw, &p) != nil {
			return nil, errors.New("invalid plugin proposal")
		}
		var pluginID, title string
		_ = json.Unmarshal(p["id"], &pluginID)
		_ = json.Unmarshal(p["title"], &title)
		if pluginID == "" || len(pluginID) > 256 || title == "" {
			return nil, errors.New("plugin proposal requires an id and title")
		}
		id := newEventID() + newEventID()
		if _, err := m.store.db.ExecContext(ctx, `INSERT INTO plugins_proposals(id,plugin,plugin_id,status,created,delivered) VALUES(?,?,?,'pending',?,0)`, id, plugin, pluginID, m.now().Unix()); err != nil {
			return nil, err
		}
		p["id"], _ = json.Marshal(id)
		result["proposal"], _ = json.Marshal(p)
	}
	return json.Marshal(result)
}

func (m *Manager) handleProposalDecision(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&in); err != nil || (in.Decision != "approved" && in.Decision != "rejected") || len(in.Note) > 4096 {
		writeErr(w, 400, "invalid_decision", "Invalid proposal decision.", nil)
		return
	}
	plugin, id := r.PathValue("id"), r.PathValue("pid")
	var pluginID string
	// Claim before invoking the plugin. An interrupted delivery stays claimed:
	// its outcome is unknown, including after a host restart.
	err := m.store.db.QueryRowContext(r.Context(), `
UPDATE plugins_proposals
SET decision_note=CASE WHEN status='pending' THEN ? ELSE decision_note END, status=?,
    delivery_active=1, delivery_attempts=delivery_attempts+1
WHERE id=? AND plugin=? AND delivered=0 AND delivery_active=0 AND delivery_attempts<2
  AND status IN ('pending', ?)
RETURNING plugin_id, decision_note`, in.Note, in.Decision, id, plugin, in.Decision).Scan(&pluginID, &in.Note)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "not_found", "Proposal not found or already decided.", nil)
		return
	}
	if err != nil {
		m.fail(w, err)
		return
	}
	body, _ := json.Marshal(in)
	resp, err := m.Call(r.Context(), plugin, Request{Method: "POST", Path: "/ether/proposal/" + url.PathEscape(pluginID), Body: body, Headers: map[string]string{HeaderIdempotencyKey: id}})
	if err != nil {
		m.fail(w, err)
		return
	}
	// A response ends the attempt. A transport error leaves the claim in place
	// since the callback may still be running remotely.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	delivered := 1
	if resp.Status < 200 || resp.Status >= 300 {
		delivered = 0
	}
	if _, err := m.store.db.ExecContext(finishCtx, `UPDATE plugins_proposals SET delivered=?, delivery_active=0 WHERE id=? AND plugin=?`, delivered, id, plugin); err != nil {
		m.fail(w, err)
		return
	}
	if delivered == 0 {
		writeErr(w, 502, "plugin_error", fmt.Sprintf("Plugin proposal decision failed (%d).", resp.Status), nil)
		return
	}
	clean := "{}"
	if len(resp.Body) > 0 {
		clean = m.store.redactKnown(r.Context(), plugin, string(resp.Body))
	}
	if !json.Valid([]byte(clean)) {
		writeErr(w, http.StatusBadGateway, "plugin_error", "Plugin returned an invalid result.", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(clean))
}
