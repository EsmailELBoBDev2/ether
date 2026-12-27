package plex

import (
	"bytes"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	slowPaintAfter   = time.Second
	slowPaintEvery   = 200 * time.Millisecond
	slowPaintSamples = 60
	slowPaintFrames  = 4
	slowPaintTop     = 6
)

// watchSlowPaint samples what the calling goroutine is doing once drawing a
// page has taken longer than a second, and logs where the time went. A page
// drawn in time costs one timer.
func (s *Server) watchSlowPaint(rows, cards int) (stop func()) {
	id := goroutineID()
	started := time.Now()
	quit, ended := make(chan struct{}), make(chan struct{})
	counts := map[string]int{}
	taken := 0
	go func() {
		defer close(ended)
		wait := time.NewTimer(slowPaintAfter)
		defer wait.Stop()
		buf := make([]byte, 4<<20)
		for taken < slowPaintSamples {
			select {
			case <-quit:
				return
			case <-wait.C:
			}
			if place := stackPlace(buf[:runtime.Stack(buf, true)], id); place != "" {
				counts[place]++
				taken++
			}
			wait.Reset(slowPaintEvery)
		}
	}()
	return func() {
		close(quit)
		<-ended
		if taken == 0 {
			return
		}
		s.log.Info("slow page drawing", "took", time.Since(started).Round(time.Millisecond), "rows", rows, "cards", cards, "samples", taken, "places", strings.Join(topPlaces(counts, slowPaintTop), " || "))
	}
}

func goroutineID() string {
	var buf [64]byte
	id, _, _ := strings.Cut(strings.TrimPrefix(string(buf[:runtime.Stack(buf[:], false)]), "goroutine "), " ")
	return id
}

// stackPlace finds goroutine id in a full stack dump and names its state, the
// function it is in and Ether's nearest callers.
func stackPlace(dump []byte, id string) string {
	head := []byte("goroutine " + id + " [")
	at := 0
	if !bytes.HasPrefix(dump, head) {
		at = bytes.Index(dump, append([]byte("\n\n"), head...))
		if at < 0 {
			return ""
		}
		at += 2
	}
	block, _, _ := bytes.Cut(dump[at:], []byte("\n\n"))
	lines := strings.Split(string(block), "\n")
	state, _, _ := strings.Cut(strings.TrimPrefix(lines[0], string(head)), "]")
	state, _, _ = strings.Cut(state, ",")
	var frames []string
	leaf := ""
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "created by ") {
			continue
		}
		name := line
		if i := strings.LastIndex(name, "("); i > 0 {
			name = name[:i]
		}
		short := name[strings.LastIndex(name, "/")+1:]
		if leaf == "" {
			leaf = short
		}
		if strings.Contains(name, "braedonsaunders/ether/") && len(frames) < slowPaintFrames {
			frames = append(frames, short)
		}
	}
	return state + " " + leaf + " < " + strings.Join(frames, " < ")
}

func topPlaces(counts map[string]int, n int) []string {
	places := make([]string, 0, len(counts))
	for place := range counts {
		places = append(places, place)
	}
	slices.SortFunc(places, func(a, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})
	places = places[:min(n, len(places))]
	for i, place := range places {
		places[i] = strconv.Itoa(counts[place]) + "x " + place
	}
	return places
}
