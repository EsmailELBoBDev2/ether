package app

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/modlog"
)

// modLog returns the audit log store, or nil before the database is open.
func (a *App) modLog() *modlog.Store {
	if a == nil || a.db == nil {
		return nil
	}
	a.modlogOnce.Do(func() { a.modlog = modlog.NewStore(a.db) })
	return a.modlog
}

// wireModLog stores this node's notable events in the audit log. Events relayed
// from other cluster nodes are left to the node that raised them, so each
// lands once in the shared database.
func (a *App) wireModLog() {
	store := a.modLog()
	if store == nil || a.eventBus == nil {
		return
	}
	var self string
	if a.cluster != nil {
		self = a.cluster.Self().ID
	}
	a.closers = append(a.closers, modlog.Watch(a.eventBus, a.eventRegistry, store, modlog.WatchOptions{
		LocalNode:  self,
		ViewerName: a.modlogViewerName,
		Logger:     a.log,
	}))
}

func (a *App) modlogViewerName(ctx context.Context, id int64) string {
	if a.users == nil {
		return ""
	}
	user, err := a.users.User(ctx, id)
	if err != nil || user == nil {
		return ""
	}
	if name := strings.TrimSpace(user.Title); name != "" {
		return name
	}
	return strings.TrimSpace(user.Username)
}
