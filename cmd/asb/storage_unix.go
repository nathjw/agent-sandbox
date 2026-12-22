//go:build !windows

package main

import (
	"asb/internal/contract"
	"golang.org/x/sys/unix"
)

func allocatedBytes(path string) *int64 {
	var stat unix.Stat_t
	if unix.Stat(path, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil
	}
	// st_blocks counts 512-byte units even on filesystems with larger blocks.
	n := stat.Blocks * 512
	return &n
}

func hostStorage(path string) *contract.StorageUsage {
	var fs unix.Statfs_t
	if unix.Statfs(path, &fs) != nil || fs.Blocks == 0 {
		return nil
	}
	size := int64(fs.Bsize)
	return &contract.StorageUsage{
		Total:     int64(fs.Blocks) * size,
		Used:      int64(fs.Blocks-fs.Bfree) * size,
		Available: int64(fs.Bavail) * size,
	}
}
