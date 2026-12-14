package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"asb/internal/harnesses"
	"asb/internal/state"
	"golang.org/x/mod/semver"
)

// HarnessUpdatePlan is a host-only snapshot. Activation always plans again
// under the deployment lock. Coordinators can bind it to a frozen offer.
type HarnessUpdatePlan struct {
	Name      string
	Installed state.HarnessBundle
	Offer     *harnesses.Offer
	Action    string
}

func (p HarnessUpdatePlan) String() string {
	current := "not installed"
	if p.Installed.Current != "" {
		current = "pinned local bundle"
	}
	if p.Installed.Release != nil {
		current = p.Installed.Release.Tag
	}
	if p.Offer != nil {
		return fmt.Sprintf("%s: %s → %s (%s)", p.Name, current, p.Offer.Release.Tag, p.Action)
	}
	return fmt.Sprintf("%s: %s (%s)", p.Name, current, p.Action)
}

type HarnessUpdateOptions struct {
	confirmed                   *SoftwarePlan
	recovery                    bool
	Stable                      bool
	Resume                      bool
	ExpectedTag, ExpectedSHA256 string
	// Claim runs once after staging, under the deployment lock, immediately
	// before stopping the service. A deferred or uncertain claim must fail.
	Claim func(context.Context, state.HarnessRelease) error
}

func planHarnessUpdate(ctx context.Context, st *state.State, m *harnesses.Manifest, opts HarnessUpdateOptions) (HarnessUpdatePlan, error) {
	installed := st.HarnessBundles[m.Name]
	plan := HarnessUpdatePlan{Name: m.Name, Installed: installed}
	if m.Release == nil {
		return plan, fmt.Errorf("harness %q has no release source", m.Name)
	}
	if opts.Claim != nil || opts.ExpectedTag != "" || opts.ExpectedSHA256 != "" {
		if opts.Claim == nil || opts.ExpectedTag == "" || opts.ExpectedSHA256 == "" || opts.Resume || opts.Stable || m.Release.Policy != "stable" || semver.Prerelease(opts.ExpectedTag) != "" || installed.Release == nil {
			return plan, fmt.Errorf("idle updates require an installed stable policy, exact stable offer, digest and claim")
		}
	}
	if pending, ok := st.HarnessPending[m.Name]; ok {
		plan.Action = "recovery required: use --resume; backup " + pending.Backup
		if opts.Resume {
			return plan, nil
		}
		return plan, fmt.Errorf("%s", plan)
	}
	if opts.Resume {
		return plan, fmt.Errorf("no interrupted deployment for %s", m.Name)
	}
	source := *m.Release
	if installed.Current != "" && installed.Release == nil && !opts.Stable {
		plan.Action = "use --stable to switch to releases"
		return plan, nil
	}
	if opts.Stable {
		source.Policy = "stable"
		source.Tag = ""
	}
	if opts.ExpectedTag != "" {
		source.Policy = "exact"
		source.Tag = opts.ExpectedTag
	}
	offer, err := source.Resolve(ctx)
	if err != nil {
		return plan, err
	}
	if opts.ExpectedSHA256 != "" && opts.ExpectedSHA256 != offer.Release.SHA256 {
		return plan, fmt.Errorf("daemon offer changed")
	}
	return selectHarnessDeployment(st, m, offer)
}

func selectHarnessDeployment(st *state.State, m *harnesses.Manifest, offer *harnesses.Offer) (HarnessUpdatePlan, error) {
	plan, err := selectHarnessUpdate(HarnessUpdatePlan{Name: m.Name, Installed: st.HarnessBundles[m.Name]}, offer)
	if err == nil && plan.Action == "current" {
		switch {
		case st.VMS != nil && st.Harnesses[m.Name] != st.VMS.Sandbox.Name:
			plan.Action = "reinstall"
		case m.HostSchedule && plan.Installed.UpdateMode != desiredDaemonMode(m, plan.Installed):
			plan.Action = "reconfigure"
		}
	}
	return plan, err
}

func selectHarnessUpdate(plan HarnessUpdatePlan, offer *harnesses.Offer) (HarnessUpdatePlan, error) {
	if err := validatePreviousDigest(plan.Installed, offer.Release.SHA256); err != nil {
		return plan, err
	}
	plan.Offer = offer
	plan.Action = "install"
	if plan.Installed.Current != "" {
		plan.Action = "update"
	}
	if old := plan.Installed.Release; old != nil {
		if old.Repository != offer.Release.Repository || semver.Compare(offer.Release.Tag, old.Tag) < 0 {
			return plan, fmt.Errorf("refusing release repository change or downgrade from %s", old.Tag)
		}
		if old.Tag == offer.Release.Tag {
			if *old != offer.Release {
				return plan, fmt.Errorf("release identity changed for %s", old.Tag)
			}
			plan.Action = "current"
		}
	}
	return plan, nil
}

