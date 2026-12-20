//go:build !windows && !linux && !darwin

package app

func elevatedToken() bool { return false }
