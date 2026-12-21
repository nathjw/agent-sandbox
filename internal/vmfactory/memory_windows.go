package vmfactory

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func hostMemoryBytes() uint64 {
	// MEMORYSTATUSEX reports physical RAM available to the OS, including
	// memory already in use. The six remaining DWORDLONG fields are unused.
	var status struct {
		length    uint32
		load      uint32
		totalPhys uint64
		_         [6]uint64
	}
	status.length = uint32(unsafe.Sizeof(status))
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); ok == 0 {
		return 0
	}
	return status.totalPhys
}
