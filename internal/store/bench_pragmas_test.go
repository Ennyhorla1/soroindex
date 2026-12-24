package store

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// benchPragmas reads the SEP47IDX_SQLITE_* variables the serve and sync
// commands read, so a benchmark can be run under any pragma set without code
// changes: SEP47IDX_SQLITE_CACHE_KIB=65536 go test -bench ... Unset variables
// leave the field zero, which means DefaultPragmas.
func benchPragmas(tb testing.TB) Pragmas {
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
	p := Pragmas{CacheSizeKiB: num("SEP47IDX_SQLITE_CACHE_KIB"), MmapSizeMiB: num("SEP47IDX_SQLITE_MMAP_MIB"), WALAutocheckpoint: num("SEP47IDX_SQLITE_WAL_AUTOCHECKPOINT")}
	if v := os.Getenv("SEP47IDX_SQLITE_BUSY_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			tb.Fatalf("SEP47IDX_SQLITE_BUSY_TIMEOUT=%q: %v", v, err)
		}
		p.BusyTimeout = d
	}
	return p
}
