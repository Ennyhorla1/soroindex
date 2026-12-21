package main

import (
	"path/filepath"
	"runtime"
	"testing"
)

// freeBytesSupported is where the doctor's disk check can measure free
// space: statfs on unix (disk_unix.go, the GOOS list of Go's "unix" build
// constraint), GetDiskFreeSpaceEx on Windows (disk_windows.go). Elsewhere
// disk_other.go reports it as unsupported.
func freeBytesSupported() bool {
	switch runtime.GOOS {
	case "windows", "aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "linux", "netbsd", "openbsd", "solaris":
		return true
	}
	return false
}

func TestFreeBytes(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "existing directory reports free space", path: dir},
		{name: "missing path is an error, not zero free space", path: filepath.Join(dir, "does-not-exist", "x"), wantErr: true},
		{name: "path with a NUL byte is an error", path: dir + "\x00x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := freeBytes(tt.path)
			if !freeBytesSupported() {
				// disk_other.go: every call fails, so the doctor reports
				// the check as failed instead of assuming space is free.
				if err == nil {
					t.Fatalf("freeBytes(%q) = %d on %s, want the unsupported-platform error", tt.path, got, runtime.GOOS)
				}
				return
			}
			if tt.wantErr {
				if err == nil {
					t.Fatalf("freeBytes(%q) = %d, want an error", tt.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("freeBytes(%q): %v", tt.path, err)
			}
			// A CI runner or a laptop always has some space free; zero here
			// would mean the call returned without filling the result in.
			if got == 0 {
				t.Errorf("freeBytes(%q) = 0, want the volume's free space", tt.path)
			}
		})
	}
}
