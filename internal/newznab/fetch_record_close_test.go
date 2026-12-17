package newznab

import (
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/vault"
)

// Close settles the download record of a playback payload still queued when
// it starts: the payload is stored, its unplayable document kept, and the
// record written with the vault's verdict and key, exactly once, also for a
// client a reload removed first.
func TestManagerCloseSettlesFetchRecords(t *testing.T) {
	for _, body := range []struct{ xml, reason string }{
		{unplayableSparseNZB, vault.RejectSparse},
		{unplayableExecutableNZB, vault.RejectExecutable},
	} {
		for _, reload := range []string{"kept", "removed"} {
			t.Run(body.reason+" "+reload, func(t *testing.T) {
				f := newCloseFixture(t, body.xml, nil)
				f.playbackFetch(t)
				<-f.held.waiting // the queued payload is being stored
				if reload == "removed" {
					f.m.Reload(nil)
				}
				closed := make(chan struct{})
				go func() {
					f.m.Close()
					close(closed)
				}()
				w := f.m.opts.cacheWriter
				for {
					w.mu.Lock()
					closing := w.closed
					w.mu.Unlock()
					if closing {
						break
					}
					time.Sleep(time.Millisecond)
				}
				close(f.held.gate)
				<-closed
				rows, err := f.m.db.QueryContext(t.Context(), `SELECT outcome,vault_key FROM newznab_fetches`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var got []string
				for rows.Next() {
					var outcome, key string
					if err := rows.Scan(&outcome, &key); err != nil {
						t.Fatal(err)
					}
					got = append(got, outcome+" "+key)
				}
				if len(got) != 1 || !strings.HasPrefix(got[0], fetchRejected+body.reason+" "+vault.RejectedKeyPrefix+body.reason+":") {
					t.Fatalf("records after Close: %q, want one %s%s with its rejected key", got, fetchRejected, body.reason)
				}
			})
		}
	}
}
