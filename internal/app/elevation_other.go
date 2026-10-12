//go:build !windows && !linux

package app

func elevatedToken() bool { return false }
