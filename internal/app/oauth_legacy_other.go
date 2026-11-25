//go:build !linux && !windows

package app

import (
	"context"
	"fmt"
)

func stopLegacyOAuthWorker(context.Context, *Env, OAuthWorkerStatus) error {
	return fmt.Errorf("legacy OAuth worker replacement requires a Linux or Windows host")
}
