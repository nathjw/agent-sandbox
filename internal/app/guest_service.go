package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/updateschedule"
)

const orchestrator = "orchestrator"

// Under harness.lock, retire only the old scheduler for this sandbox. An
// interrupted switch must still be reconciled with the installer that began it.
func (r *RunFlow) retireDaemonSchedule(ctx context.Context, id string) error {
	path := filepath.Join(r.Env.SandboxDir(id), "orchestrator-updates.json")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var old struct {
		Registered  bool
		Transaction string
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		return err
	}
	if old.Transaction != "" {
		return fmt.Errorf("resolve the outstanding daemon switch with the previous ASB version before migration")
	}
	if old.Registered {
		task, err := updateschedule.New(r.Env.StateRoot, id)
		if err != nil {
			return err
		}
		if err := task.Remove(ctx); err != nil {
			return fmt.Errorf("remove legacy Orchestrator task: %w", err)
		}
	}
	return os.Remove(path)
}

func (r *RunFlow) removeDaemonSchedule(ctx context.Context, id string) error {
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return r.retireDaemonSchedule(ctx, id)
}

func homeService(m *harnesses.Manifest) string { return m.Home + "/ao-host.service" }

func useGuestService(old state.HarnessBundle, opts LoadOptions) bool {
	return !opts.resume && opts.BundlePath == "" && !opts.Rollback && (old.Current == "" || old.Release != nil)
}

// The unit and the selected release live on the persistent workspace disk.
// A new VM only needs to link that unit. Reopening an active service must
// never restart it or install a host-selected version.
func guestServiceStart(m *harnesses.Manifest) string {
	return `set -euo pipefail
export XDG_RUNTIME_DIR=/run/user/$(id -u)
unit=` + guest.POSIXSingleQuote(homeService(m)) + `
if [ ! -f "$unit" ]; then
  ` + m.Install + `
else
  python3 -I ` + guest.POSIXSingleQuote(m.Home+"/current/resources/install/install-daemon.py") + ` --restore-sandbox
fi`
}

func guestServiceError(step string, code int, stderr string, err error) error {
	if err != nil {
		return fmt.Errorf("%s (exit %d): %w %s", step, code, err, strings.TrimSpace(stderr))
	}
	return fmt.Errorf("%s (exit %d): %s", step, code, strings.TrimSpace(stderr))
}

func (r *RunFlow) openGuestService(ctx context.Context, sb *GuestAdapter, st *state.State, m *harnesses.Manifest, urlRe, credRe *regexp.Regexp, preferred int) (LoadResult, error) {
	r.stepTimed("harness", "opening guest-managed Orchestrator")
	setup := `set -e
loginctl enable-linger agent
systemctl start "user@$(id -u agent).service"
if [ -f /etc/systemd/system/asb-harness-orchestrator.service ]; then
 if systemctl is-active --quiet asb-harness-orchestrator.service; then echo legacy-active; fi
 systemctl disable --now asb-harness-orchestrator.service
fi`
	code, previous, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("guest-service", setup), time.Minute)
	if err != nil || code != 0 {
		return LoadResult{}, guestServiceError("prepare guest user service", code, stderr, err)
	}
	if code, _, stderr, err := execQuiet(ctx, sb, guest.DirectAgentArgs(guestServiceStart(m)), 15*time.Minute); err != nil || code != 0 {
		failure := guestServiceError("open ao-host.service", code, stderr, err)
		// If the bootstrap failed before publishing anything (e.g. no
		// GitHub access), leave a previously running service available.
		// A lost SSH response does not establish that the bootstrap exited.
		if err == nil && strings.TrimSpace(previous) == "legacy-active" {
			recover := `set -e
cd /data/.config/harness/orchestrator
if [ ! -e update-status.json ] && [ ! -e current ] && [ ! -e ao-host.service ]; then
 systemctl start asb-harness-orchestrator.service
fi`
			if exit, _, _, e := sb.execRoot(ctx, guest.RootBashScriptInvocation("guest-recover", recover), time.Minute); e != nil || exit != 0 {
				return LoadResult{}, fmt.Errorf("%w; legacy service recovery failed (exit %d): %v", failure, exit, e)
			}
		}
		return LoadResult{}, failure
	}
	// Pair only on explicit harness launches. Never log connection credentials.
	code, out, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(m.PostStart), time.Minute)
	if err != nil || code != 0 || credRe == nil || extractHarnessCredential(out, credRe) == "" {
		return LoadResult{}, fmt.Errorf("guest service pairing failed (exit %d): %v", code, err)
	}
	if st.Harnesses == nil {
		st.Harnesses = map[string]string{}
	}
	st.Harnesses[m.Name] = st.VMS.Sandbox.Name
	delete(st.HarnessBundles, m.Name)
	if err := state.NewStore(r.Env.SandboxDir(st.ID)).SaveHarness(st); err != nil {
		return LoadResult{}, err
	}
	return r.harnessConnection(m, out, "guest service", urlRe, credRe, preferred)
}
