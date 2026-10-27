package vmfactory

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/artifacts"
	"asb/internal/distro"
	"asb/internal/iso9660"
	"asb/internal/state"
	"asb/internal/virt"
)

// Template names + paths.
const (
	TemplateSandboxBaseName = "asb-sbx-template"
	TemplateGatewayBaseName = "asb-gw-template"

	BaseImageName = "noble-server-cloudimg-amd64.vhdx"
)

// Builder performs the template build sequence:
// hash → skip-if-fresh → render ISO → build-template.ps1 → ssh-wait →
// cloud-init wait → host-IP gate → finalize → graceful stop → build-info.
type Builder struct {
	// Hyperv is the backend provider (virt.Provider — wired from
	// env.VMRuntime(); vmfactory never touches PowerShell — no
	// Runner(), no inline scripts).
	Hyperv    virt.Provider
	StateRoot string
	// DiskRoot is where DISK artefacts live (base image, template disks,
	// seed ISOs, and the clone-parent guard root): ALWAYS explicit (no
	// ""-default). The libvirt dir-pool root on Linux (libvirt.PoolRoot —
	// the storage root); the STATE root on Windows/Hyper-V (ResolveEnv
	// declares DiskRoot=StateRoot there, keeping the legacy ~/.asb layout
	// byte-identical). build-info and every state metadata ALWAYS stay in
	// StateRoot either way.
	DiskRoot    string
	ArtifactsFS fs.FS
	Version     string
	SSHKey      GuestDeps // guest channel dependency surface (below)
	HostPubkey  string    // CLI-managed ed25519 pubkey body (template token)
	// Status (optional) receives one progress line per base-image step
	// (download %, convert, verify). Nil = silent.
	Status func(string)
	// Nested mirrors BuildOptions.Nested for the TemplateHashes() path (the
	// build-if-changed gate must hash the SAME body a build would produce).
	Nested bool
	// BuildProxyCA is that proxy's CA PEM ("" when the build host has direct
	// egress, or when its proxy does not terminate TLS).
	// The template VM has no gateway of its own, so on a proxy-only host its
	// cloud-init cannot reach apt/npm without this. Resolved by the CLI from
	// the host environment; part of the rendered body, hence part of the hash.
	BuildProxy   string
	BuildProxyCA string
}

// ProviderID resolves the backend identifier for the two-stage render
// ({{ASB_PROVIDER}} → virt.Provider.ID()). "" when no provider is wired —
// the token then survives and Render fails loudly (same discipline as an
// empty pubkey), never silently rendering provider-neutral agent config.
func (b *Builder) ProviderID() string {
	if b.Hyperv == nil {
		return ""
	}
	return b.Hyperv.ID()
}

// GuestAgentPackage resolves the finalize-assertion package
// (virt.Provider.GuestAgentPackage()); "" = the provider needs no guest
// agent, the assertion is skipped.
func (b *Builder) GuestAgentPackage() string {
	if b.Hyperv == nil {
		return ""
	}
	return b.Hyperv.GuestAgentPackage()
}

// GuestDeps is the guest-channel surface the builder needs (interface to keep
// internal/vmfactory decoupled from internal/guest's concrete client).
type GuestDeps interface {
	// WaitSSH polls until the guest accepts SSH (template liveName; ~300 s).
	WaitSSH(ctx context.Context, vmName string, timeout time.Duration) error
	// WaitCloudInit waits cloud-init terminal state: exit 0 = clean;
	// exit 2 = degraded-done → warn + continue; else failure with diagnostics.
	WaitCloudInit(ctx context.Context, vmName string, timeout time.Duration) (clean bool, degraded bool, diagnostics string, err error)
	// FinalizeTemplate uploads+runs finalize-template.sh as root.
	// guestAgentPackage is the provider's virt.Provider.GuestAgentPackage()
	// — passed as the script's argv[1]; "" skips the guest-agent assertion
	// (the assertion is provider-specific, the builder owns the provider).
	FinalizeTemplate(ctx context.Context, vmName string, guestAgentPackage string) error
}

