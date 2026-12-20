package store

import (
	"context"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/perftrace"
)

// The database census.
//
// Every gate the performance tests have (the route sweep, the performance
// gate, the lab's Home probes) measures a request. A census measures what
// the server does to its database when nobody asks: every statement and
// transaction this process runs, on either dialect, grouped by the origin
// its context names (perftrace.WithOrigin). Work whose context names none is
// grouped by where it runs (Unattributed): the loop that started the
// goroutine and the statement's call site. Only tests take a census; with
// none running it costs one atomic load per statement.

// CensusCounts is the database work of one origin.
type CensusCounts struct {
	// Statements run, and the rows they returned.
	Statements, Rows int64
	// Reads and Writes classify the statements as QueryStats does.
	Reads, Writes int64
	// ReadTxns and WriteTxns count transactions begun: BeginTx, read-only
	// or not, and BEGIN in SQL text.
	ReadTxns, WriteTxns int64
	// SQLite writer turns taken, by the class the gate gave them:
	// Foreground (a client's), Background (WithSQLiteBackgroundWriter) and
	// IndexBuild (a background turn admitted only while no foreground
	// writer waits).
	ForegroundTurns, BackgroundTurns, IndexBuildTurns int64
	// QueuedBehindIndexBuild counts writers of this origin that found an
	// online index build holding the writer and queued behind it;
	// PassedOverIndexBuild counts the times a foreground writer of this
	// origin took the turn ahead of a waiting index build.
	QueuedBehindIndexBuild, PassedOverIndexBuild int64
	DBTime                                       time.Duration
}

// Transactions is every transaction begun, read or write.
func (c CensusCounts) Transactions() int64 { return c.ReadTxns + c.WriteTxns }

// CensusStatement is one SQL text's share of an origin's work.
type CensusStatement struct {
	SQL   string
	Site  string // where it was first issued
	Count int64
	Rows  int64
}

// CensusOrigin is one origin's work since the census began.
type CensusOrigin struct {
	Origin string
	// Unattributed is set when no context named the work: Origin is then
	// the loop that runs it and the call site of its first statement.
	Unattributed bool
	CensusCounts
	// Top statements, most frequent first.
	SQL []CensusStatement
}

// Census collects database work by origin. See StartCensus.
type Census struct {
	mu      sync.Mutex
	origins map[string]*censusEntry
	// collect gates recording: Reset clears it while it swaps the maps.
	stopped atomic.Bool
}

type censusEntry struct {
	origin       string
	unattributed bool
	CensusCounts
	sql map[string]*CensusStatement
}

const maxCensusStatements = 64

var activeCensus atomic.Pointer[Census]

// StartCensus begins counting every statement and transaction of this
// process, until Stop. Only one census runs at a time: a second start
// replaces the first. Tests that take one must not run in parallel with
// other tests that use a database, whose work would be counted too.
func StartCensus() *Census {
	c := &Census{origins: map[string]*censusEntry{}}
	activeCensus.Store(c)
	return c
}

// Stop ends the census. Its counts stay readable.
func (c *Census) Stop() {
	c.stopped.Store(true)
	activeCensus.CompareAndSwap(c, nil)
}

// Reset forgets everything counted so far: a test resets once start-up has
// settled, so the census holds only what the idle server did.
func (c *Census) Reset() {
	c.mu.Lock()
	c.origins = map[string]*censusEntry{}
	c.mu.Unlock()
}

// Origins returns each origin's work, sorted by name.
func (c *Census) Origins() []CensusOrigin {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CensusOrigin, 0, len(c.origins))
	for _, e := range c.origins {
		o := CensusOrigin{Origin: e.origin, Unattributed: e.unattributed, CensusCounts: e.CensusCounts}
		for _, st := range e.sql {
			o.SQL = append(o.SQL, *st)
		}
		sort.Slice(o.SQL, func(i, j int) bool {
			if o.SQL[i].Count != o.SQL[j].Count {
				return o.SQL[i].Count > o.SQL[j].Count
			}
			return o.SQL[i].SQL < o.SQL[j].SQL
		})
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Origin < out[j].Origin })
	return out
}

func runningCensus() *Census {
	c := activeCensus.Load()
	if c == nil || c.stopped.Load() {
		return nil
	}
	return c
}

