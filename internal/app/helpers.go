package app

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/state"
	"asb/internal/virt"
)

// Small host-side helpers shared by the flows.

// loadGuestKey reads the CLI-managed private key (EnsureHostKey already ran).
func loadGuestKey(e *Env) []byte {
	raw, err := os.ReadFile(filepath.Join(e.StateRoot, "ssh", "id_ed25519"))
	if err != nil {
		return nil
	}
	return raw
}

// readCAMaterial loads cert + key PEM from the CA dir.
func readCAMaterial(dir string) (string, string, error) {
	cRaw, err := os.ReadFile(filepath.Join(dir, "asb-ca.crt"))
	if err != nil {
		return "", "", err
	}
	kRaw, err := os.ReadFile(filepath.Join(dir, "asb-ca.key"))
	if err != nil {
		return "", "", err
	}
	return string(cRaw), string(kRaw), nil
}

// loadCAFromDisk parses the CA cert (drift advisories).
func loadCAFromDisk(dir string) (*gateway.CA, error) {
	cRaw, err := os.ReadFile(filepath.Join(dir, "asb-ca.crt"))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(cRaw)
	if block == nil {
		return nil, fmt.Errorf("CA cert not PEM")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return nil, err
	}
	return &gateway.CA{CertDER: block.Bytes, CertPEM: string(cRaw)}, nil
}

// loadGitIdentity reads ~/.asb/git-identity.json.
func loadGitIdentity(stateRoot string) (*state.GitIdentity, error) {
	raw, err := os.ReadFile(filepath.Join(stateRoot, "git-identity.json"))
	if err != nil {
		return nil, err
	}
	var id state.GitIdentity
	if err := json.Unmarshal(raw, &id); err != nil {
		return nil, err
	}
	return &id, nil
}

// saveGitIdentity persists the identity (interactive prompt result).
func saveGitIdentity(stateRoot string, id *state.GitIdentity) error {
	raw, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stateRoot, "git-identity.json"), append(raw, '\n'), 0o600)
}

// resolveHostServices maps the profile services to the state snapshot shape.
func resolveHostServices(p *config.Profile) []state.HostService {
	out := make([]state.HostService, 0, len(p.HostServices))
	for _, s := range p.HostServices {
		out = append(out, state.HostService{Name: s.Name, Port: s.Port})
	}
	return out
}

// sameServices compares resolved vs persisted (order-insensitive on name+port).
func sameServices(a, b []state.HostService) bool {
	if len(a) != len(b) {
		return false
	}
	key := func(s state.HostService) string { return s.Name + ":" + itoa(s.Port) }
	ma := map[string]bool{}
	for _, s := range a {
		ma[key(s)] = true
	}
	for _, s := range b {
		if !ma[key(s)] {
			return false
		}
	}
	return true
}

// directRules flattens config targets into the neutral (ip, port) pairs the
// provider contract carries.
func directRules(targets []config.DirectTarget) []virt.DirectRule {
	out := make([]virt.DirectRule, 0, len(targets))
	for _, t := range targets {
		for _, p := range t.Ports {
			out = append(out, virt.DirectRule{IP: t.IP, Port: p})
		}
	}
	return out
}

// directRulesFromRefs flattens the create pipeline's pairs into the
// provider contract's shape.
func directRulesFromRefs(refs []create.DirectRuleRef) []virt.DirectRule {
	out := make([]virt.DirectRule, 0, len(refs))
	for _, r := range refs {
		out = append(out, virt.DirectRule{IP: r.IP, Port: r.Port})
	}
	return out
}

// directRulesSnapshot maps the profile's direct targets to the persisted
// state shape (the warm-run re-apply baseline; an empty stamp would make
// every first `vm run` see a delta).
func directRulesSnapshot(targets []config.DirectTarget) []state.DirectRule {
	rules := directRules(targets)
	out := make([]state.DirectRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, state.DirectRule{IP: r.IP, Port: r.Port})
	}
	return out
}

