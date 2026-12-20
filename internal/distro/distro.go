// Package distro: the sandbox guest distributions asb can build a template
// from. A profile names one (`"distro": "ubuntu"`), and a sandbox records the
// one it was created with — a later profile change never rewrites an existing
// sandbox, it only shapes the next `asb new`/recreate.
//
// The gateway VM is NOT selectable: it runs asb's own Squid/dnsmasq stack and
// always uses Ubuntu. Only the sandbox (the agent + your repo) varies.
package distro

import (
	"fmt"
	"sort"
	"strings"
)

// Distro is one supported sandbox guest.
type Distro struct {
	// ID is the profile value and the state record ("ubuntu", "kali").
	ID string
	// Name is the human label shown by `asb show` / errors.
	Name string
	// ImageBaseURL is the directory the image and its SHA256SUMS live in. A
	// `current/` path there is the publisher's symlink to the newest build, so
	// the URL always names the newest image without asb knowing its version.
	ImageBaseURL string
	// SumsEntry is the exact file name looked up in SHA256SUMS ("" when
	// SumsEntrySuffix selects it instead).
	SumsEntry string
	// SumsEntrySuffix selects the newest matching file when the publisher
	// embeds the version in the name (Kali: kali-linux-<ver>-cloud-...).
	SumsEntrySuffix string
	// Stem prefixes the content-addressed base disk name and the template VM
	// name, so generations and distros never collide on disk.
	Stem string
	// Archive is "" when the download IS the disk image, or the archive format
	// that wraps it ("tar.xz", holding exactly one disk image).
	Archive string
	// AptSuite is the codename the vendor apt repositories are pinned to
	// (HashiCorp, Docker): the distro's own codename for Ubuntu, and Debian
	// bookworm for Kali (Kali rolling tracks Debian testing, and neither
	// vendor publishes a `kali` suite).
	AptSuite string
	// VendorOS is the vendor repository FLAVOUR ("ubuntu" or "debian") — the
	// path segment Docker's repo uses.
	VendorOS string
	// MinDiskBytes is the smallest disk a sandbox of this distro can be built
	// or cloned onto. Clones are differencing disks and cannot be smaller than
	// their parent, and the template is a differencing disk of the base image.
	// Kali's generic-cloud disk is 25 GiB; Ubuntu's is ~3.5 GiB (0 = the
	// shared sandbox baseline is already large enough).
	MinDiskBytes int64
}

// ImageURL is the download URL for one file name in the distro's directory.
func (d Distro) ImageURL(name string) string { return d.ImageBaseURL + name }

// MatchSums picks this distro's entry out of a parsed SHA256SUMS map
// (file name → digest). Exact name first; otherwise the suffix selector,
// preferring the lexicographically greatest name (Kali's names carry the
// release version, and `current/` only ever lists one).
func (d Distro) MatchSums(sums map[string]string) (name, digest string, ok bool) {
	if d.SumsEntry != "" {
		if sum, found := sums[d.SumsEntry]; found {
			return d.SumsEntry, sum, true
		}
		return "", "", false
	}
	var best string
	for file := range sums {
		if !strings.HasSuffix(file, d.SumsEntrySuffix) {
			continue
		}
		if best == "" || file > best {
			best = file
		}
	}
	if best == "" {
		return "", "", false
	}
	return best, sums[best], true
}

const (
	// UbuntuID is the default distro (the gateway always runs it).
	UbuntuID = "ubuntu"
	KaliID   = "kali"
)

var (
	// Ubuntu is the LTS the gateway stack is validated against. 26.04 (resolute)
	// is deliberately NOT the default yet: its Squid 7.7 crashes under this
	// gateway config (SMP worker kids abort with "sslcrtd_program helpers are
	// crashing too rapidly", and the unit dies with an xcalloc overflow), so
	// the gateway never becomes ready. Porting that is its own piece of work;
	// until then `ubuntu` means the tested 24.04 LTS.
	Ubuntu = Distro{
		ID:           UbuntuID,
		Name:         "Ubuntu 24.04 LTS",
		ImageBaseURL: "https://cloud-images.ubuntu.com/noble/current/",
		SumsEntry:    "noble-server-cloudimg-amd64.img",
		Stem:         "noble-server-cloudimg-amd64",
		AptSuite:     "noble",
		VendorOS:     "ubuntu",
	}
	// Kali tracks the publisher's `current/` directory: the release version is
	// part of the file name, so the suffix selector picks whatever it holds
	// (2026.3 at the time of writing).
	//
	// The `genericcloud` image is Kali's MINIMAL cloud build — it ships no
	// pentest tooling at all (the guest prints a banner saying so). The
	// metapackage in the distro's packages fragment is what makes a Kali
	// sandbox useful: `kali-linux-headless` is every Kali tool that does not
	// need a GUI. `kali-linux-large` / `kali-linux-everything` add GUI apps
	// and roughly triple the size.
	Kali = Distro{
		ID:              KaliID,
		Name:            "Kali Linux (current)",
		ImageBaseURL:    "https://kali.download/cloud-images/current/",
		SumsEntrySuffix: "-cloud-genericcloud-amd64.tar.xz",
		Stem:            "kali-cloud-genericcloud-amd64",
		Archive:         "tar.xz",
		AptSuite:        "bookworm",
		VendorOS:        "debian",
		MinDiskBytes:    30 << 30,
	}
)

// all is the supported set (insertion order is not meaningful; IDs() sorts).
var all = []Distro{Ubuntu, Kali}

// IDs lists the supported distro ids, sorted.
func IDs() []string {
	out := make([]string, 0, len(all))
	for _, d := range all {
		out = append(out, d.ID)
	}
	sort.Strings(out)
	return out
}

// Get resolves a profile's distro id. Unknown ids error with the supported set
// (never a silent fallback: the profile must name its distro).
func Get(id string) (Distro, error) {
	for _, d := range all {
		if d.ID == id {
			return d, nil
		}
	}
	return Distro{}, fmt.Errorf("unknown distro %q (supported: %s)", id, strings.Join(IDs(), ", "))
}

// Default is the distro a seed profile names.
func Default() Distro { return Ubuntu }

// Names renders the supported set for messages ("ubuntu (Ubuntu 26.04 LTS), kali (Kali Linux (current))").
func Names() string {
	parts := make([]string, 0, len(all))
	for _, d := range all {
		parts = append(parts, d.ID+" ("+d.Name+")")
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// ImageForArch selects a native cloud image without modifying the shared
// distro catalog. Empty architecture retains the existing x86 default.
func ImageForArch(d Distro, arch string) (Distro, error) {
	switch arch {
	case "", "amd64":
		return d, nil
	case "arm64":
		if d.ID == UbuntuID {
			d.Stem = "noble-server-cloudimg-arm64"
			d.SumsEntry = d.Stem + ".img"
			return d, nil
		}
	}
	return Distro{}, fmt.Errorf("no %s guest image for %s", arch, d.ID)
}
