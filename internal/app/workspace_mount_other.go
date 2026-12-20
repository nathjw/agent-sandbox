//go:build !darwin

package app

import "context"

// Windows SMB drive mappings have their own lifecycle.
func detachWorkspaceMounts(context.Context, *Env, string, string) (func(), error) {
	return func() {}, nil
}
