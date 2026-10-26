// Base-image currency: the cached upstream observation (refreshed at most once
// a day on `asb run`) and the advisory that tells the operator a newer Ubuntu
// image is published but the templates have not been rebuilt onto it.
package app

import (
	"context"
	"fmt"
	"time"

	"asb/internal/state"
	"asb/internal/vmfactory"
)

const (
	// baseImageCheckAge is the once-per-day cadence of the upstream check.
	baseImageCheckAge = 24 * time.Hour
	// baseImageCheckTimeout bounds the probe so a run never waits on the image
	// server (offline host, blocked DNS, slow link).
	baseImageCheckTimeout = 5 * time.Second
)

// CheckBaseImageUpdate refreshes the cached upstream base-image digest when the
// last successful check is older than a day. Best-effort: a failure is logged
// and leaves CheckedAt untouched, so the next run retries; it never fails the
// run and never blocks longer than baseImageCheckTimeout.
func CheckBaseImageUpdate(ctx context.Context, env *Env) {
	store := state.NewBuildInfoStore(env.StateRoot)
	bi, err := store.Load()
	if err != nil {
		Logf("base image check: %v", err)
		return
	}
	if !bi.RemoteCheckDue(baseImageCheckAge) {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, baseImageCheckTimeout)
	defer cancel()
	sha, err := vmfactory.FetchRemoteBaseSHA256(cctx)
	if err != nil {
		Logf("base image check skipped: %v", err)
		return
	}
	if bi.Remote == nil {
		bi.Remote = &state.RemoteImageInfo{}
	}
	bi.Remote.SHA256 = sha
	bi.Remote.CheckedAt = time.Now().UTC()
	if err := store.Save(bi); err != nil {
		Logf("base image check: save: %v", err)
	}
}

// BaseImageAdvisory reports that upstream publishes a base image the templates
// were not built from ("" when there is nothing to say). It reads the cached
// observation only — no network, no provider spawn — so it is safe on every
// start. id names the sandbox in the recreate hint.
func BaseImageAdvisory(env *Env, id string) string {
	bi, err := state.NewBuildInfoStore(env.StateRoot).Load()
	if err != nil || !bi.BaseImageStale() {
		return ""
	}
	entry := bi.Get(state.ImageKeySandbox)
	return fmt.Sprintf(
		"a newer Ubuntu base image is available (upstream %s, templates built from %s) — run 'asb build' to fetch it, then recreate the sandbox ('asb delete %s' + 'asb new %s') to run on it; existing sandboxes keep working on the old base",
		shortSHA(bi.Remote.SHA256), shortSHA(entry.BaseImageHash), id, id)
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
