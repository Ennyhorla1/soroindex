package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func pragmaInt(t *testing.T, s *Store, name string) int64 {
	t.Helper()
	var v int64
	if err := s.DB.QueryRow("PRAGMA " + name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func TestPragmasApplyToWriterAndReader(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "p.db")
	want := Pragmas{CacheSizeKiB: 12345, MmapSizeMiB: 64, BusyTimeout: 7 * time.Second, WALAutocheckpoint: 77}
	w, err := Open(ctx, path, Options{Passphrase: "p", Pragmas: want})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	for name, wantV := range map[string]int64{"cache_size": -12345, "mmap_size": 64 << 20, "busy_timeout": 7000, "wal_autocheckpoint": 77} {
		if got := pragmaInt(t, w, name); got != wantV {
			t.Errorf("writer %s = %d, want %d", name, got, wantV)
		}
	}
	r, err := Open(ctx, path, Options{Passphrase: "p", ReadOnly: true, Pragmas: want})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	for name, wantV := range map[string]int64{"cache_size": -12345, "mmap_size": 64 << 20, "busy_timeout": 7000} {
		if got := pragmaInt(t, r, name); got != wantV {
			t.Errorf("reader %s = %d, want %d", name, got, wantV)
		}
	}
	// A pragma that needs write access is never sent to a read-only
	// connection: its wal_autocheckpoint stays at SQLite's own value.
	if got := pragmaInt(t, r, "wal_autocheckpoint"); got == 77 {
		t.Errorf("read-only connection received wal_autocheckpoint %d", got)
	}
}

func TestPragmasDefaultsApplyWhenUnset(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "d.db"), Options{Passphrase: "p"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	d := DefaultPragmas()
	if got := pragmaInt(t, s, "cache_size"); got != -int64(d.CacheSizeKiB) {
		t.Errorf("cache_size = %d, want %d", got, -d.CacheSizeKiB)
	}
	if got := pragmaInt(t, s, "busy_timeout"); got != d.BusyTimeout.Milliseconds() {
		t.Errorf("busy_timeout = %d, want %d", got, d.BusyTimeout.Milliseconds())
	}
}

func TestPragmasOffValues(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "o.db"), Options{Passphrase: "p", Pragmas: Pragmas{MmapSizeMiB: -1, WALAutocheckpoint: -1}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if got := pragmaInt(t, s, "mmap_size"); got != 0 {
		t.Errorf("mmap_size = %d, want 0 (off)", got)
	}
	if got := pragmaInt(t, s, "wal_autocheckpoint"); got != 0 {
		t.Errorf("wal_autocheckpoint = %d, want 0 (off)", got)
	}
}

func TestPragmasInvalidFailAtOpen(t *testing.T) {
	cases := map[string]Pragmas{
		"negative cache":      {CacheSizeKiB: -1},
		"huge cache":          {CacheSizeKiB: MaxCacheSizeKiB + 1},
		"mmap below -1":       {MmapSizeMiB: -2},
		"huge mmap":           {MmapSizeMiB: MaxMmapSizeMiB + 1},
		"negative busy":       {BusyTimeout: -time.Second},
		"sub-millisecond":     {BusyTimeout: time.Microsecond},
		"huge busy":           {BusyTimeout: MaxBusyTimeout + time.Second},
		"checkpoint below -1": {WALAutocheckpoint: -2},
		"huge checkpoint":     {WALAutocheckpoint: MaxWALAutocheckpoint + 1},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x.db")
			_, err := Open(context.Background(), path, Options{Passphrase: "p", Pragmas: p})
			if !errors.Is(err, ErrInvalidPragma) {
				t.Fatalf("err = %v, want ErrInvalidPragma", err)
			}
		})
	}
}
