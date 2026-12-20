package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/perftrace"
)

// Request lineage.
//
// A request's QueryStats count the statements whose context carries them.
// Work the request starts on a context without them (context.Background, a
// timeout of its own, DetachQueryStats, a goroutine started with a fresh
// context) still runs because of the request, and a gate that misses it
// misses the request's cost: a restricted viewer's Home once ran thousands
// of policy lookups on context.Background that no request counted.
//
// While the performance harness tracks lineage, each measured request runs
// its handler on a goroutine bound to its QueryStats (BindRequestLineage).
// A statement with no QueryStats in its context is traced through its
// goroutine's ancestry, the runtime's "created by ... in goroutine N", to a
// bound request goroutine, and recorded into that request's QueryStats as
// detached work. A statement no bound request started and no origin names
// (perftrace.WithOrigin) is unattributed: every request in flight on the
// same database records it so the gate can fail on it. Requests on another
// database (another App in the same process) are not its concern. Nothing
// here runs unless tracking is on.

var activeLineage atomic.Pointer[requestLineage]

type requestLineage struct {
	mu sync.Mutex
	// goroutines maps each goroutine resolved so far to the binding it
	// belongs to; nil records one that belongs to no bound request.
	goroutines map[uint64]*lineageBinding
	bindings   map[*lineageBinding]struct{}
}

type lineageBinding struct {
	rec recorder
	// domain names the database the request runs on (LineageDomain).
	domain string
	mu     sync.Mutex
	// detached and unattributed are keyed by SQL text.
	detached     map[string]*StatementStat
	unattributed map[string]*StatementStat
}

// TrackRequestLineage turns lineage tracking on or off for the process.
// Only the performance harness turns it on.
func TrackRequestLineage(on bool) {
	if !on {
		activeLineage.Store(nil)
		return
	}
	activeLineage.CompareAndSwap(nil, &requestLineage{goroutines: map[uint64]*lineageBinding{}, bindings: map[*lineageBinding]struct{}{}})
}

// RequestLineageTracked reports whether lineage tracking is on.
func RequestLineageTracked() bool { return activeLineage.Load() != nil }

// RequestLineage is what one bound request's lineage collected.
type RequestLineage struct {
	// Detached are statements its goroutines ran without its QueryStats;
	// they are also in its QueryStats.
	Detached []StatementStat
	// Unattributed are statements that ran while it was bound which no
	// bound request started and no origin names.
	Unattributed []StatementStat
}

// BindRequestLineage binds the calling goroutine, and every goroutine it
// starts from now on, to the QueryStats ctx carries, for a request on the
// database domain names (LineageDomain). release unbinds them and returns
// what the lineage collected; call it once the request's background work
// has settled. Without tracking it does nothing.
func BindRequestLineage(ctx context.Context, domain string) (release func() RequestLineage) {
	l := activeLineage.Load()
	rec := recorderFrom(ctx)
	if l == nil || rec == nil {
		return func() RequestLineage { return RequestLineage{} }
	}
	b := &lineageBinding{rec: rec, domain: domain, detached: map[string]*StatementStat{}, unattributed: map[string]*StatementStat{}}
	id, _ := currentGoroutine()
	l.mu.Lock()
	l.goroutines[id] = b
	l.bindings[b] = struct{}{}
	l.mu.Unlock()
	var once sync.Once
	var out RequestLineage
	return func() RequestLineage {
		once.Do(func() {
			l.mu.Lock()
			delete(l.bindings, b)
			for g, owner := range l.goroutines {
				if owner == b {
					delete(l.goroutines, g)
				}
			}
			l.mu.Unlock()
			b.mu.Lock()
			out.Detached = statementList(b.detached)
			out.Unattributed = statementList(b.unattributed)
			b.mu.Unlock()
		})
		return out
	}
}

func statementList(m map[string]*StatementStat) []StatementStat {
	out := make([]StatementStat, 0, len(m))
	for _, st := range m {
		out = append(out, *st)
	}
	return out
}

func (b *lineageBinding) note(m map[string]*StatementStat, query string, rows int64, d time.Duration) {
	b.mu.Lock()
	st := m[query]
	if st == nil {
		st = &StatementStat{SQL: query, Site: callSite()}
		m[query] = st
	}
	st.Count++
	st.Rows += rows
	st.Time += d
	b.mu.Unlock()
}

// lineageRecorder is the recorder for a statement whose context carries no
// QueryStats: the bound request its goroutine descends from, or nil.
func lineageRecorder() recorder {
	l := activeLineage.Load()
	if l == nil {
		return nil
	}
	if b := l.resolve(); b != nil {
		return &detachedRecorder{binding: b}
	}
	return nil
}

