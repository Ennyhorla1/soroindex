package main

import (
	"flag"
	"time"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// registerPragmaFlags adds the SQLite tuning flags to fs and returns a
// function that reads them after parsing. Each flag also has an environment
// variable (SEP47IDX_SQLITE_CACHE_KIB and so on); ApplyEnv, which the common
// flags' resolver runs over the whole flag set, fills them. Defaults are
// store.DefaultPragmas, the values measured in docs/sync-benchmark.md and
// docs/query-benchmark.md. An out-of-range value is rejected when the
// database is opened, so a bad setting fails at startup.
func registerPragmaFlags(fs *flag.FlagSet) func() store.Pragmas {
	d := store.DefaultPragmas()
	cache := fs.Int("sqlite-cache-kib", d.CacheSizeKiB, "SQLite page cache per connection in KiB (env SEP47IDX_SQLITE_CACHE_KIB)")
	mmap := fs.Int("sqlite-mmap-mib", d.MmapSizeMiB, "SQLite memory-mapped read size in MiB; -1 turns mmap off (env SEP47IDX_SQLITE_MMAP_MIB)")
	busy := fs.Duration("sqlite-busy-timeout", d.BusyTimeout, "how long a connection waits on a lock before failing (env SEP47IDX_SQLITE_BUSY_TIMEOUT)")
	wal := fs.Int("sqlite-wal-autocheckpoint", d.WALAutocheckpoint, "WAL pages that trigger a checkpoint; -1 turns it off; applied to the writer only, never to read-only connections (env SEP47IDX_SQLITE_WAL_AUTOCHECKPOINT)")
	return func() store.Pragmas {
		return store.Pragmas{CacheSizeKiB: *cache, MmapSizeMiB: *mmap, BusyTimeout: time.Duration(*busy), WALAutocheckpoint: *wal}
	}
}