// sameDirectRules compares resolved vs persisted (order-insensitive on ip+port).
func sameDirectRules(a, b []state.DirectRule) bool {
	if len(a) != len(b) {
		return false
	}
	key := func(r state.DirectRule) string { return r.IP + ":" + itoa(r.Port) }
	ma := map[string]bool{}
	for _, r := range a {
		ma[key(r)] = true
	}
	for _, r := range b {
		if !ma[key(r)] {
			return false
		}
	}
	return true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// vmfactoryAlias computes template hashes for drift advisories without
// importing guest deps.
type vmfactoryAlias struct{ env *Env }

// sandboxBuildInfoHash reads the SANDBOX content hash from build-info (the
// value `vm build` maintains; the clone-time refresh.templateImageHash stamp
// comes from the same computation). A re-render of the template body is NOT
// usable for this gate: without HostPubkey, Render leaves the pubkey token
// unresolved and errors, and TemplateHashes silently skips the key — read
// the recorded build hash instead.
func sandboxBuildInfoHash(env *Env) (string, error) {
	return sandboxBuildInfoHashFor(env, "")
}

// sandboxBuildInfoHashFor reads one distro's sandbox template hash ("" = the
// Ubuntu key, for records written before distro selection existed).
func sandboxBuildInfoHashFor(env *Env, distroID string) (string, error) {
	bi, err := state.NewBuildInfoStore(env.StateRoot).Load()
	if err != nil {
		return "", err
	}
	entry := bi.Get(state.SandboxImageKeyFor(distroID))
	if entry == nil {
		return "", nil // unbuilt template → advisory stays silent
	}
	return entry.ContentHash, nil
}

func (v *vmfactoryAlias) sandboxHash() (string, error) {
	return sandboxBuildInfoHash(v.env)
}

// sandboxHashFor is the per-distro variant the run advisory uses.
func (v *vmfactoryAlias) sandboxHashFor(distroID string) (string, error) {
	return sandboxBuildInfoHashFor(v.env, distroID)
}

// ProbeGitConfig reads user.name/email from the repo dir's git config.
func ProbeGitConfig(dir string) (name, email string) {
	return probeGit(dir)
}

// LoadGitIdentity / SaveGitIdentity re-exported at package level.
func LoadGitIdentity(stateRoot string) (*state.GitIdentity, error) { return loadGitIdentity(stateRoot) }
func SaveGitIdentity(stateRoot string, id *state.GitIdentity) error {
	return saveGitIdentity(stateRoot, id)
}

// DriftAdvisories surfaces the drift warnings for status/start.
func DriftAdvisories(ctx context.Context, env *Env, st *state.State) []string {
	r := &RunFlow{Env: env, Console: nopConsole()}
	// reuse the drift path via a warn collector
	var out []string
	r.Console = collectorConsole{f: func(format string, args ...any) {
		out = append(out, sprintf(format, args...))
	}}
	r.driftAdvisories(ctx, st)
	return out
}

func nopConsole() ConsoleI { return collectorConsole{f: func(string, ...any) {}} }

type collectorConsole struct{ f func(string, ...any) }

func (c collectorConsole) Step(id, d string)       {}
func (c collectorConsole) Info(f string, a ...any) {}
func (c collectorConsole) Warn(f string, a ...any) { c.f(f, a...) }
func (c collectorConsole) Success(f string, a ...any) {
	c.f(f, a...)
}

func sprintf(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}

// vmSSHTarget resolves the SSH dial target: the provider-reported mgmt
// IPv4 (the provider's DNS-suffix name does not register for seedless
// clones). The mgmt NIC on the Default Switch is the only
// HOST-reachable path — the state-recorded VMRef.IP is the PRIVNET address
// 10.42.N.10, which the host cannot route and which is never a valid dial
// target. A resolution miss therefore ERRORS: a privnet fallback would
// turn a resolution failure into a silent ~75 s connect timeout (the
// privnet address is unroutable from the host). The vmsnapshot.go counterpart
// (VMSSHTargetWith) carries the same contract. The stateIP parameter is
// retained for call-shape compatibility and deliberately unused.
func vmSSHTarget(env *Env, vmName, stateIP string) (string, error) {
	_ = stateIP // no privnet fallback — see the doc comment
	svc := env.VMRuntime()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ip, err := svc.GetVMIP(ctx, vmName)
	if err == nil && ip != "" {
		return ip, nil
	}
	return "", fmt.Errorf("no mgmt IP for %s (provider query failed: %v). The guest agent is the management-IP source — check it is running in the VM (windows: 'Key-Value Pair Exchange: No Contact' in `hv vm show` means the KVP daemon is dead; a stop/start does NOT revive it — the unit has no Restart=). Boot the VM cold (state Off → start) or repair the agent in-guest.", vmName, err)
}

// VMSSHTarget is the exported resolver for cmd/asb (vm shell and friends):
// provider-reported mgmt IPv4 (Default-Switch adapter only). Builds a
// one-VM snapshot first (ONE pwsh spawn, cached) — the same facts the
// per-dial resolver fetched, without a second spawn when both the state
// probe and the dial target resolve together. NO privnet fallback (see
// vmSSHTarget).
func VMSSHTarget(env *Env, vmName, stateIP string) (string, error) {
	snap := appSnapshot(env, vmName)
	return VMSSHTargetWith(snap, env, vmName, stateIP)
}

// SSHDialHost resolves the dial host for the RENDERING paths (vm ssh
// block/one-liner, vm code's config upsert, the create banner, gateway
// ssh): the provider-reported mgmt IPv4 - the DNS-suffix name the block
// used to carry is unreliable (the Hyper-V Default-Switch DNS proxy misses
// resolutions, and libvirt registers no name at all). UNLIKE the dial
// path (VMSSHTarget errors - a fallback would silently hang on the
// unroutable privnet address), rendering must NEVER fail the verb: a
// resolution miss returns <vmName><DNSDomain()> (today's behavior) and
// rides the invocation log + --debug console.
func SSHDialHost(env *Env, vmName string) string {
	return sshDialHost(appSnapshot(env, vmName), vmName, vmName+env.DNSDomain())
}

// sshDialHost resolves through the snapshot (cache hit = zero spawns) and
// returns the given name fallback when the provider reports no mgmt IP.
// Split from SSHDialHost so the snapshot + fallback are injectable in tests.
func sshDialHost(snap *VMSnapshot, vmName, fallback string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ip, err := snap.IP(ctx, vmName)
	if err == nil && ip != "" {
		return ip
	}
	Logf("ssh dial host for %s unresolved (%v); rendering the name fallback %q", vmName, err, fallback)
	debugConsolef("ssh dial host for %s unresolved; falling back to %q", vmName, fallback)
	return fallback
}

// appSnapshot builds a one-VM snapshot (hot-path entry; spawn budget).
func appSnapshot(env *Env, vmName string) *VMSnapshot {
	return NewVMSnapshot(context.Background(), env.VMRuntime(), vmName)
}
