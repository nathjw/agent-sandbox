package app

// QEMU runs as the current user. Probe checks hardware and tool availability.
func elevatedToken() bool { return true }
