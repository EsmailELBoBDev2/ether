package app

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// runLibrarySchedules watches plugin libraries that declare library.when.
// Whether one is shown is decided at read time (IsPluginLibraryActive), but
// apps cache library lists by the libraries generation, so when a schedule
// opens or closes this advances it. It runs on every node: generations are
// per process.
func (a *App) runLibrarySchedules(ctx context.Context) {
	if a.libraries == nil || a.pluginsRT == nil || a.pluginsRT.kindCatalog == nil {
		return
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	last := a.librarySchedulesState(ctx, time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if state := a.librarySchedulesState(ctx, time.Now()); state != last {
			last = state
			a.libraries.Touch()
		}
	}
}

// librarySchedulesState is a fingerprint of which scheduled plugin libraries
// are open at now; it changes exactly when one opens or closes.
func (a *App) librarySchedulesState(ctx context.Context, now time.Time) string {
	libs, err := a.libraries.List(ctx)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, lib := range libs {
		if lib.Source != core.LibraryPlugin {
			continue
		}
		when := a.pluginsRT.kindCatalog.LibrarySchedule(ctx, lib)
		if when == nil {
			continue
		}
		b.WriteString(strconv.FormatInt(int64(lib.ID), 10))
		if when.Allows(now) {
			b.WriteString("+")
		} else {
			b.WriteString("-")
		}
	}
	return b.String()
}
