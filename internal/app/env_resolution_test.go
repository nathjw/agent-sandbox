// Provider-selection resolution matrix (linux-kvm plan, T3a item 5) — PURE
// tests over ResolveProviderNameFor, runnable on ANY host so both OS
// defaults and both rejection paths are covered from this tree. The
// windows-probe/marker flows stay in env_test.go (windows-tagged: they drive
// the hyperv stub runner); the marker content contract
// (.vmruntime.json {"provider": <resolved name>}) is generic in ProbeVMRuntime
// and pinned there for the hyperv path.
package app

import (
	"strings"
	"testing"

	"asb/internal/libvirt"
)

func TestResolveProviderNameFor(t *testing.T) {
	cases := []struct {
		name     string
		goos     string
		override string
		want     string
		wantErr  string
	}{
		{"windows default", "windows", "", "hyperv", ""},
		{"linux default", "linux", "", "libvirt", ""},
		{"override hyperv on windows", "windows", "hyperv", "hyperv", ""},
		{"override libvirt on linux", "linux", "libvirt", "libvirt", ""},
		{"override is case/blank tolerant", "linux", "  LIBVIRT ", "libvirt", ""},
		{"hyperv rejected on linux", "linux", "hyperv", "", "cannot run on host OS"},
		{"libvirt rejected on windows", "windows", "libvirt", "", "cannot run on host OS"},
		{"unknown provider", "linux", "virtualbox", "", "unknown ASB_PROVIDER"},
		{"unsupported host OS", "darwin", "", "", "no VM runtime supports host OS"},
		{"unsupported host OS with override", "darwin", "libvirt", "", "cannot run on host OS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ResolveProviderNameFor(c.goos, c.override)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("want error containing %q, got %v", c.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Fatalf("resolved = %q, want %q", got, c.want)
			}
		})
	}
}

// The disk-root resolution matrix (T6b: ASB_DISK_ROOT override — linux-kvm
// plan §4 storage note + §22 e2e isolation): the explicit env wins on ANY
// host OS; empty falls through to the platform default (linux: the libvirt
// dir pool — AppArmor's virt-aa-helper denies home-dir disk paths; windows:
// the state root itself, the byte-identical legacy layout).
func TestResolveDiskRootFor(t *testing.T) {
	cases := []struct {
		name      string
		goos      string
		stateRoot string
		envDisk   string
		want      string
	}{
		{"windows default rides state root", "windows", `C:\u`, "", `C:\u`},
		{"linux default is the pool", "linux", "/home/u/.asb", "", libvirt.PoolRoot},
		{"explicit override wins on windows", "windows", `C:\u`, `D:\disks`, `D:\disks`},
		{"explicit override wins on linux", "linux", "/home/u/.asb", "/var/lib/libvirt/asb-e2e", "/var/lib/libvirt/asb-e2e"},
		{"blank env is not an override", "linux", "/home/u/.asb", "  ", "/var/lib/libvirt/asb"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ResolveDiskRootFor(c.goos, c.stateRoot, c.envDisk); got != c.want {
				t.Fatalf("ResolveDiskRootFor(%q, %q, %q) = %q, want %q", c.goos, c.stateRoot, c.envDisk, got, c.want)
			}
		})
	}
}

// The rejection message must be actionable: it names the override, the host
// OS and the supported platform (the exit-4 path surfaces it verbatim).
func TestResolveProviderRejectionMessage(t *testing.T) {
	_, err := ResolveProviderNameFor("linux", "hyperv")
	if err == nil {
		t.Fatal("expected the rejection")
	}
	for _, want := range []string{"ASB_PROVIDER=hyperv", "linux", "windows"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message must mention %q: %v", want, err)
		}
	}
}

// The dispatch builds the right Service: libvirt's static identity + the §3
// IP-only DNS domain ride through constructProvider (no spawn, any host).
func TestConstructProviderDispatchesLibvirt(t *testing.T) {
	p := (&Env{}).constructProvider(providerLibvirt)
	if p.ID() != "libvirt" {
		t.Fatalf("constructProvider(libvirt).ID() = %q, want libvirt", p.ID())
	}
	if p.DNSDomain() != "" {
		t.Errorf("libvirt DNSDomain() = %q, want \"\" (IP-only, plan §3)", p.DNSDomain())
	}
	if p.GuestAgentPackage() != "qemu-guest-agent" {
		t.Errorf("libvirt GuestAgentPackage() = %q, want qemu-guest-agent (plan §5)", p.GuestAgentPackage())
	}
}

// An UNKNOWN name still degrades to the loud failing provider (gate-free
// verbs render Unknown states, never a nil-provider panic).
func TestConstructProviderUnknownFails(t *testing.T) {
	p := (&Env{}).constructProvider("virtualbox")
	if err := p.Probe(t.Context()); err == nil {
		t.Fatal("an unknown provider must fail every call")
	}
	if p.ID() != "" {
		t.Errorf("the failing stand-in keeps ID \"\" (unresolvable token), got %q", p.ID())
	}
}