// CheckHarnessUpdate reads host state and metadata only. No VM or SSH access.
func (r *RunFlow) CheckHarnessUpdate(ctx context.Context, id, name string, stable bool) (HarnessUpdatePlan, error) {
	st, err := r.loadState(id)
	if err != nil {
		return HarnessUpdatePlan{}, err
	}
	m, _, err := harnesses.Load(r.Env.StateRoot, name)
	if err != nil {
		return HarnessUpdatePlan{}, err
	}
	return planHarnessUpdate(ctx, st, m, HarnessUpdateOptions{Stable: stable})
}

func (r *RunFlow) lockHarness(ctx context.Context, id string) (func(), error) {
	return state.AcquireFileLockContext(ctx, filepath.Join(r.Env.SandboxDir(id), "harness.lock"))
}

// UpdateHarness is shared by interactive and idle updates. It never opens
// a tunnel or captures the pairing code.
func (r *RunFlow) UpdateHarness(ctx context.Context, id, name string, opts HarnessUpdateOptions) (HarnessUpdatePlan, error) {
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return HarnessUpdatePlan{}, err
	}
	defer unlock()
	st, err := r.loadState(id)
	if err != nil {
		return HarnessUpdatePlan{}, err
	}
	m, _, err := harnesses.Load(r.Env.StateRoot, name)
	if err != nil {
		return HarnessUpdatePlan{}, err
	}
	if p := opts.confirmed; p != nil {
		if _, err := daemonBinding(id, st, m); err != nil || p.offer == nil || p.offer.Offer == nil || st.VMS.Sandbox.Name != p.vm || !reflect.DeepEqual(m, p.target.Daemon) || !reflect.DeepEqual(st.HarnessBundles[name], p.offer.Installed) {
			return HarnessUpdatePlan{}, fmt.Errorf("confirmed daemon plan changed")
		}
	}
	if name == orchestrator && opts.Claim == nil {
		j, err := r.readJournal(id)
		if err != nil {
			return HarnessUpdatePlan{}, err
		}
		installed := st.HarnessBundles[name]
		// Older release receipts can belong to a live ASB daemon even when
		// they lack mode and identity. Route them through daemonBinding so
		// only a confirmed pin can transition without a managed claim.
		sameVM := st.VMS != nil && st.Harnesses[name] == st.VMS.Sandbox.Name
		stableRelease := m.HostSchedule && installed.Release != nil && m.Release.Policy == "stable"
		confirmedPin := installed.UpdateMode == "pinned" && installed.HostID != ""
		if j.Transaction != "" || (sameVM && stableRelease && !confirmedPin && !opts.Resume) {
			return r.updateManagedDaemon(ctx, id, st, m, j, opts)
		}
	}
	plan, err := planHarnessUpdate(ctx, st, m, opts)
	if err != nil {
		return plan, err
	}
	if !opts.Resume {
		if plan.Offer == nil {
			return plan, fmt.Errorf("%s", plan)
		}
		if plan.Action == "current" {
			return plan, nil
		}
	}
	load := LoadOptions{update: &opts, offer: plan.Offer}
	if plan.Action == "reconfigure" {
		// Keep the installed bytes and rollback history. The ordinary load
		// path rewrites the unit, verifies it and reconciles the user task.
		load.offer = nil
	}
	_, err = r.loadHarnessLocked(ctx, id, m, load)
	if err == nil {
		if opts.Resume {
			plan.Installed = st.HarnessPending[name]
		}
		plan.Action = "ready"
	}
	return plan, err
}

func verifyCachedArchive(filename string, release state.HarnessRelease) error {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, release.Size+1))
	if err != nil {
		return err
	}
	if n != release.Size || fmt.Sprintf("%x", h.Sum(nil)) != release.SHA256 {
		return fmt.Errorf("daemon archive size or SHA-256 mismatch")
	}
	return nil
}

// A verified receipt, not the moving stable tag, selects a recreated VM's
// archive. Missing cache entries may only be replenished with identical bytes.
func releaseArchive(ctx context.Context, root string, source harnesses.ReleaseSource, release state.HarnessRelease, offer *harnesses.Offer) (string, error) {
	if release.Repository != source.Repository || release.Target != source.Target || release.Size <= 0 || release.Size > 1<<30 || len(release.SHA256) != 64 || strings.Trim(release.SHA256, "0123456789abcdef") != "" {
		return "", fmt.Errorf("invalid managed release receipt")
	}
	dir := filepath.Join(root, "harness-bundles")
	filename := filepath.Join(dir, release.SHA256+".tar.gz")
	if err := verifyCachedArchive(filename, release); err == nil {
		return filename, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if offer == nil {
		source.Policy, source.Tag = "exact", release.Tag
		var err error
		offer, err = source.Resolve(ctx)
		if err != nil {
			return "", err
		}
	}
	if offer.Release != release {
		return "", fmt.Errorf("exact release differs from retained receipt")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	err = offer.Download(ctx, f)
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := verifyCachedArchive(f.Name(), release); err != nil {
		return "", err
	}
	if err := os.Rename(f.Name(), filename); err != nil {
		return "", err
	}
	return filename, nil
}
