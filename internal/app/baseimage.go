// Base-image currency: the cached upstream observation per distro (refreshed at
// most once a day on `asb run`) and the advisory that tells the operator a newer
// image is published but the templates have not been rebuilt onto it.
package app

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"asb/internal/distro"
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

// CheckBaseImageUpdate refreshes the cached upstream digest of one distro when
// its last successful check is older than a day. Best-effort: a failure is
// logged and leaves CheckedAt untouched, so the next run retries; it never
// fails the run and never blocks longer than baseImageCheckTimeout.
func CheckBaseImageUpdate(ctx context.Context, env *Env, distroID string) {
	checkBaseImageUpdate(ctx, env, distroID, GuestArch())
}

func checkBaseImageUpdate(ctx context.Context, env *Env, distroID, arch string) {
	d, err := distro.Get(distroID)
	if err != nil {
		Logf("base image check: %v", err)
		return
	}
	d, err = distro.ImageForArch(d, arch)
	if err != nil {
		return
	}
	store := state.NewBuildInfoStore(env.StateRoot)
	bi, err := store.Load()
	if err != nil {
		Logf("base image check: %v", err)
		return
	}
	if !bi.RemoteCheckDue(d.ID, baseImageCheckAge) {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, baseImageCheckTimeout)
	defer cancel()
	sha, _, err := vmfactory.FetchRemoteBase(cctx, d)
	if err != nil {
		Logf("base image check (%s) skipped: %v", d.ID, err)
		return
	}
	if bi.Remote == nil {
		bi.Remote = map[string]*state.RemoteImageInfo{}
	}
	bi.Remote[d.ID] = &state.RemoteImageInfo{SHA256: sha, CheckedAt: time.Now().UTC()}
	if err := store.Save(bi); err != nil {
		Logf("base image check: save: %v", err)
	}
}

// BaseImageAdvisory reports that upstream publishes a base image the templates
// for this sandbox's distro were not built from ("" when there is nothing to
// say). It reads the cached observation only — no network, no provider spawn —
// so it is safe on every start.
func BaseImageAdvisory(env *Env, id, distroID string) string {
	bi, err := state.NewBuildInfoStore(env.StateRoot).Load()
	if err != nil || !bi.BaseImageStale(distroID) {
		return ""
	}
	entry := bi.Get(state.SandboxImageKeyFor(distroID))
	remote := bi.Remote[distroID]
	d, derr := distro.Get(distroID)
	label := distroID
	if derr == nil {
		label = d.Name
	}
	return fmt.Sprintf(
		"a newer %s base image is available (upstream %s, templates built from %s) — run 'asb build' to fetch it, then recreate the sandbox ('asb delete %s' + 'asb new %s') to run on it; existing sandboxes keep working on the old base",
		label, shortSHA(remote.SHA256), shortSHA(entry.BaseImageHash), id, id)
}

// sandboxDistroID is the distro a sandbox runs. Records written before distro
// selection existed carry no value and are Ubuntu (every template built before
// the feature was an Ubuntu one) — the profile requirement only governs new
// creates, so an old sandbox keeps working.
func sandboxDistroID(st *state.State) string {
	if st != nil && st.Config.Distro != "" {
		return st.Config.Distro
	}
	return distro.UbuntuID
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// GuestArch selects the native guest architecture for the supported host.
func GuestArch() string {
	if runtime.GOOS == "darwin" {
		return "arm64"
	}
	return "amd64"
}
