//go:build windows

package app

import (
	"golang.org/x/sys/windows"
)

// elevatedToken: OpenProcessToken + TokenElevation (§cli elevation check).
func elevatedToken() bool {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}
