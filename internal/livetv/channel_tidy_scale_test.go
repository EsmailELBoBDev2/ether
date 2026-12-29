package livetv

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// Benchmark the actual owner route's work on a warm imported lineup,
// including a last-page preview and both transactions. No provider traffic.
func BenchmarkTidyGroups(b *testing.B) {
	benchmarkTidyGroups(b, false)
}

// Use a separate test process per database mode for independent RSS peaks.
func BenchmarkTidyFile(b *testing.B) {
	benchmarkTidyGroups(b, true)
}

func benchmarkTidyGroups(b *testing.B, file bool) {
	for _, size := range []int{1000, 50000, 200000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			ctx := b.Context()
			var db *sql.DB
			if file {
				var err error
				db, err = store.Open(ctx, b.TempDir())
				if err != nil {
					b.Fatal(err)
				}
				defer db.Close()
			} else {
				db = store.OpenTest(b)
			}
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Rollback()
			stmt, err := tx.PrepareContext(ctx, "INSERT INTO livetv_channels(id,data) VALUES(?,?)")
			if err != nil {
				b.Fatal(err)
			}
			defer stmt.Close()
			for n := 0; n < size; n++ {
				c := Channel{ID: fmt.Sprintf("slot-%06d", n), Number: strconv.Itoa(n + 1), Name: fmt.Sprintf("UK| Willow %d HD", n+1), Kind: "iptv", SourceID: "local", Group: strconv.Itoa(n / 250), Enabled: true}
				raw, err := json.Marshal(c)
				if err != nil {
					b.Fatal(err)
				}
				if _, err = stmt.ExecContext(ctx, c.ID, string(raw)); err != nil {
					b.Fatal(err)
				}
			}
			if err = tx.Commit(); err != nil {
				b.Fatal(err)
			}
			s, err := New(Options{DB: db})
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			if _, err = s.channelSummaries(ctx); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			var longest [2]time.Duration
			var preview [2]time.Duration
			var stage int
			var start time.Time
			ctx = context.WithValue(ctx, tidyWriterTiming{}, func(held bool) {
				if held {
					start = time.Now()
				} else {
					longest[stage] = max(longest[stage], time.Since(start))
				}
			})
			ctx = context.WithValue(ctx, tidyJournalTiming{}, ctx.Value(tidyWriterTiming{}))
			pages := func() int64 {
				var count int64
				if store.DialectOf(db) != store.Postgres {
					if err := db.QueryRowContext(ctx, "SELECT page_count * page_size FROM pragma_page_count, pragma_page_size").Scan(&count); err != nil {
						b.Fatal(err)
					}
				}
				return count
			}
			initial := pages()
			var growth, restoredGrowth int64
			var applied float64
			warm := tidyRSS("VmRSS:")
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				for idx, restore := range []bool{false, true} {
					stage = idx
					req := tidyRequest{All: true, Action: "clean", Restore: restore, Limit: 100, Offset: size - 100}
					begin := time.Now()
					page, err := s.tidyChannels(ctx, req, false)
					preview[stage] = max(preview[stage], time.Since(begin))
					if err != nil || len(page.Rows) != 100 || page.Total != size {
						b.Fatalf("preview %v %d/%d", err, len(page.Rows), page.Total)
					}
					req.Revision = page.Revision
					result, err := s.tidyChannels(ctx, req, true)
					if !restore {
						applied = tidyRSS("VmHWM:")
						growth = pages() - initial
					} else {
						restoredGrowth = pages() - initial
					}
					if err != nil || result.Changed != size {
						b.Fatalf("restore=%v changed=%d err=%v", restore, result.Changed, err)
					}
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(preview[0].Microseconds())/1000, "preview-ms")
			b.ReportMetric(float64(preview[1].Microseconds())/1000, "restore-preview-ms")
			b.ReportMetric(float64(longest[0].Microseconds())/1000, "apply-max-held-ms")
			b.ReportMetric(float64(longest[1].Microseconds())/1000, "restore-max-held-ms")
			b.ReportMetric(warm, "warm-MiB")
			b.ReportMetric(applied, "apply-peak-MiB")
			b.ReportMetric(float64(growth)/(1<<20), "db-growth-MiB")
			b.ReportMetric(float64(restoredGrowth)/(1<<20), "undo-db-growth-MiB")
			b.ReportMetric(tidyRSS("VmHWM:"), "peak-MiB")
		})
	}
}

// On Linux this is the kernel's high-water mark of the entire test
// process, including database setup, Go runtime and the warm snapshot.
func tidyRSS(key string) float64 {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == key && fields[2] == "kB" {
			n, _ := strconv.ParseFloat(fields[1], 64)
			return n / 1024
		}
	}
	return 0
}
