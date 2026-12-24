package store

import (
	"errors"
	"fmt"
	"net/url"
	"time"
)

// ErrInvalidPragma means a configured SQLite pragma value is out of range.
// Open returns it before touching the database, so a bad flag or environment
// value fails at startup instead of silently running with something else.
var ErrInvalidPragma = errors.New("invalid sqlite pragma")

// Pragmas are the SQLite tuning values the index exposes. Zero in any field
// means "use the default" (DefaultPragmas), never "off"; the one value that
// legitimately means off, WALAutocheckpoint 0, is spelled -1 here, so an
// unset field cannot be mistaken for a request to turn checkpoints off.
type Pragmas struct {
	// CacheSizeKiB is the page cache per connection, in KiB (cache_size with
	// a negative argument). It applies to read-write and read-only connections.
	CacheSizeKiB int
	// MmapSizeMiB is how much of the database file SQLite may memory-map for (-1 turns it off)
	// reads (mmap_size). It applies to read-write and read-only connections.
	MmapSizeMiB int
	// BusyTimeout is how long a connection waits on a lock before returning
	// SQLITE_BUSY (busy_timeout). Applies to every connection.
	BusyTimeout time.Duration
	// WALAutocheckpoint is the WAL size, in pages, at which a commit triggers a
	// checkpoint (wal_autocheckpoint). -1 turns automatic checkpoints off. It
	// is applied only to the writer: a checkpoint writes to the database file,
	// so a read-only connection never receives it.
	WALAutocheckpoint int
}

// Bounds past which a value buys nothing or could only be a typo.
const (
	// MaxCacheSizeKiB is 8 GiB per connection.
	MaxCacheSizeKiB = 8 << 20
	// MaxMmapSizeMiB is 1 TiB; SQLite itself clamps to its compile-time limit.
	MaxMmapSizeMiB = 1 << 20
	// MaxBusyTimeout is ten minutes.
	MaxBusyTimeout = 10 * time.Minute
	// MaxWALAutocheckpoint is 4 Mi pages.
	MaxWALAutocheckpoint = 4 << 20
)

// DefaultPragmas returns the values used when a field is left zero. Each is
// the measured choice recorded in docs/sync-benchmark.md and
// docs/query-benchmark.md, with the commands that produced it.
func DefaultPragmas() Pragmas {
	return Pragmas{
		CacheSizeKiB:      defaultCacheSizeKiB,
		MmapSizeMiB:       defaultMmapSizeMiB,
		BusyTimeout:       10 * time.Second,
		WALAutocheckpoint: 1000,
	}
}

// WithDefaults returns p with every zero field replaced by its default.
func (p Pragmas) WithDefaults() Pragmas {
	d := DefaultPragmas()
	if p.CacheSizeKiB == 0 {
		p.CacheSizeKiB = d.CacheSizeKiB
	}
	if p.MmapSizeMiB == 0 {
		p.MmapSizeMiB = d.MmapSizeMiB
	}
	if p.BusyTimeout == 0 {
		p.BusyTimeout = d.BusyTimeout
	}
	if p.WALAutocheckpoint == 0 {
		p.WALAutocheckpoint = d.WALAutocheckpoint
	}
	return p
}

// Validate rejects values outside the bounds above. It validates the value
// as given, so call it on the operator's input before WithDefaults hides a
// negative or out-of-range number.
func (p Pragmas) Validate() error {
	bad := func(name string, got any, want string) error {
		return fmt.Errorf("%w: %s is %v, want %s", ErrInvalidPragma, name, got, want)
	}
	switch {
	case p.CacheSizeKiB < 0 || p.CacheSizeKiB > MaxCacheSizeKiB:
		return bad("cache size (KiB)", p.CacheSizeKiB, fmt.Sprintf("0 (default) to %d", MaxCacheSizeKiB))
	case p.MmapSizeMiB < -1 || p.MmapSizeMiB > MaxMmapSizeMiB:
		return bad("mmap size (MiB)", p.MmapSizeMiB, fmt.Sprintf("-1 (off), 0 (default) or up to %d", MaxMmapSizeMiB))
	case p.BusyTimeout < 0 || p.BusyTimeout > MaxBusyTimeout:
		return bad("busy timeout", p.BusyTimeout, fmt.Sprintf("0 (default) to %s", MaxBusyTimeout))
	case p.BusyTimeout != 0 && p.BusyTimeout < time.Millisecond:
		return bad("busy timeout", p.BusyTimeout, "at least 1ms")
	case p.WALAutocheckpoint < -1 || p.WALAutocheckpoint > MaxWALAutocheckpoint:
		return bad("wal autocheckpoint (pages)", p.WALAutocheckpoint, fmt.Sprintf("-1 (off), 0 (default) or up to %d", MaxWALAutocheckpoint))
	}
	return nil
}

// addPragmas appends the pragmas to a DSN query. readOnly connections never get
// wal_autocheckpoint (or journal_mode and synchronous, set by the caller):
// they need write access, and a read-only handle cannot checkpoint.
func (p Pragmas) addPragmas(q url.Values, readOnly bool) {
	p = p.WithDefaults()
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", p.BusyTimeout.Milliseconds()))
	q.Add("_pragma", fmt.Sprintf("cache_size(-%d)", p.CacheSizeKiB))
	mmap := int64(p.MmapSizeMiB) << 20
	if p.MmapSizeMiB < 0 {
		mmap = 0
	}
	q.Add("_pragma", fmt.Sprintf("mmap_size(%d)", mmap))
	if !readOnly {
		n := p.WALAutocheckpoint
		if n < 0 {
			n = 0
		}
		q.Add("_pragma", fmt.Sprintf("wal_autocheckpoint(%d)", n))
	}
}

// The defaults match SQLite's own. Measurements in docs/sync-benchmark.md and
// docs/query-benchmark.md found no tested setting that beat them, so they are
// kept rather than tuned on noise.
const (
	defaultCacheSizeKiB = 2000
	defaultMmapSizeMiB  = -1
)
