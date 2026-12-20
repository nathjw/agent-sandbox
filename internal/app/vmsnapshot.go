// Hot-path VM snapshot cache: ONE VM-runtime query per
// verb entry, shared by every dialer in the invocation.
package app

import (
	"context"
	"sync"
	"time"

	"asb/internal/state"
	"asb/internal/virt"
)

// VMSnapshot is the invocation-scoped VM facts cache. Hot paths (run, shell,
// exec, sync, stop) dial guests repeatedly; a per-dial re-resolve would cost
// its own pwsh spawn (≈3 s) per mgmt-IP lookup plus separate state-check
// spawns. A snapshot takes ONE pwsh spawn for BOTH VMs
// (state + IP together) and serves every later lookup from memory for the
// rest of the invocation. Complexity stays where it belongs (create — whose
// VMs do not exist until mid-pipeline — keeps the live resolver).
//
// Freshness: the cache is per-INVOCATION, not global — each CLI command
// builds a fresh snapshot at its entry, so a cold start within the same verb
// re-snapshots only when the flow needs post-start facts (the resolver falls
// back to a live query for an IP the snapshot lacks: a stopped VM reports no
// adapter IP until it boots, so a start-then-dial flow must re-resolve; that
// fallback costs one spawn exactly when it is genuinely needed).
type VMSnapshot struct {
	svc    virt.Provider
	mu     sync.RWMutex
	byName map[string]virt.VMInfo
}

// NewVMSnapshot queries state+IP for the given VM names in ONE provider
// spawn.
// A failed snapshot is not fatal — the cache starts empty and every lookup
// falls back to a live query (degraded to the old behavior, never worse).
func NewVMSnapshot(ctx context.Context, svc virt.Provider, names ...string) *VMSnapshot {
	s := &VMSnapshot{svc: svc, byName: map[string]virt.VMInfo{}}
	if info, err := svc.SnapshotVMs(ctx, names); err == nil {
		return snapshotFromFacts(svc, info)
	} else {
		Logf("vm-snapshot failed (falling back to per-call resolution): %v", err)
	}
	return s
}

// snapshotFromFacts reuses a batch query for subsequent management SSH dials.
func snapshotFromFacts(svc virt.Provider, facts map[string]virt.VMInfo) *VMSnapshot {
	byName := make(map[string]virt.VMInfo, len(facts))
	for name, info := range facts {
		// Running guests without an IP remain queryable while they boot.
		if info.IP == "" && info.State != virt.StateRunning {
			info.IPChecked = true
		}
		byName[name] = info
	}
	return &VMSnapshot{svc: svc, byName: byName}
}

// State returns the VM's state (live query on a cache miss; the miss result
// — including not-found — is cached so a repeated lookup costs one spawn
// total, not one per dial).
func (s *VMSnapshot) State(ctx context.Context, name string) (virt.VMState, error) {
	s.mu.RLock()
	info, ok := s.byName[name]
	s.mu.RUnlock()
	if ok && info.Found {
		return info.State, nil
	}
	st, err := s.svc.GetVMState(ctx, name)
	if err != nil {
		// cache the not-found/unresolvable verdict (negative caching): every
		// later lookup in this invocation short-circuits without a spawn
		s.mu.Lock()
		s.byName[name] = virt.VMInfo{Found: false}
		s.mu.Unlock()
		return "", err
	}
	s.mu.Lock()
	entry := s.byName[name]
	entry.Found = true
	entry.State = st
	s.byName[name] = entry
	s.mu.Unlock()
	return st, nil
}

// IP returns the VM's mgmt IPv4 (cache hit = no spawn; miss = live query,
// which also refreshes the cache so a post-start dial sequence pays once).
// A MISSED ip (query succeeded but the adapter reports none - e.g. a stopped
// VM, or a dead guest KVP daemon) is negative-cached for the invocation too:
// a stopped/offline VM will not start reporting mid-verb, and without this
// every GuestAdapter.connect retry would re-spawn the query (a status on a
// stopped gateway would burn ~21 pwsh spawns before rendering).
func (s *VMSnapshot) IP(ctx context.Context, name string) (string, error) {
	s.mu.RLock()
	info, ok := s.byName[name]
	s.mu.RUnlock()
	if ok {
		if info.IP != "" {
			return virt.SSHAddress(s.svc, name, info.IP)
		}
		if info.IPChecked {
			return "", errNoCachedIP(name)
		}
	}
	ip, err := s.svc.GetVMIP(ctx, name)
	if err != nil {
		// query-level failure (runner/pwsh): NOT negative-cached - a
		// transient runner failure should retry on the next lookup
		return "", err
	}
	// Empty IP on a live query: negative-cache only when the LIVE-QUERIED
	// state is confirmed non-Running (same rule as the batch snapshot above).
	// The verdict is taken BEFORE the entry is written — see
	// noteEmptyIPVerdict.
	if ip == "" {
		s.noteEmptyIPVerdict(ctx, name)
		return "", errNoCachedIP(name)
	}
	s.mu.Lock()
	entry := s.byName[name]
	entry.Found = true
	entry.IP = ip
	s.byName[name] = entry
	s.mu.Unlock()
	return virt.SSHAddress(s.svc, name, ip)
}

