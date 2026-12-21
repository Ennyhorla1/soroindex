//go:build !unix && !windows

package main

import "errors"

// freeBytes has no implementation outside unix (disk_unix.go) and Windows
// (disk_windows.go), for example on plan9 or wasip1. The doctor reports
// that as a failed check with a clear reason rather than pretending the disk
// has space.
func freeBytes(string) (uint64, error) {
	return 0, errors.New("free-space checks are not supported on this platform")
}
