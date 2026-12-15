package store

import (
	"fmt"

	"modernc.org/libc"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"modernc.org/sqlite/pcache"
)

var sqlitePageCache = pcache.New()

// configureSQLiteRuntime runs before any SQLite connection is opened. A
// private URI cache alone cannot avoid pcache1's global LRU in builds with
// SQLITE_ENABLE_MEMORY_MANAGEMENT, so use modernc's per-cache implementation.
func configureSQLiteRuntime() {
	tls := libc.NewTLS()
	defer tls.Close()
	args := tls.Alloc(16)
	defer tls.Free(16)

	if rc := sqlite3.Xsqlite3_config(tls, sqlite3.SQLITE_CONFIG_MEMSTATUS, libc.VaList(args, int32(0))); rc != sqlite3.SQLITE_OK {
		panic(fmt.Sprintf("configure SQLite MEMSTATUS: result %d", rc))
	}
	// SQLite allocates and owns this lookaside buffer on each connection.
	if rc := sqlite3.Xsqlite3_config(tls, sqlite3.SQLITE_CONFIG_LOOKASIDE, libc.VaList(args, int32(1200), int32(128))); rc != sqlite3.SQLITE_OK {
		panic(fmt.Sprintf("configure SQLite LOOKASIDE: result %d", rc))
	}
	sqlite.MustRegisterPageCache(sqlitePageCache)
}
