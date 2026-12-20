// Package firstrun initializes host state and invocation logs.
package firstrun

import (
	"os"
	"path/filepath"
	"runtime"

	"asb/internal/secrets"
)

// Ensure creates the host key and empty directories. Only config sync
// populates the configuration trees.
func Ensure(stateRoot string) error {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if _, err := secrets.EnsureAgeKey(stateRoot); err != nil {
			return err
		}
	}
	for _, d := range []string{"profiles", "agents", "harnesses", "logs"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			return err
		}
	}
	return nil
}
