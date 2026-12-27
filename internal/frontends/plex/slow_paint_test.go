package plex

import (
	"runtime"
	"strings"
	"testing"
)

func TestStackPlaceNamesTheWaitingFunction(t *testing.T) {
	ids, release := make(chan string), make(chan struct{})
	go func() {
		ids <- goroutineID()
		<-release
	}()
	id := <-ids
	defer close(release)
	buf := make([]byte, 1<<20)
	var place string
	for range 200 {
		place = stackPlace(buf[:runtime.Stack(buf, true)], id)
		if strings.HasPrefix(place, "chan receive") {
			break
		}
		runtime.Gosched()
	}
	if !strings.Contains(place, "TestStackPlaceNamesTheWaitingFunction") {
		t.Fatalf("place = %q", place)
	}
	if got := stackPlace([]byte("goroutine 1 [running]:\nmain.main()\n"), "12"); got != "" {
		t.Fatalf("another goroutine was reported: %q", got)
	}
}

func TestTopPlacesOrdersByCount(t *testing.T) {
	got := topPlaces(map[string]int{"a": 1, "b": 5, "c": 3}, 2)
	if len(got) != 2 || got[0] != "5x b" || got[1] != "3x c" {
		t.Fatalf("places = %v", got)
	}
}
