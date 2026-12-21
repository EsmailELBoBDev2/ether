package transcode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A replaced encoder's media keeps its own init section, stays unlisted until
// that init arrives, and outlives the encoder only while someone retains it.
func TestContinuousGenerationsKeepTheirInitAndOutliveTheEncoder(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	dir := filepath.Join(t.TempDir(), "output")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	e := &continuousEncoder{continuousProcess: &continuousProcess{ctx: ctx}, dir: dir, req: EncoderRequest{Source: RawFormat{Width: 1920, Height: 1080, FPSNum: 30, FPSDen: 1}, SegmentDuration: 2 * time.Second}}
	index := newContinuousSegmentIndex(e)
	e.index = index
	cache := NewLiveDVRCache(t.TempDir(), func() int64 { return 1 << 20 })
	store, err := newBudgetedContinuousStore(dir, 30, index.kick, cache, false)
	if err != nil {
		t.Fatal(err)
	}
	e.store = store
	removed := make(chan struct{})
	store.onDestroy = func() { _ = os.RemoveAll(dir); close(removed) }
	index.setStart(time.Unix(1000, 0))
	publish := func(seqs ...int64) {
		for _, seq := range seqs {
			store.put(index.ts(seq), []byte("ts"))
			store.put(index.mp4(seq), []byte("m4s"))
		}
		index.refresh()
	}
	initOf := func(id uint64) string {
		w := httptest.NewRecorder()
		index.ServeGenerationInit(w, httptest.NewRequest(http.MethodGet, "/", nil), id)
		if w.Code != http.StatusOK {
			return ""
		}
		return w.Body.String()
	}
	large := testInit("vide", 90000, 0, avc1Entry(1920, 1080, 0x64, 0, 0x28))
	small := testInit("vide", 90000, 0, avc1Entry(1280, 720, 0x64, 0, 0x28))

	index.beginGeneration(0)
	store.put(InitSegmentName, large)
	publish(0, 1)
	first := index.Since(-1, 9)
	if len(first) != 2 || first[0].Generation == 0 || first[0].Generation != first[1].Generation {
		t.Fatalf("opening run: %+v", first)
	}
	// A run that dies before publishing leaves no trace.
	index.beginGeneration(2)
	index.beginGeneration(2)
	publish(2)
	if len(index.Since(-1, 9)) != 2 {
		t.Fatal("a replacement run was listed before its init section")
	}
	store.put(InitSegmentName, small)
	index.refresh()
	all := index.Since(-1, 9)
	if len(all) != 3 || all[2].Generation == first[0].Generation || len(index.generations) != 2 {
		t.Fatalf("replacement run: %+v", all)
	}
	if !all[2].Start.Equal(all[1].Start.Add(all[1].Duration)) {
		t.Fatal("a new run broke the output clock")
	}
	if initOf(all[0].Generation) != string(large) || initOf(all[2].Generation) != string(small) {
		t.Fatal("a run was served another run's init section")
	}
	if f, ok := index.Generation(all[2].Generation); !ok || f.Height != 720 || !f.Start.Equal(all[2].Start) {
		t.Fatalf("replacement format: %+v", f)
	}
	if f, _ := index.Generation(all[0].Generation); f.Height != 1080 {
		t.Fatalf("the finished run's format changed: %+v", f)
	}

	release, ok := index.Retain()
	if !ok {
		t.Fatal("live media could not be retained")
	}
	cancel()
	store.close()
	w := httptest.NewRecorder()
	index.ServeFMP4(w, httptest.NewRequest(http.MethodGet, "/", nil), 0)
	if w.Code != http.StatusOK || w.Body.String() != "m4s" || initOf(all[0].Generation) == "" {
		t.Fatal("retained media ended with its encoder")
	}
	release()
	release()
	<-removed
	w = httptest.NewRecorder()
	index.ServeFMP4(w, httptest.NewRequest(http.MethodGet, "/", nil), 0)
	if w.Code != http.StatusNotFound {
		t.Fatal("released media is still served")
	}
	if _, ok := index.Retain(); ok {
		t.Fatal("removed media was retained again")
	}
}