// noteEmptyIPVerdict records the negative-cache verdict for a live-queried
// EMPTY IP (query succeeded, adapter reported none): IPChecked is set ONLY
// when the fresh state (State() live-queries and caches) is confirmed
// non-Running. A Running VM with no IP yet is booting/KVP-lagging and must
// stay re-queryable (the start-then-dial contract); a FAILED state
// query also stays re-queryable (transient runner failure — same policy as
// the IP query itself). The verdict runs BEFORE the entry is written:
// State() returns the cached state whenever Found is set, so writing
// Found:true (zero State on the miss path) first would make the verdict's
// own state query cache-hit "" and negative-cache a booting VM — the exact
// bug this path exists to prevent.
func (s *VMSnapshot) noteEmptyIPVerdict(ctx context.Context, name string) {
	cacheable := s.emptyIPNegativeCacheable(ctx, name) // live-queries + caches state
	s.mu.Lock()
	entry := s.byName[name]
	entry.Found = true
	entry.IP = ""
	entry.IPChecked = cacheable
	s.byName[name] = entry
	s.mu.Unlock()
}

// emptyIPNegativeCacheable live-queries the VM state and reports whether an
// empty-IP result may be negative-cached: only a confirmed non-Running VM.
func (s *VMSnapshot) emptyIPNegativeCacheable(ctx context.Context, name string) bool {
	st, err := s.State(ctx, name)
	return err == nil && st != virt.StateRunning
}

// Exists reports VM presence (cache hit; miss = live probe).
func (s *VMSnapshot) Exists(ctx context.Context, name string) (bool, error) {
	s.mu.RLock()
	info, ok := s.byName[name]
	s.mu.RUnlock()
	if ok {
		return info.Found, nil
	}
	return s.svc.VMExists(ctx, name)
}

// Running reports the VM's Running state (cache-backed).
func (s *VMSnapshot) Running(ctx context.Context, name string) (bool, error) {
	st, err := s.State(ctx, name)
	if err != nil {
		return false, err
	}
	return st == virt.StateRunning, nil
}

// Invalidate drops the cached facts for one VM (call after a state-changing
// action — start/stop — so the next lookup re-queries live).
func (s *VMSnapshot) Invalidate(name string) {
	s.mu.Lock()
	delete(s.byName, name)
	s.mu.Unlock()
}

// ResolveIP returns the ResolveIP func for GuestAdapter wiring — cache-backed
// with a live-query miss path (the same contract the per-call resolver had).
func (s *VMSnapshot) ResolveIP() func(string) (string, error) {
	return func(vm string) (string, error) { return s.IP(context.Background(), vm) }
}

// VMSSHTargetWith resolves the SSH dial target through the snapshot (cache
// hit = zero spawns). NO fallback to the state IP when the snapshot/live KVP
// query fails: the state-recorded IP is the PRIVNET address (10.42.N.10,
// host-unroutable) — dial-by-timeout would hide a dead guest KVP
// daemon behind a ~75 s silent hang. The
// stateIP parameter is retained for call-shape compatibility and deliberately
// unused.
func VMSSHTargetWith(snap *VMSnapshot, env *Env, vmName, stateIP string) (string, error) {
	_ = stateIP // no privnet fallback — see the doc comment
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ip, err := snap.IP(ctx, vmName)
	if err == nil && ip != "" {
		return ip, nil
	}
	return "", errNoMgmtIP(vmName, err)
}

// snapshotFor builds the invocation snapshot for a sandbox pair from its
// state record (hot paths only; create is exempt — it keeps the live
// resolver because its VMs do not exist until mid-pipeline).
func snapshotFor(ctx context.Context, env *Env, st *state.State) *VMSnapshot {
	return NewVMSnapshot(ctx, env.VMRuntime(), st.VMS.Sandbox.Name, st.VMS.Gateway.Name)
}

// ensureSnapshot returns snap, or a one-VM snapshot for the sandbox when nil
// (callers outside the run flow — e.g. the launch verb — pay one spawn, not
// a per-call Get-VMNetworkAdapter query).
func ensureSnapshot(env *Env, st *state.State, snap *VMSnapshot) *VMSnapshot {
	if snap != nil {
		return snap
	}
	return NewVMSnapshot(context.Background(), env.VMRuntime(), st.VMS.Sandbox.Name)
}

func errNoMgmtIP(vm string, cause error) error {
	return &mgmtIPError{vm: vm, cause: cause}
}

// errNoCachedIP is the negative-cache verdict (query already ran this
// invocation; the adapter reported no IP).
func errNoCachedIP(vm string) error {
	return &mgmtIPError{vm: vm}
}

type mgmtIPError struct {
	vm    string
	cause error
}

func (e *mgmtIPError) Error() string {
	if e.cause != nil {
		return "no mgmt IP for " + e.vm + " (provider query failed: " + e.cause.Error() + "). The guest agent is the management-IP source — check it is running in the VM (windows: 'Key-Value Pair Exchange: No Contact' in `hv vm show` means the KVP daemon is dead; a stop/start does NOT revive it — the unit has no Restart=). Boot the VM cold (state Off → start) or repair the agent in-guest."
	}
	return "no mgmt IP for " + e.vm
}
