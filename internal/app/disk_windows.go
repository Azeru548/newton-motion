//go:build windows

package app

import (
	"syscall"
	"unsafe"
)

// freeBytes reports free space for the volume that holds path. Go's standard
// library has no portable statfs, and CGO is not allowed in the product build,
// so Windows is served by kernel32 through syscall — still stdlib, still
// CGO-free.
var (
	modkernel32          = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpace = modkernel32.NewProc("GetDiskFreeSpaceExW")
)

func freeBytes(path string) (int64, error) {
	pointer, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var availableToCaller, total, free uint64
	ok, _, callErr := procGetDiskFreeSpace.Call(
		uintptr(unsafe.Pointer(pointer)),
		uintptr(unsafe.Pointer(&availableToCaller)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&free)),
	)
	if ok == 0 {
		return 0, callErr
	}
	return int64(availableToCaller), nil
}
