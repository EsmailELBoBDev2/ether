package modlog

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/events"
)

// noisy are events that fire per playback tick, per title or per search.
// They would bury the changes the log is for, so they stay out.
var noisy = []string{
	"playback.session.paused", "playback.session.resumed",
	"playback.stream.", "playback.marker.", "playback.release.outcome",
	"viewer.watch.progress", "viewer.watch.scrobbled", "viewer.watch.watched", "viewer.watch.unwatched",
	"library.title.", "library.episode.aired",
	"cache.prefetch.completed",
	"resolver.search.", "resolver.release.selected",
	"vault.record.stored",
	"provider.debrid.cached",
	"flows.bus.dropped",
}

// Noisy reports whether an event type is left out of the log.
func Noisy(eventType string) bool {
	for _, n := range noisy {
		if eventType == n || (strings.HasSuffix(n, ".") && strings.HasPrefix(eventType, n)) {
			return true
		}
	}
	return false
}

// WatchOptions configures Watch.
type WatchOptions struct {
	// LocalNode keeps only events raised on this cluster node, so a shared
	// database stores each event once. Empty keeps every event.
	LocalNode string
	// ViewerName names a viewer id for the actor column. Nil leaves ids.
	ViewerName func(context.Context, int64) string
	Logger     *slog.Logger
}

// Watch stores every event on bus that is not noisy. The returned func stops
// it.
func Watch(bus *events.Bus, registry *events.Registry, store *Store, opts WatchOptions) func() {
	if bus == nil || store == nil {
		return func() {}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	sub := bus.SubscribeFunc(ctx, events.SubscriptionOptions{Name: "modlog", Buffer: 512}, func(ctx context.Context, ev events.Envelope) {
		if opts.LocalNode != "" && ev.Node != "" && ev.Node != opts.LocalNode {
			return
		}
		entry, ok := EventEntry(ev, registry)
		if !ok {
			return
		}
		if entry.ActorID > 0 && opts.ViewerName != nil {
			if name := opts.ViewerName(ctx, entry.ActorID); name != "" {
				entry.Actor = name
			}
		}
		writeCtx, done := context.WithTimeout(ctx, 5*time.Second)
		defer done()
		if err := store.Add(writeCtx, entry); err != nil {
			logger.Warn("modlog: store event", "event", ev.Type, "err", err)
		}
	})
	return func() {
		cancel()
		sub.Unsubscribe()
		sub.Wait()
	}
}

// EventEntry turns an event into a log entry. It reports false for noisy and
// test-run events.
func EventEntry(ev events.Envelope, registry *events.Registry) (Entry, bool) {
	if ev.Type == "" || ev.Meta.DryRun || Noisy(ev.Type) {
		return Entry{}, false
	}
	var payload map[string]any
	if len(ev.Payload) > 0 {
		_ = json.Unmarshal(ev.Payload, &payload)
	}
	entry := Entry{
		At:       ev.OccurredAt,
		Action:   ev.Type,
		Label:    ev.Type,
		Category: eventCategory(ev.Type),
	}
	var schema events.EventSchema
	known := false
	if registry != nil {
		schema, known = registry.Get(ev.Type)
	}
	if known {
		if schema.Label != "" {
			entry.Label = schema.Label
		}
		if schema.Domain != "" && !events.IsPluginType(ev.Type) {
			entry.Category = schema.Domain
		}
	}
	if id := ev.Correlation.ViewerID; id > 0 {
		entry.ActorID = id
		entry.Actor = fmt.Sprintf("viewer %d", id)
	} else if pid := ev.Correlation.PluginID; pid != "" && events.IsPluginType(ev.Type) {
		entry.Actor = pid
	}
	entry.Target = eventTarget(payload, ev.Correlation)
	// Only known schemas say which fields are secret, so only their payloads
	// are kept.
	if known && payload != nil {
		if raw, err := json.Marshal(schema.Redact(payload, events.RedactOptions{})); err == nil && len(raw) <= MaxDetailsBytes {
			entry.Details = raw
		}
	}
	return entry, true
}

func eventCategory(eventType string) string {
	if events.IsPluginType(eventType) {
		return CategoryPlugin
	}
	if domain, _, ok := strings.Cut(eventType, "."); ok && domain != "" {
		return domain
	}
	return "other"
}

func eventTarget(payload map[string]any, c events.Correlation) string {
	for _, key := range []string{"title", "name", "username", "pluginName", "channelName", "library", "pluginId"} {
		if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	for _, s := range []string{c.PluginID, c.TitleID, c.ChannelID, c.LibraryID, c.SourceID} {
		if s != "" {
			return s
		}
	}
	return ""
}
