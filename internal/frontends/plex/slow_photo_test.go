package plex

import (
	"errors"
	"testing"
)

func TestCountPlacesSkipsParkedGoroutines(t *testing.T) {
	frame := "github.com/braedonsaunders/ether/internal/store.(*DB).Open(0x1)\n\t/src/a.go:1\n"
	dump := "goroutine 1 [running]:\n" + frame +
		"\ngoroutine 2 [running]:\n" + frame +
		"\ngoroutine 3 [select, 12 minutes]:\n" + frame +
		"\ngoroutine 4 [IO wait]:\nnet.(*conn).Read(0x1)\n\t/src/b.go:1\n"
	counts := map[string]int{}
	countPlaces([]byte(dump), counts)
	if len(counts) != 1 || counts["running store.(*DB).Open < store.(*DB).Open"] != 2 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestHostPressureLeavesOutMissingFiles(t *testing.T) {
	got := hostPressure(func(path string) ([]byte, error) {
		switch path {
		case "/proc/loadavg":
			return []byte("30.10 28.00 25.00 2/900 1\n"), nil
		case "/proc/pressure/io":
			return []byte("some avg10=55.00 avg60=1.00 avg300=0.00 total=9\nfull avg10=1.00\n"), nil
		}
		return nil, errors.New("missing")
	})
	if want := "load 30.10 28.00 25.00 2/900 1; io avg10=55.00 avg60=1.00 avg300=0.00 total=9"; got != want {
		t.Fatalf("got %q", got)
	}
}
