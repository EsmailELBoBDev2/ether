package livetv

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func TestRecordingMaintenanceSkipsUnrelatedFile(t *testing.T) {
	for _, mode := range []string{"deferred", "timed", "quota"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			s := testService(t, Options{Node: "entry", WorkAllowed: func() bool { return false }, DVR: func() DVRSettings { return DVRSettings{Dir: dir, PeerFiles: true, MaxBytes: 2} }})
			d := s.recorder
			st := d.store
			rule := dvr.Rule{UserID: 1, Title: "News", SlotMinute: -1, Enabled: true, Keep: dvr.Keep{Mode: dvr.KeepDays, N: 1}}
			if err := st.SaveRule(ctx, &rule); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "news.ts")
			if err := os.WriteFile(path, []byte("different file"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "deferred" {
				if _, err := s.o.DB.ExecContext(ctx, "INSERT INTO livetv_dvr_removals(id,path,size_bytes,retry_ms) VALUES('old',?,4,0)", path); err != nil {
					t.Fatal(err)
				}
				if err := d.retryRecordingRemovals(ctx, nil); err != nil {
					t.Fatal(err)
				}
				pending, err := st.PendingRecordingRemovals(ctx)
				if err != nil || len(pending) != 1 {
					t.Fatal(pending, err)
				}
			} else {
				rec := dvr.Recording{ID: "old", JobID: "old", UserID: 1, Writer: "worker", RuleID: rule.ID, SizeBytes: 4, Status: dvr.JobCompleted, Path: path, Created: time.Now().Add(-72 * time.Hour), MediaPrefix: &dvr.MediaPrefix{Size: 4, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("news")))}}
				if err := st.SaveRecording(ctx, &rec); err != nil {
					t.Fatal(err)
				}
				if mode == "timed" {
					_ = d.applyRuleRetention(ctx, rule)
				} else {
					_, _ = d.cleanStorage(ctx, 0)
				}
				_, row := st.Recording(ctx, rec.ID)
				if row != nil {
					t.Fatal(row)
				}
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "different file" {
				t.Error("unrelated file removed", err)
			}
		})
	}
}