// entry returns the origin ctx names, or the unattributed origin of the
// calling goroutine.
func (c *Census) entry(ctx context.Context) *censusEntry {
	origin := ""
	if ctx != nil {
		origin = perftrace.Origin(ctx)
	}
	unattributed := origin == ""
	if unattributed {
		origin = unattributedOrigin()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.origins[origin]
	if e == nil {
		e = &censusEntry{origin: origin, unattributed: unattributed}
		c.origins[origin] = e
	}
	return e
}

func (c *Census) update(ctx context.Context, fn func(*censusEntry)) {
	e := c.entry(ctx)
	c.mu.Lock()
	fn(e)
	c.mu.Unlock()
}

// censusSkip are goroutine entry wrappers that say nothing about the loop
// they run: the census names the loop inside them.
var censusSkip = []string{
	"(*backgroundGroup).start.func", "lifecycle.(*Group).Start.func", "(*Solo).RunAsLeader",
	"(*Postgres).RunAsLeader", "sync.(*WaitGroup).Go.func", "(*WaitGroup).Go.func",
}

// unattributedOrigin names work without an origin by the goroutine's
// outermost frame of this module that is not a wrapper, and the first frame
// outside database/sql and this package: where its statement was issued.
func unattributedOrigin() string {
	pcs := make([]uintptr, 128)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var site, loop string
	for {
		f, more := frames.Next()
		fn := f.Function
		if strings.Contains(fn, "/ether/internal/") || strings.Contains(fn, "/ether/cmd/") {
			short := fn[strings.LastIndex(fn, "/")+1:]
			if site == "" && !strings.HasPrefix(fn, storePackage) {
				file := f.File
				if i := strings.Index(file, "/internal/"); i >= 0 {
					file = file[i+1:]
				}
				site = file + ":" + strconv.Itoa(f.Line)
			}
			wrapper := strings.HasPrefix(fn, storePackage)
			for _, skip := range censusSkip {
				wrapper = wrapper || strings.Contains(short, skip)
			}
			if !wrapper {
				loop = short
			}
		}
		if !more {
			break
		}
	}
	if loop == "" {
		loop = "?"
	}
	return "unattributed: " + loop + " @ " + site
}

func (e *censusEntry) statement(query string, rows int64, d time.Duration) {
	e.Statements++
	e.Rows += rows
	e.DBTime += d
	st := e.sql[query]
	if st == nil {
		if len(e.sql) >= maxCensusStatements {
			return
		}
		if e.sql == nil {
			e.sql = map[string]*CensusStatement{}
		}
		st = &CensusStatement{SQL: strings.Join(strings.Fields(query), " ")}
		e.sql[query] = st
	}
	st.Count++
	st.Rows += rows
}

// censusRecorder records a statement into a census beside the request's
// own QueryStats (inner, which may be nil).
type censusRecorder struct {
	census *Census
	entry  *censusEntry
	inner  recorder
}

// withCensus adds the running census, if there is one, to what a driver
// records a statement into.
func withCensus(ctx context.Context, inner recorder) recorder {
	c := runningCensus()
	if c == nil {
		return inner
	}
	return &censusRecorder{census: c, entry: c.entry(ctx), inner: inner}
}

func (r *censusRecorder) record(query string, rows int64, d time.Duration) {
	r.census.mu.Lock()
	r.entry.statement(query, rows, d)
	r.census.mu.Unlock()
	if r.inner != nil {
		r.inner.record(query, rows, d)
	}
}

func (r *censusRecorder) addSQLCounts(reads, writes, transactions int64) {
	r.census.mu.Lock()
	r.entry.Reads += reads
	r.entry.Writes += writes
	r.entry.WriteTxns += transactions
	r.census.mu.Unlock()
	if r.inner != nil {
		r.inner.addSQLCounts(reads, writes, transactions)
	}
}

func (r *censusRecorder) waited(d time.Duration) {
	if r.inner != nil {
		r.inner.waited(d)
	}
}

func (r *censusRecorder) beganWrite() {
	r.census.mu.Lock()
	r.entry.WriteTxns++
	r.census.mu.Unlock()
	if r.inner != nil {
		r.inner.beganWrite()
	}
}

// unwrapCensus records a finished statement into the census of rec, if it
// has one, and returns what else rec records into.
func unwrapCensus(rec recorder, query string, rows int64, d time.Duration, record bool) recorder {
	c, ok := rec.(*censusRecorder)
	if !ok {
		return rec
	}
	if record {
		c.census.mu.Lock()
		c.entry.statement(query, rows, d)
		c.census.mu.Unlock()
	}
	return c.inner
}

// censusBeganRead counts a read-only transaction.
func censusBeganRead(ctx context.Context) {
	if c := runningCensus(); c != nil {
		c.update(ctx, func(e *censusEntry) { e.ReadTxns++ })
	}
}

// censusTurn counts a SQLite writer turn by its class.
func censusTurn(ctx context.Context, background, indexBuild bool) {
	c := runningCensus()
	if c == nil {
		return
	}
	c.update(ctx, func(e *censusEntry) {
		switch {
		case indexBuild:
			e.IndexBuildTurns++
		case background:
			e.BackgroundTurns++
		default:
			e.ForegroundTurns++
		}
	})
}

// censusQueuedBehindBuild counts a writer that queued while an index build
// held the writer.
func censusQueuedBehindBuild(ctx context.Context) {
	if c := runningCensus(); c != nil {
		c.update(ctx, func(e *censusEntry) { e.QueuedBehindIndexBuild++ })
	}
}

// censusPassedOver counts a foreground writer that took its turn ahead of
// a waiting index build. origin is the one its waiter recorded.
func censusPassedOver(origin string) {
	c := runningCensus()
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.origins[origin]
	if e == nil {
		e = &censusEntry{origin: origin, unattributed: strings.HasPrefix(origin, "unattributed: ")}
		c.origins[origin] = e
	}
	e.PassedOverIndexBuild++
}

// censusOriginOf is the origin a census would record ctx's work under, or
// "" when no census runs.
func censusOriginOf(ctx context.Context) string {
	if runningCensus() == nil {
		return ""
	}
	if origin := perftrace.Origin(ctx); origin != "" {
		return origin
	}
	return unattributedOrigin()
}

var indexBuildHold atomic.Pointer[func(ctx context.Context, index string)]

// HoldIndexBuilds makes every online index build call hold before it builds
// its index: on SQLite inside the build's writer turn, so the build holds the
// writer for as long as hold runs, and on PostgreSQL before each deferred
// index. Tests use it to keep a build open for as long as they measure
// around it. restore removes it.
func HoldIndexBuilds(hold func(ctx context.Context, index string)) (restore func()) {
	indexBuildHold.Store(&hold)
	return func() { indexBuildHold.CompareAndSwap(&hold, nil) }
}

func holdIndexBuild(ctx context.Context, index string) {
	if hold := indexBuildHold.Load(); hold != nil {
		(*hold)(ctx, index)
	}
}
