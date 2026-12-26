package personalize

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// Home reads the plugin libraries its rows need side by side, a few at a
// time and each once, and shows the same rows as reading them in turn.
func TestHomeReadsPluginLibrariesTogether(t *testing.T) {
	var mu sync.Mutex
	reads := map[core.LibraryID]int{}
	running, most := 0, 0
	full := make(chan struct{})
	e := &Engine{log: quietLogger(), opts: Options{
		PageCandidates: func(_ context.Context, _ *core.User, id core.LibraryID, _ string) []core.HomeRow {
			mu.Lock()
			reads[id]++
			running++
			if most = max(most, running); running == pluginReadsAtOnce && len(reads) == pluginReadsAtOnce {
				close(full)
			}
			mu.Unlock()
			select {
			case <-full:
			case <-time.After(5 * time.Second):
				t.Error("the libraries were not read side by side")
			}
			mu.Lock()
			running--
			mu.Unlock()
			return []core.HomeRow{{
				HubID: "plugin:" + strconv.Itoa(int(id)) + ":shelf:new", Kind: SourceShelf, Title: "New",
				Items: []core.Title{{Key: core.PluginKey(int64(id))}},
			}}
		},
	}}
	shelf := func(id string, status string, libs ...core.LibraryID) *rule {
		return &rule{RowID: id, Status: status, row: &core.Row{
			ID: id, Source: core.RowSource{Kind: SourceShelf, Params: map[string]string{"shelf": "new"}},
			Scope: core.RowScope{Libraries: libs},
		}}
	}
	libraries := map[core.LibraryID]core.PageLibrary{}
	for id := core.LibraryID(1); id <= 7; id++ {
		libraries[id] = core.PageLibrary{ID: id, Plugin: "p", Caps: []string{core.CapShelves}}
	}
	pl := &pagePlan{key: core.PageHome, libraries: libraries, derived: []*rule{
		shelf("a", "eligible", 1, 2), shelf("b", "eligible", 3), shelf("c", "eligible", 4, 1), shelf("d", "eligible", 5),
		shelf("hidden", "off", 6),
	}}
	user := &core.User{ID: 1}

	rows := e.pageRows(t.Context(), pl, nil, nil, user, "")

	var got [][]core.RatingKey
	for _, r := range rows {
		var keys []core.RatingKey
		for _, it := range r.items {
			keys = append(keys, it.t.Key)
		}
		got = append(got, keys)
	}
	want := [][]core.RatingKey{
		{core.PluginKey(1), core.PluginKey(2)}, {core.PluginKey(3)}, {core.PluginKey(4), core.PluginKey(1)}, {core.PluginKey(5)},
	}
	if !slices.EqualFunc(got, want, slices.Equal[[]core.RatingKey]) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	if most != pluginReadsAtOnce {
		t.Errorf("%d reads at once, want %d", most, pluginReadsAtOnce)
	}
	for id, n := range reads {
		if n != 1 || id > 5 {
			t.Errorf("library %d was read %d times", id, n)
		}
	}
	if len(reads) != 5 {
		t.Errorf("%d libraries read, want 5", len(reads))
	}
}
