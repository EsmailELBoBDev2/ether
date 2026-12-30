package plugins

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/events"
)

func (m *Manager) emitBusEvent(eventType, pluginID string, payload any, durable bool) {
	if m == nil {
		return
	}
	bus := m.flowsEventBus()
	if bus == nil {
		return
	}
	opts := []events.EnvelopeOption{
		events.WithSource("plugins"),
		events.WithCorrelation(events.Correlation{PluginID: pluginID}),
	}
	if durable {
		opts = append(opts, events.WithDurable())
	}
	if err := bus.PublishTyped(eventType, payload, opts...); err != nil && m.log != nil {
		m.log.Debug("plugins: emit bus event", "type", eventType, "plugin", pluginID, "err", err)
	}
}

func (m *Manager) pluginDisplayName(ctx context.Context, pluginID string) string {
	if m == nil || m.store == nil {
		return pluginID
	}
	if r, err := m.store.cachedRecord(ctx, pluginID); err == nil && r.Name != "" {
		return r.Name
	}
	return pluginID
}

func (m *Manager) markDegradedSinceLocked(pluginID string, at time.Time) {
	if m.degradedSince == nil {
		m.degradedSince = map[string]time.Time{}
	}
	if _, ok := m.degradedSince[pluginID]; !ok {
		m.degradedSince[pluginID] = at
	}
}

// rateLimitGrace is how long a plugin may keep asking for rate limit waits,
// with no successful call in between, before it is announced as degraded.
const rateLimitGrace = 5 * time.Minute

// quietWaitLocked reports whether a failure is a rate limit wait too short to
// announce. Only a wait that starts from good health is quiet, and any other
// failure ends the quiet. Call it before markDegradedSinceLocked.
func (m *Manager) quietWaitLocked(pluginID string, rateLimited, wasOK bool, now time.Time) bool {
	since, degraded := m.degradedSince[pluginID]
	quiet := rateLimited && (m.quietWait[pluginID] && now.Sub(since) < rateLimitGrace || !degraded && wasOK)
	if !quiet {
		delete(m.quietWait, pluginID)
		return false
	}
	if m.quietWait == nil {
		m.quietWait = map[string]bool{}
	}
	m.quietWait[pluginID] = true
	return true
}

func (m *Manager) clearDegradedSinceLocked(pluginID string, now time.Time) int64 {
	if m.degradedSince == nil {
		return 0
	}
	since, ok := m.degradedSince[pluginID]
	delete(m.degradedSince, pluginID)
	if !ok || since.IsZero() {
		return 0
	}
	return max(now.Sub(since).Milliseconds(), int64(0))
}
