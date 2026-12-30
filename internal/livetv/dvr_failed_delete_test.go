package livetv

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func TestDeleteFailedRecording(t *testing.T) {
	s := testDVRViewerService(t, Options{})
	d := s.recorder
	rec := dvr.Recording{UserID: 1, Status: dvr.JobFailed, Path: filepath.Join(d.settings().Dir, "failed.ts"), SizeBytes: 4}
	path := rec.Path + dvrPartialSuffix
	if err := os.WriteFile(path, []byte("part"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SaveRecording(t.Context(), &rec); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/dvr/recordings/"+rec.ID, nil))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed partial remained", err)
	}
}

// A queued unlink from an older server must stay pending on an empty disk.
func TestPeerDeferredUnlink(t *testing.T) {
	ctx := t.Context()
	dir, elsewhere := t.TempDir(), t.TempDir()
	s := testService(t, Options{DVR: func() DVRSettings { return DVRSettings{Dir: dir, PeerFiles: true} }})
	other := testService(t, Options{DB: s.o.DB, DVR: func() DVRSettings { return DVRSettings{Dir: elsewhere, PeerFiles: true} }})
	path := filepath.Join(dir, "episode.ts")
	if err := os.WriteFile(path, []byte("part"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.o.DB.ExecContext(ctx, "INSERT INTO livetv_dvr_removals(id,path,size_bytes,retry_ms) VALUES('old',?,4,0)", path); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []*Service{other, s} {
		if err := peer.recorder.retryRecordingRemovals(ctx, nil); err != nil {
			t.Fatal(err)
		}
		pending, err := s.recorder.store.PendingRecordingRemovals(ctx)
		if err != nil || (len(pending) == 1) != (peer == other) {
			t.Fatal("pending", pending, err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
