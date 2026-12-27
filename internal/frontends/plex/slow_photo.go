package plex

import (
	"bytes"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

const (
	slowPhotoAfter = 3 * time.Second
	slowPhotoEvery = 300 * time.Millisecond
	slowPhotoDumps = 5
	slowPhotoTop   = 16
	slowPhotoQuiet = 10 * time.Second
)

// slowPhotoLast is when the last report started, so a page of late images
// makes one report rather than one per image.
var slowPhotoLast atomic.Int64

// watchSlowPhoto reports what the whole server is doing when an image takes
// more than three seconds. An image served in time costs one timer.
func (s *Server) watchSlowPhoto() (stop func()) {
	timer := time.AfterFunc(slowPhotoAfter, func() {
		now, last := time.Now().UnixNano(), slowPhotoLast.Load()
		if now-last < int64(slowPhotoQuiet) || !slowPhotoLast.CompareAndSwap(last, now) {
			return
		}
		counts := map[string]int{}
		buf := make([]byte, 8<<20)
		for n := range slowPhotoDumps {
			if n > 0 {
				time.Sleep(slowPhotoEvery)
			}
			countPlaces(buf[:runtime.Stack(buf, true)], counts)
		}
		s.log.Info("slow image", "dumps", slowPhotoDumps, "host", hostPressure(os.ReadFile), "places", strings.Join(topPlaces(counts, slowPhotoTop), " || "))
	})
	return func() { timer.Stop() }
}

// countPlaces adds up where each of Ether's goroutines is, leaving out the
// ones parked for a minute or more.
func countPlaces(dump []byte, counts map[string]int) {
	for block := range bytes.SplitSeq(dump, []byte("\n\n")) {
		head, _, _ := bytes.Cut(block, []byte("\n"))
		if bytes.Contains(head, []byte(" minutes")) || !bytes.HasPrefix(head, []byte("goroutine ")) {
			continue
		}
		id, _, _ := strings.Cut(strings.TrimPrefix(string(head), "goroutine "), " ")
		place := stackPlace(block, id)
		if place != "" && !strings.HasSuffix(place, " < ") && !strings.Contains(place, "watchSlowPhoto") {
			counts[place]++
		}
	}
}

// hostPressure is the load and how long work stalled on CPU, disk and memory
// in the last ten seconds, as Linux reports it. Missing files are left out.
func hostPressure(read func(string) ([]byte, error)) string {
	var out []string
	if raw, err := read("/proc/loadavg"); err == nil {
		out = append(out, "load "+strings.TrimSpace(string(raw)))
	}
	for _, kind := range []string{"cpu", "io", "memory"} {
		if raw, err := read("/proc/pressure/" + kind); err == nil {
			line, _, _ := strings.Cut(string(raw), "\n")
			out = append(out, kind+" "+strings.TrimPrefix(line, "some "))
		}
	}
	if raw, err := read("/sys/fs/cgroup/cpu.stat"); err == nil {
		for line := range strings.SplitSeq(string(raw), "\n") {
			if strings.HasPrefix(line, "nr_throttled ") || strings.HasPrefix(line, "throttled_usec ") {
				out = append(out, line)
			}
		}
	}
	return strings.Join(out, "; ")
}
