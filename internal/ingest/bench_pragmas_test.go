package ingest

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// benchPragmas reads the SEP47IDX_SQLITE_* variables the sync and serve
// commands read, so BenchmarkSyncThroughput can run under any pragma set:
// SEP47IDX_SQLITE_CACHE_KIB=65536 go test -bench BenchmarkSyncThroughput ...
// Unset variables leave the field zero, which means store.DefaultPragmas.
func benchPragmas(tb testing.TB) store.Pragmas {
	tb.Helper()
	num := func(name string) int {
		v := os.Getenv(name)
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			tb.Fatalf("%s=%q: %v", name, v, err)
		}
		return n
	}
	p := store.Pragmas{CacheSizeKiB: num("SEP47IDX_SQLITE_CACHE_KIB"), MmapSizeMiB: num("SEP47IDX_SQLITE_MMAP_MIB"), WALAutocheckpoint: num("SEP47IDX_SQLITE_WAL_AUTOCHECKPOINT")}
	if v := os.Getenv("SEP47IDX_SQLITE_BUSY_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			tb.Fatalf("SEP47IDX_SQLITE_BUSY_TIMEOUT=%q: %v", v, err)
		}
		p.BusyTimeout = d
	}
	return p
}
