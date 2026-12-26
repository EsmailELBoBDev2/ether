package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func shelfRow(title string) []core.HomeRow {
	items := []core.Title{{Title: title}}
	return []core.HomeRow{{HubID: "plugin:3:added", Items: items, Hub: core.Hub{Items: items}}}
}

func TestShelfCandidatesShareOneRead(t *testing.T) {
	var c shelfCandidates
	var reads atomic.Int32
	release := make(chan struct{})
	read := func(context.Context) ([]core.HomeRow, error) {
		reads.Add(1)
		<-release
		return shelfRow("a"), nil
	}
	// A caller that leaves must not end the read the others wait for.
	gone, leave := context.WithCancel(context.Background())
	left := make(chan []core.HomeRow)
	go func() { left <- c.rows(gone, "1|3|", "s", read) }()
	for reads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	leave()
	if rows := <-left; rows != nil {
		t.Fatalf("a caller that left got %d rows", len(rows))
	}
	var wg sync.WaitGroup
	got := make([][]core.HomeRow, 9)
	for i := range got {
		wg.Go(func() { got[i] = c.rows(context.Background(), "1|3|", "s", read) })
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := reads.Load(); n != 1 {
		t.Fatalf("reads = %d, want 1", n)
	}
	for i, rows := range got {
		if len(rows) != 1 || rows[0].Items[0].Title != "a" {
			t.Fatalf("caller %d got %+v", i, rows)
		}
	}
	got[0][0].Items[0].Title = "changed"
	if got[1][0].Items[0].Title != "a" || c.rows(context.Background(), "1|3|", "s", read)[0].Items[0].Title != "a" {
		t.Fatal("one caller's change reached another")
	}
}

func TestShelfCandidatesReadAgain(t *testing.T) {
	now := time.Unix(1000, 0)
	c := shelfCandidates{now: func() time.Time { return now }}
	reads := 0
	var fail error
	read := func(context.Context) ([]core.HomeRow, error) {
		reads++
		return shelfRow("a"), fail
	}
	ask := func(key, stamp string, want int) {
		t.Helper()
		c.rows(context.Background(), key, stamp, read)
		if reads != want {
			t.Fatalf("after %q %q: reads = %d, want %d", key, stamp, reads, want)
		}
	}
	ask("1|3|", "s", 1)
	ask("1|3|", "s", 1)
	ask("2|3|", "s", 2) // another viewer
	ask("1|3|", "t", 3) // the viewer hid a title, or their rules changed
	now = now.Add(shelfCandidatesFresh)
	ask("1|3|", "t", 4)
	fail = errors.New("busy")
	ask("1|4|", "s", 5)
	ask("1|4|", "s", 6) // a failed read is not kept
}
