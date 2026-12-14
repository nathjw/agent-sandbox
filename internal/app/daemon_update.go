package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
)

// updateManagedDaemon runs under the same lock as an unattended pass.
func (r *RunFlow) updateManagedDaemon(ctx context.Context, id string, st *state.State, m *harnesses.Manifest, j *daemonJournal, opts HarnessUpdateOptions) (HarnessUpdatePlan, error) {
	plan := HarnessUpdatePlan{Name: orchestrator, Installed: st.HarnessBundles[orchestrator]}
	binding, err := daemonBinding(id, st, m)
	if err != nil {
		return plan, err
	}
	if err := j.bind(binding); err != nil {
		return plan, err
	}
	var deployErr error
	if opts.Resume {
		pending := st.HarnessPending[orchestrator]
		if !j.Claimed || j.Offer == nil || pending.Release == nil || *pending.Release != *j.Offer || pending.Previous != plan.Installed.Current {
			return plan, fmt.Errorf("recovery candidate does not match claimed update")
		}
		// Never switch again if a candidate is already running. The ordinary
		// scheduled pass verifies that candidate in place.
		r.Snap = snapshotFor(ctx, r.Env, st)
		vm := st.VMS.Sandbox.Name
		if running, e := r.Snap.Running(ctx, vm); e != nil || !running {
			return plan, fmt.Errorf("start the original sandbox before recovery")
		}
		sb := &GuestAdapter{VMName: vm, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
		cmd := daemonCommand(checkStoppedDaemonPython, m.Env["AO_DATA_DIR"], plan.Installed.HostID, daemonUnit)
		if code, _, _, e := execQuiet(ctx, sb, guest.PlainAgentArgs(cmd), 15*time.Second); e != nil || code != 0 {
			return plan, fmt.Errorf("cannot verify stopped original installation; use --schedule run to reconcile a running daemon")
		}
		maintenance := *m
		maintenance.PostStart = ""
		_, deployErr = r.loadHarnessLocked(ctx, id, &maintenance, LoadOptions{update: &HarnessUpdateOptions{Resume: true, recovery: true}})
		st, err = r.loadState(id)
		if err != nil {
			return plan, errors.Join(deployErr, err)
		}
		if current, e := daemonBinding(id, st, m); e != nil || current != binding {
			return plan, errors.Join(deployErr, fmt.Errorf("installation changed during recovery"))
		}
	}
	var expected *state.HarnessRelease
	if p := opts.confirmed; p != nil {
		expected = &p.offer.Offer.Release
	}
	plan.Action, err = r.serviceDaemon(ctx, st, m, j, !opts.Resume, expected)
	if updated, e := r.loadState(id); e == nil {
		plan.Installed = updated.HarnessBundles[orchestrator]
	}
	return plan, errors.Join(deployErr, err)
}

const checkStoppedDaemonPython = `import json,subprocess,sys
from pathlib import Path
data,host,unit=sys.argv[1:]
state=subprocess.check_output(["systemctl","show","-p","ActiveState","--value",unit],text=True).strip()
if state not in ("inactive","failed") or json.loads((Path(data)/"mobile/identity.json").read_text())["hostId"]!=host:raise SystemExit(2)`

func (r *RunFlow) serviceDaemon(ctx context.Context, st *state.State, m *harnesses.Manifest, j *daemonJournal, manual bool, expected *state.HarnessRelease) (status string, err error) {
	defer func() {
		j.Status = status
		if err != nil {
			j.Status = "Daemon update failed. Check SSH, host GitHub access and the service. Use --schedule run for diagnostics."
			if j.Transaction != "" {
				j.Status = "Maintenance unresolved. Check daemon restart, receipt and backup before recovery."
			}
		}
		err = errors.Join(err, j.save())
	}()
	vm := st.VMS.Sandbox.Name
	r.Snap = snapshotFor(ctx, r.Env, st)
	running, err := r.Snap.Running(ctx, vm)
	if err != nil {
		return "", err
	}
	if !running {
		if manual {
			return "", fmt.Errorf("sandbox stopped; start it before updating")
		}
		return "Sandbox stopped", nil
	}
	b := st.HarnessBundles[orchestrator]
	sb := &GuestAdapter{VMName: vm, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	if len(sb.Key) == 0 {
		return "", fmt.Errorf("managed SSH key unavailable")
	}
	pending, interrupted := st.HarnessPending[orchestrator]
	if interrupted && (j.Transaction == "" || j.Offer == nil || pending.Release == nil || *pending.Release != *j.Offer) {
		return "", fmt.Errorf("interrupted deployment requires explicit recovery; backup %s", pending.Backup)
	}
	if j.Transaction != "" && j.Claimed && !interrupted && !j.RestartAttempted {
		// A host crash can leave the old unit stopped before backup and the
		// pending receipt. Only start that exact, inactive installation once.
		j.RestartAttempted = true
		if err := j.save(); err != nil {
			return "", err
		}
		cmd := daemonCommand(restartOriginalPython, m.Env["AO_DATA_DIR"], b.HostID, m.Bundle.Root, b.Current, b.ExecutableSHA256, daemonUnit)
		if code, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("daemon-recover", cmd), 90*time.Second); err != nil || code != 0 {
			return "", fmt.Errorf("cannot confirm or restart original daemon (exit %d): %v", code, err)
		}
	}
	fresh := func() (*state.State, error) {
		current, err := r.loadState(st.ID)
		if err != nil {
			return nil, err
		}
		config, _, err := harnesses.Load(r.Env.StateRoot, orchestrator)
		if err != nil {
			return nil, err
		}
		binding, err := daemonBinding(st.ID, current, config)
		if err != nil || binding != j.Binding || !reflect.DeepEqual(config, m) {
			return nil, fmt.Errorf("daemon installation or host policy changed")
		}
		return current, nil
	}
	c := daemonCoordinator{installed: b, now: time.Now(), j: j, expected: expected}
	c.call = func(ctx context.Context, msg hostMessage) (daemonStatus, error) {
		if msg.Action == "claim" {
			current, err := fresh()
			if err != nil {
				return daemonStatus{}, err
			}
			if !reflect.DeepEqual(current.HarnessBundles[orchestrator], b) {
				return daemonStatus{}, fmt.Errorf("daemon receipt changed")
			}
		}
		return daemonRPC(ctx, sb, m, b, msg)
	}
	c.resolve = func(ctx context.Context, tag string) (*harnesses.Offer, error) {
		source := *m.Release
		if tag != "" {
			source.Policy, source.Tag = "exact", tag
		}
		offer, err := source.Resolve(ctx)
		if err != nil {
			return nil, err
		}
		if c.expected != nil && offer.Release != *c.expected {
			return nil, fmt.Errorf("confirmed daemon offer changed")
		}
		plan, err := selectHarnessUpdate(HarnessUpdatePlan{Name: orchestrator, Installed: b}, offer)
		if err != nil || plan.Action == "current" {
			return nil, err
		}
		return plan.Offer, nil
	}
	c.deploy = func(ctx context.Context, offer *harnesses.Offer, claim func(context.Context, state.HarnessRelease) error) error {
		// Maintenance reuses the existing paired listener. The interactive
		// post-start hook would mint a pairing code and attempt new dispatch.
		maintenance := *m
		maintenance.PostStart = ""
		_, err := r.loadHarnessLocked(ctx, st.ID, &maintenance, LoadOptions{offer: offer, update: &HarnessUpdateOptions{Claim: claim, ExpectedTag: offer.Release.Tag, ExpectedSHA256: offer.Release.SHA256}})
		return err
	}
	c.verify = func(ctx context.Context, s daemonStatus) (string, error) {
		current, err := fresh()
		if err != nil {
			return "", err
		}
		return reconcileDaemonReceipt(current, b, *j.Offer, s, state.NewStore(r.Env.SandboxDir(st.ID)), func(tx *harnessBundleTransaction) error {
			if candidate, pending := current.HarnessPending[orchestrator]; pending {
				if err := verifyRecoveryBackup(ctx, sb, m, candidate); err != nil {
					return err
				}
			}
			return r.verifyRunningHarnessBundle(ctx, sb, m, daemonUnit, tx)
		})
	}
	return c.service(ctx, manual)
}

const restartOriginalPython = `import hashlib,json,subprocess,sys
from pathlib import Path
data,host,root,current,digest,unit=sys.argv[1:]
state=subprocess.check_output(["systemctl","show","-p","ActiveState","--value",unit],text=True).strip()
if state=="active":sys.exit()
if state!="inactive" or json.loads((Path(data)/"mobile/identity.json").read_text())["hostId"]!=host:raise SystemExit(2)
if (Path(root)/"current").resolve(strict=True)!=Path(current):raise SystemExit(3)
with (Path(current)/"resources/daemon/ao").open("rb") as f:
 if hashlib.file_digest(f,"sha256").hexdigest()!=digest:raise SystemExit(4)
subprocess.run(["systemctl","start",unit],check=True)`

func reconcileDaemonReceipt(current *state.State, b state.HarnessBundle, offer state.HarnessRelease, s daemonStatus, store *state.Store, verify func(*harnessBundleTransaction) error) (string, error) {
	installed := current.HarnessBundles[orchestrator]
	candidate, pending := current.HarnessPending[orchestrator]
	if pending {
		if candidate.Release == nil || *candidate.Release != offer || candidate.Previous != installed.Current || candidate.Backup == "" {
			return "", fmt.Errorf("unrecognized pending deployment")
		}
		// A crash can leave the original running after a compatible restore
		// but before its pending receipt is cleared. Verify that installation
		// against this attempt's backup without replacing its own history.
		if s.Phase == "switching" && s.InstalledTag == installed.Release.Tag {
			if installed.Compatibility == "" || installed.Compatibility != candidate.Compatibility ||
				candidate.Compatibility != offer.Schema || installed.Compatibility != installed.Release.Schema ||
				installed.ExecutableSHA256 == "" || candidate.PreviousExecutableSHA256 != installed.ExecutableSHA256 {
				return "", fmt.Errorf("cannot verify storage-compatible rollback")
			}
			restored := installed
			restored.Backup = candidate.Backup
			if err := verify(&harnessBundleTransaction{Original: b, Receipt: restored, Changed: true}); err != nil {
				return "", err
			}
			delete(current.HarnessPending, orchestrator)
			return "rolled-back", store.SaveHarness(current)
		}
		installed = candidate
	}
	ready := *installed.Release == offer
	tx := &harnessBundleTransaction{Original: b, Receipt: installed, Changed: ready}
	if err := verify(tx); err != nil {
		return "", err
	}
	if pending {
		current.HarnessBundles[orchestrator] = tx.Receipt
		delete(current.HarnessPending, orchestrator)
		if err := store.SaveHarness(current); err != nil {
			return "", err
		}
	}
	if ready {
		return "ready", nil
	}
	if s.Phase == "switching" {
		return "interrupted", nil
	}
	return "rolled-back", nil
}
