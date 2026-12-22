package main

import (
	"unsafe"

	"asb/internal/contract"
	"golang.org/x/sys/windows"
)

// GetCompressedFileSizeW also accounts for sparse ranges in an open VHDX.
var compressedSize = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCompressedFileSizeW")

func allocatedBytes(path string) *int64 {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil
	}
	var high uint32
	low, _, err := compressedSize.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&high)))
	if uint32(low) == 0xffffffff && err != windows.ERROR_SUCCESS {
		return nil
	}
	n := int64(high)<<32 | int64(uint32(low))
	return &n
}

func hostStorage(path string) *contract.StorageUsage {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil
	}
	var total, available uint64
	if windows.GetDiskFreeSpaceEx(name, &available, &total, nil) != nil || total == 0 {
		return nil
	}
	return &contract.StorageUsage{Total: int64(total), Used: int64(total - available), Available: int64(available)}
}
