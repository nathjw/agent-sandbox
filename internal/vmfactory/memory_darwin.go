package vmfactory

import "golang.org/x/sys/unix"

func hostMemoryBytes() uint64 {
	total, _ := unix.SysctlUint64("hw.memsize")
	return total
}
