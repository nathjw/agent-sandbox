//go:build !windows

package app

func elevatedToken() bool { return false }