// statementRecorder is the recorder for a statement on the database domain
// names: its context's, its lineage's, or, when it has neither and no origin
// names it, the unattributed recorder of the requests in flight there.
func statementRecorder(ctx context.Context, domain string) recorder {
	if rec := recorderFrom(ctx); rec != nil {
		return rec
	}
	l := activeLineage.Load()
	if l == nil || ctx != nil && perftrace.Origin(ctx) != "" {
		return nil
	}
	l.mu.Lock()
	bound := false
	for b := range l.bindings {
		if b.domain == domain {
			bound = true
			break
		}
	}
	l.mu.Unlock()
	if !bound {
		return nil
	}
	return &unattributedRecorder{lineage: l, domain: domain}
}

// LineageDomain names the database db opens for request lineage.
func LineageDomain(ctx context.Context, db *sql.DB) (string, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var domain string
	err = conn.Raw(func(c any) error {
		switch c := c.(type) {
		case *stmtConn:
			domain = c.fileGate().lineageDomain()
		case *pgConn:
			domain = c.domain
		default:
			return fmt.Errorf("store: no lineage domain for %T", c)
		}
		return nil
	})
	return domain, err
}

// resolve finds the binding of the calling goroutine.
func (l *requestLineage) resolve() *lineageBinding {
	l.mu.Lock()
	bound := len(l.bindings) != 0
	l.mu.Unlock()
	if !bound {
		return nil
	}
	id, parent := currentGoroutine()
	l.mu.Lock()
	defer l.mu.Unlock()
	if b, ok := l.goroutines[id]; ok {
		return b
	}
	if b, ok := l.goroutines[parent]; ok {
		l.goroutines[id] = b
		return b
	}
	// The parent has not run a statement yet. Walk the ancestry through
	// every live goroutine; an ancestor that has exited ends the walk.
	parents := allGoroutineParents()
	chain := []uint64{id}
	var found *lineageBinding
	for g := parent; g != 0; g = parents[g] {
		if b, ok := l.goroutines[g]; ok {
			found = b
			break
		}
		chain = append(chain, g)
		if len(chain) > 64 {
			break
		}
	}
	for _, g := range chain {
		l.goroutines[g] = found
	}
	return found
}

// detachedRecorder records into a bound request's QueryStats and notes the
// statement as detached work.
type detachedRecorder struct{ binding *lineageBinding }

func (r *detachedRecorder) record(query string, rows int64, d time.Duration) {
	r.binding.rec.record(query, rows, d)
	r.binding.note(r.binding.detached, query, rows, d)
}
func (r *detachedRecorder) addSQLCounts(reads, writes, transactions int64) {
	r.binding.rec.addSQLCounts(reads, writes, transactions)
}
func (r *detachedRecorder) waited(d time.Duration) { r.binding.rec.waited(d) }
func (r *detachedRecorder) beganWrite()            { r.binding.rec.beganWrite() }

// unattributedRecorder notes a statement in every request in flight on its
// database.
type unattributedRecorder struct {
	lineage *requestLineage
	domain  string
}

func (r *unattributedRecorder) record(query string, rows int64, d time.Duration) {
	r.lineage.mu.Lock()
	bindings := make([]*lineageBinding, 0, len(r.lineage.bindings))
	for b := range r.lineage.bindings {
		if b.domain == r.domain {
			bindings = append(bindings, b)
		}
	}
	r.lineage.mu.Unlock()
	for _, b := range bindings {
		b.note(b.unattributed, query, rows, d)
	}
}
func (r *unattributedRecorder) addSQLCounts(int64, int64, int64) {}
func (r *unattributedRecorder) waited(time.Duration)             {}
func (r *unattributedRecorder) beganWrite()                      {}

var goroutineHeader = []byte("goroutine ")
var createdIn = []byte(" in goroutine ")

// currentGoroutine returns the calling goroutine's ID and the ID of the
// goroutine that started it (0 when the runtime does not say).
func currentGoroutine() (id, parent uint64) {
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, false)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	return parseGoroutine(buf)
}

// parseGoroutine reads one goroutine's ID and its creator's from its stack.
func parseGoroutine(stack []byte) (id, parent uint64) {
	if rest, ok := bytes.CutPrefix(stack, goroutineHeader); ok {
		if end := bytes.IndexByte(rest, ' '); end > 0 {
			id, _ = strconv.ParseUint(string(rest[:end]), 10, 64)
		}
	}
	if i := bytes.LastIndex(stack, createdIn); i >= 0 {
		rest := stack[i+len(createdIn):]
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			end = len(rest)
		}
		parent, _ = strconv.ParseUint(string(bytes.TrimSpace(rest[:end])), 10, 64)
	}
	return id, parent
}

// allGoroutineParents maps every live goroutine to the goroutine that
// started it.
func allGoroutineParents() map[uint64]uint64 {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	out := map[uint64]uint64{}
	for _, stack := range bytes.Split(buf, []byte("\n\n")) {
		if id, parent := parseGoroutine(stack); id != 0 {
			out[id] = parent
		}
	}
	return out
}