// suffixRandN is the 6-char [a-z0-9] suffix generator contract.
var suffixRandN func() string // injected for tests; random default via cryptoRead

func cryptoRead(b []byte) (int, error) { return rand.Read(b) }

// NewSuffix returns a fresh 6-char [a-z0-9] crypto-random suffix.
func NewSuffix() string {
	if suffixRandN != nil {
		return suffixRandN()
	}
	const cs = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 6)
	_, _ = cryptoRead(b)
	for i := range b {
		b[i] = cs[int(b[i])%len(cs)]
	}
	return string(b)
}

// TemplatePaths are the on-disk template locations.
type TemplatePaths struct {
	Vhdx string
	Iso  string
}

// TemplateDir is <diskRoot>/sandboxes/.templates (the disk root is the
// state root on the Hyper-V wiring, the libvirt pool on the libvirt wiring).
func TemplateDir(diskRoot string) string {
	return filepath.Join(diskRoot, "sandboxes", ".templates")
}

// ExpandTemplate renders the template (the render sequence, two-stage):
// load embedded → substitute {{ASB_PROVIDER}} (BEFORE expansion — the token
// selects include paths; the provider id comes from virt.Provider.ID()) →
// expand includes → substitute pubkey → hash. An empty providerID leaves the
// token in place: the include then fails to resolve and Render fails loudly.
func ExpandTemplate(artifactsFS fs.FS, imageKey, templateFile, hostPubkey, providerID string) (rendered string, hash string, err error) {
	return ExpandTemplateFull(artifactsFS, imageKey, templateFile, hostPubkey, providerID, distro.UbuntuID, false, "", "")
}

// ExpandTemplateNested is ExpandTemplate with the nested-package decision made
// explicit. The token is resolved BEFORE Render so Render's unresolved-token
// guard still catches a caller that forgot to expand it.
func ExpandTemplateNested(artifactsFS fs.FS, imageKey, templateFile, hostPubkey, providerID string, nested bool) (rendered string, hash string, err error) {
	return ExpandTemplateFull(artifactsFS, imageKey, templateFile, hostPubkey, providerID, distro.UbuntuID, nested, "", "")
}

// ExpandTemplateFull is ExpandTemplateNested plus the distro selection and the
// build-host egress proxy. distroID selects the distro-scoped fragments
// (packages + toolchain); buildProxy "" (a host with direct egress) renders
// nothing, so the body and its hash are unchanged for those hosts.
func ExpandTemplateFull(artifactsFS fs.FS, imageKey, templateFile, hostPubkey, providerID, distroID string, nested bool, buildProxy, buildProxyCA string) (rendered string, hash string, err error) {
	raw, err := fs.ReadFile(artifactsFS, templateFile)
	if err != nil {
		return "", "", fmt.Errorf("load template %s: %w", templateFile, err)
	}
	withProvider := artifacts.SubstituteProvider(string(raw), providerID)
	withDistro := artifacts.SubstituteDistro(withProvider, distroID)
	body := resolveBuildProxyCleanup(resolveBuildProxyRuncmd(resolveBuildProxyCA(resolveBuildProxy(expandNestedToken(withDistro, nested), buildProxy), buildProxyCA), buildProxy, buildProxyCA), buildProxy)
	// Distro-VALUE tokens (apt suite / vendor repo flavour) live inside the
	// included toolchain fragment, so they resolve AFTER include expansion: the
	// shared body serves every distro and a distro bump cannot leave a stale
	// codename behind (it did: ubuntu pinned `resolute` after the revert to
	// noble).
	rendered, err = artifacts.RenderWithValues(body, hostPubkey, artifactsFS, func(expanded string) (string, error) {
		return artifacts.SubstituteDistroValues(expanded, distroID)
	})
	if err != nil {
		return "", "", fmt.Errorf("render %s: %w", templateFile, err)
	}
	hash = state.ContentHash(imageKey, rendered)
	return rendered, hash, nil
}

