package catalog

import (
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// Every viewer and every change of a viewer's rules has lists of its own. The
// titles they hold together stay bounded, the lists used last stay, and one
// that nothing asked for in a day goes.
func TestKeptListsStayBounded(t *testing.T) {
	c := newChunkTestCatalog(t)
	now := c.now()
	c.SetNow(func() time.Time { return now })
	keep := func(key string, titles int) {
		c.listMu.Lock()
		defer c.listMu.Unlock()
		c.keepListLocked(key, listEntry{items: make([]core.Title, titles), expires: now.Add(c.listTTL)})
	}
	held := func() (titles int) {
		for _, e := range c.listCache {
			titles += len(e.items)
		}
		return titles
	}
	for viewer := range 5000 {
		now = now.Add(time.Second)
		keep(fmt.Sprint("viewer ", viewer), 20)
	}
	if n := held(); n > maxListTitles || n < maxListTitles/2 {
		t.Fatalf("5,000 viewers' lists hold %d titles, want at most %d and not an empty cache", n, maxListTitles)
	}
	if _, ok := c.listCache["viewer 4999"]; !ok {
		t.Fatal("the newest list is gone")
	}
	if _, ok := c.listCache["viewer 0"]; ok {
		t.Fatal("the oldest list is still there")
	}
	// Expired lists are shown while fresh ones load.
	now = now.Add(c.listTTL + listStale - time.Minute)
	keep("fresh", 20)
	c.DropStaleLists()
	if _, ok := c.listCache["viewer 4999"]; !ok {
		t.Fatal("an expired list went before its day was over")
	}
	now = now.Add(2 * time.Minute)
	c.DropStaleLists()
	if _, ok := c.listCache["fresh"]; !ok || len(c.listCache) != 1 {
		t.Fatalf("%d lists are left, want only the fresh one", len(c.listCache))
	}
}
