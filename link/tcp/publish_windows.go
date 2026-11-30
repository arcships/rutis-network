//go:build windows

package tcp

import (
	"syscall"
	"unsafe"
)

var moveFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

// Same-volume move with WRITE_THROUGH and without REPLACE_EXISTING.
func publishFile(tmp, path string) error {
	src, err := syscall.UTF16PtrFromString(tmp)
	if err != nil {
		return unavailable
	}
	dst, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return unavailable
	}
	ok, _, cause := moveFileEx.Call(uintptr(unsafe.Pointer(src)), uintptr(unsafe.Pointer(dst)), 8)
	if ok != 0 {
		return nil
	}
	if cause == syscall.ERROR_ALREADY_EXISTS || cause == syscall.ERROR_FILE_EXISTS {
		return denied
	}
	return unavailable
}
