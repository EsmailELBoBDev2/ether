package app

import (
	"cmp"
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/notify"
	"github.com/braedonsaunders/ether/internal/playback"
	"github.com/braedonsaunders/ether/internal/problems"
)

type problemsRuntime struct {
	once    sync.Once
	svc     *problems.Service
	pending atomic.Bool
	// heartbeatFailing avoids touching the database every minute while
	// the uptime heartbeat is healthy.
	heartbeatFailing atomic.Bool
}

// problemsService returns the Problems service, built on first use. The
// console, the detector and the weekly report share it.
func (a *App) problemsService() *problems.Service {
	if a == nil || a.db == nil {
		return nil
	}
	a.problemsRT.once.Do(func() {
		var self string
		if a.cluster != nil {
			self = a.cluster.Self().ID
		}
		a.problemsRT.svc = problems.New(problems.Options{
			DB:        a.db,
			Bus:       a.eventBus,
			LocalNode: self,
			Logs:      a.problemLogs,
			LLM: func() problems.LLM {
				if a.llm == nil {
					return nil
				}
				if c := a.llm.Client(); c != nil {
					return c
				}
				return nil
			},
			Notify:    a.notifyProblem,
			Changed:   a.problemsChanged,
			Actions:   a.problemActions(),
			RunMarker: filepath.Join(a.opts.DataDir, "problems.running"),
			Logger:    a.log.With("component", "problems"),
		})
	})
	return a.problemsRT.svc
}

// problemsHandler serves the console's Problems routes.
func (a *App) problemsHandler() http.Handler {
	if svc := a.problemsService(); svc != nil {
		return svc
	}
	return nil
}

// wireProblems starts detection off the event bus.
func (a *App) wireProblems() {
	svc := a.problemsService()
	if svc == nil {
		return
	}
	// A heartbeat problem left open by the last run clears on the first
	// ping that gets through.
	a.problemsRT.heartbeatFailing.Store(true)
	svc.Start()
	a.closers = append(a.closers, svc.Close)
	if a.playback != nil {
		a.closers = append(a.closers, a.playback.Subscribe(a.observeProblemStart))
	}
}

// observeProblemStart reports how long a finished Play took to start.
func (a *App) observeProblemStart(ev playback.Event) {
	p := ev.Session
	if ev.Kind != "stop" || p == nil || p.Experience == nil || !p.Experience.Pictured || p.Experience.StartTime < problems.SlowStart {
		return
	}
	device := problems.Ref{ID: cmp.Or(p.Client.ClientID, p.ClientID), Name: cmp.Or(p.Client.Device, p.Client.Product, p.Client.Platform)}
	var viewer *problems.Ref
	if p.UserID != 0 {
		viewer = &problems.Ref{ID: strconv.FormatInt(p.UserID, 10), Name: cmp.Or(p.Username, "Viewer")}
	}
	var title *problems.TitleRef
	if p.Key != 0 {
		title = &problems.TitleRef{Key: p.Key.String(), Title: p.TitleName}
	}
	took, at := p.Experience.StartTime, ev.At
	if at.IsZero() {
		at = time.Now()
	}
	// The detector writes to the database; keep that off the playback path.
	a.background.start(func(ctx context.Context) {
		a.problemsService().ObserveStart(ctx, device, viewer, title, took, at)
	})
}

func (a *App) problemLogs(from, to time.Time, limit int, keep func(problems.LogLine) bool) []problems.LogLine {
	if a.logs == nil {
		return nil
	}
	conv := func(e admin.LogEntry) problems.LogLine {
		return problems.LogLine{At: e.Time, Level: e.Level, Msg: e.Message, Attrs: e.Attrs}
	}
	entries := a.logs.Window(from, to, limit, func(e admin.LogEntry) bool { return keep == nil || keep(conv(e)) })
	out := make([]problems.LogLine, 0, len(entries))
	for _, e := range entries {
		attrs := make(map[string]string, len(e.Attrs))
		for k, v := range e.Attrs {
			attrs[k] = v
		}
		line := conv(e)
		line.Attrs = attrs
		out = append(out, line)
	}
	return out
}

func (a *App) notifyProblem(ctx context.Context, kind, title, message, _ string) {
	if a.notifications == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := a.notifications.Emit(ctx, notify.Event{Kind: kind, Title: title, Message: message}); err != nil {
		a.log.Debug("problems: notification not queued", "kind", kind, "err", err)
	}
}

// problemsChanged tells open consoles to refetch, at most once a second.
func (a *App) problemsChanged() {
	if a.streamRT == nil || !a.problemsRT.pending.CompareAndSwap(false, true) {
		return
	}
	time.AfterFunc(time.Second, func() {
		a.problemsRT.pending.Store(false)
		if a.streamRT != nil {
			_ = a.streamRT.Publish(context.Background(), admin.StreamProblemsChanged, nil)
		}
	})
}

// problemActions are the fixes Ether can start itself. Each starts the
// work in the background; the recovery event resolves the problem.
func (a *App) problemActions() map[string]problems.Action {
	out := map[string]problems.Action{}
	out[problems.ActionBackupNow] = problems.Action{Label: "Back up now", Run: func(context.Context, string) error {
		if a.backups == nil {
			return nil
		}
		a.background.start(func(ctx context.Context) {
			if _, err := a.backups.Create(ctx); err != nil {
				a.log.Warn("problems: backup from Problems failed", "err", err)
			}
		})
		return nil
	}}
	out[problems.ActionRefreshGuide] = problems.Action{Label: "Update the guide now", Run: func(_ context.Context, sourceID string) error {
		if a.livetv == nil {
			return nil
		}
		a.background.start(func(ctx context.Context) {
			if _, err := a.livetv.RefreshSource(ctx, sourceID); err != nil {
				a.log.Warn("problems: guide refresh from Problems failed", "err", err)
			}
		})
		return nil
	}}
	return out
}

// observeHeartbeat turns uptime heartbeat failures into a problem and
// resolves it when a ping gets through again.
func (a *App) observeHeartbeat(ctx context.Context, err error) {
	svc := a.problemsService()
	if svc == nil {
		return
	}
	if err != nil {
		a.problemsRT.heartbeatFailing.Store(true)
		svc.Report(ctx, problems.Occurrence{Type: problems.TypeHeartbeat, Subject: problems.Subject{Kind: "server", ID: "heartbeat", Name: "Uptime heartbeat"},
			Text: "A heartbeat ping didn't get through", Detail: map[string]string{"error": err.Error()}})
		return
	}
	if a.problemsRT.heartbeatFailing.CompareAndSwap(true, false) {
		svc.Recover(ctx, problems.TypeHeartbeat, "heartbeat", "A heartbeat ping got through again")
	}
}