// WriteSeedISO writes the cidata ISO: user-data + meta-data,
// Rock Ridge names (plain 8.3 exposes user_dat — NoCloud cannot read it).
// iso9660.File reads from host paths, so the payloads stage to temp files.
// mgmtNetworkConfig is the seed's NoCloud network-config: DHCP on the
// management NIC by NAME (clones have different MACs; the name is stable on
// both backends — Hyper-V's hv_netvsc and libvirt's net.ifnames=0 both land
// eth0).
//
// DNS is deliberately LEFT ON here, unlike the baked netplan: this file only
// affects the TEMPLATE BUILD's first boot, which must resolve package hosts
// (apt/npm) or cloud-init's package module installs nothing. Clones never see
// the seed — they boot the baked /etc/netplan/01-asb-sandbox.yaml, which turns
// mgmt DNS off so the only resolver is the gateway's (the DNS allowlist gate).
const mgmtNetworkConfig = `network:
  version: 2
  ethernets:
    mgmt:
      match:
        name: "eth0"
      dhcp4: true
      optional: true
`

// SeedNetworkConfig is the distro's NoCloud network-config ("" = none).
// Ubuntu's cloud image renders its own netplan; Kali's ships none, so its
// first boot needs this to come up on the management network at all.
func SeedNetworkConfig(distroID string) string {
	if distroID == distro.KaliID {
		return mgmtNetworkConfig
	}
	return ""
}

// seedCaptureForTests observes the rendered seed body (tests only; nil in
// production). The body is staged to a temp file and removed, so a caller that
// wants to assert on it cannot read the ISO back.
var seedCaptureForTests func(string)

func WriteSeedISO(isoPath, liveName, userData, networkConfig string) error {
	if seedCaptureForTests != nil {
		seedCaptureForTests(userData)
	}
	meta := fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", liveName, liveName)
	dir := filepath.Dir(isoPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	udPath := filepath.Join(dir, "user-data")
	mdPath := filepath.Join(dir, "meta-data")
	ncPath := filepath.Join(dir, "network-config")
	if err := os.WriteFile(udPath, []byte(userData), 0o600); err != nil {
		return err
	}
	defer os.Remove(udPath)
	if err := os.WriteFile(mdPath, []byte(meta), 0o600); err != nil {
		return err
	}
	defer os.Remove(mdPath)
	files := []iso9660.File{
		{Name: "user-data", Path: udPath},
		{Name: "meta-data", Path: mdPath},
	}
	// NoCloud network-config is DISTRO-OPT-IN: it is applied by cloud-init's
	// NETWORK stage (before systemd-networkd starts), the only point early
	// enough for a guest whose image ships no baked network config. Kali's
	// image is exactly that — a boot where cloud-init's own rendering did not
	// happen leaves networkd with nothing, so the guest never leases and the
	// template build's SSH wait times out. Ubuntu's image configures itself
	// and needs no seed-side override.
	if networkConfig != "" {
		if err := os.WriteFile(ncPath, []byte(networkConfig), 0o600); err != nil {
			return err
		}
		defer os.Remove(ncPath)
		files = append(files, iso9660.File{Name: "network-config", Path: ncPath})
	}
	f, err := os.Create(isoPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return iso9660.Build(files, iso9660.Options{RockRidge: true, Label: "cidata"}, f)
}

// BuildInfo paths
func buildInfoPath(stateRoot string) string {
	return filepath.Join(stateRoot, ".build-info.json")
}

// LoadBuildInfo loads .build-info.json (missing → empty).
func LoadBuildInfo(stateRoot string) (*state.BuildInfo, error) {
	bs := state.NewBuildInfoStore(stateRoot)
	return bs.Load()
}

// hashFileSHA256 is a helper for base image verification. Streams (O(1)
// memory) — the cloud image is ~600 MB and os.ReadFile ballooned the host
// RSS for an identical digest.
func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fileExists is a small stat helper.
func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TrimEL drops \r from script/template text (defensive vs CRLF worktrees).
func TrimEL(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
