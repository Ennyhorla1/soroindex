//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// kernel32 is a KnownDLL, so Windows always loads it from the system
// directory, never from the working directory.
var procGetDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// freeBytes reports the space available to the calling user on the volume
// holding path. GetDiskFreeSpaceEx's first output honors per-user disk
// quotas, the Windows counterpart of statfs's Bavail on unix: the number a
// new transaction can actually use, which is what matters before a sync.
// path may be any directory on the volume, including a UNC share.
func freeBytes(path string) (uint64, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("free space for %s: %w", path, err)
	}
	var availableToCaller uint64
	ok, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),                  // #nosec G103 -- documented Win32 call, pointer valid for its duration
		uintptr(unsafe.Pointer(&availableToCaller)), // #nosec G103 -- as above
		0, // total bytes: not needed
		0, // total free bytes: includes space beyond the user's quota
	)
	if ok == 0 {
		return 0, fmt.Errorf("GetDiskFreeSpaceEx %s: %w", path, callErr)
	}
	return availableToCaller, nil
}
