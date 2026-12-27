package plex

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Home reads its libraries side by side: every library once, each kind up to
// its own limit, and the result belongs to the library it was read for.
func TestReadHomeSectionsTogether(t *testing.T) {
	var secs []Section
	for id := 1; id <= 5; id++ {
		secs = append(secs, Section{ID: id})
	}
	for id := 6; id <= 9; id++ {
		secs = append(secs, Section{ID: id, PluginID: "p"})
	}
	var mu sync.Mutex
	var running, most [2]int
	reads := map[int]int{}
	full := make(chan struct{})
	open := false
	got := readHomeSections(secs, func(sec Section) homeSectionRead {
		kind := 0
		if isPluginKindSection(sec) {
			kind = 1
		}
		mu.Lock()
		reads[sec.ID]++
		running[kind]++
		most[kind] = max(most[kind], running[kind])
		if !open && running == [2]int{homeSectionReads, homePluginSectionReads} {
			open = true
			close(full)
		}
		mu.Unlock()
		select {
		case <-full:
		case <-time.After(5 * time.Second):
			t.Error("the libraries were not read side by side")
		}
		mu.Lock()
		running[kind]--
		mu.Unlock()
		return homeSectionRead{err: fmt.Errorf("library %d", sec.ID)}
	})
	if want := [2]int{homeSectionReads, homePluginSectionReads}; most != want {
		t.Errorf("reads at once = %v, want %v", most, want)
	}
	if len(got) != len(secs) {
		t.Fatalf("%d results, want %d", len(got), len(secs))
	}
	for _, sec := range secs {
		if reads[sec.ID] != 1 || got[sec.ID].err.Error() != fmt.Sprintf("library %d", sec.ID) {
			t.Errorf("library %d: %d reads, result %v", sec.ID, reads[sec.ID], got[sec.ID].err)
		}
	}
	if homePluginSectionReads >= pluginShelfMaxConcurrentReads {
		t.Error("one Home may take every plugin shelf read of the server")
	}
}

func TestReadHomeSectionsPassesAPanicOn(t *testing.T) {
	defer func() {
		if got := recover(); got != "broken" {
			t.Fatalf("recovered %v, want the reader's panic", got)
		}
	}()
	readHomeSections([]Section{{ID: 1}, {ID: 2}}, func(sec Section) homeSectionRead {
		if sec.ID == 2 {
			panic("broken")
		}
		return homeSectionRead{}
	})
	t.Fatal("the panic was lost")
}
