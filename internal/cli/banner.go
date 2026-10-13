package cli

// Output styling helpers (lipgloss v2): the styled variants are used when
// output is a color terminal; NO_COLOR and non-tty fall back to the exact
// plain layouts (e2e parity).

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// BannerData carries the create-completion banner fields.
type BannerData struct {
	ID            string
	Profile       string
	Agent         string
	SandboxVM     string
	SandboxIP     string
	GatewayVM     string
	GatewayIP     string
	WorkspacePath string // "/data/workspace/default"
	HostPath      string // "-" when none
	// SSHUserHost/SSHKeyPath are the banner-visible essentials
	// ("agent@<dial-host>" + the CLI-managed key). The full one-liner is
	// ~150 chars — it wraps small consoles into unreadability — so the
	// banner points at `asb ssh <id>` (config block + one-liner) instead.
	SSHUserHost string
	SSHKeyPath  string
	NextCmds    []string // e.g. "asb run <id>   (launch the workspace agent)"
}

// RenderBanner renders the create-completion banner. plain=true emits
// the exact plain text layout; false gets the lipgloss key/value panel.
func RenderBanner(d BannerData, plain bool) string {
	if plain {
		var b strings.Builder
		fmt.Fprintf(&b, "\nSandbox '%s' is ready.\n\n", d.ID)
		fmt.Fprintf(&b, "  sandbox VM   %s   %s   %s\n", d.SandboxVM, d.SandboxIP, "Running")
		fmt.Fprintf(&b, "  gateway VM   %s    %s   %s\n", d.GatewayVM, d.GatewayIP, "Running")
		fmt.Fprintf(&b, "  profile      %s\n", d.Profile)
		fmt.Fprintf(&b, "  workspace    default → %s  (agent: %s)\n", d.WorkspacePath, d.Agent)
		fmt.Fprintf(&b, "               host: %s\n", d.HostPath)
		fmt.Fprintf(&b, "  ssh          %s\n", d.SSHUserHost)
		fmt.Fprintf(&b, "               key: %s\n", d.SSHKeyPath)
		fmt.Fprintf(&b, "               full command: asb ssh %s  (config block + one-liner)\n", d.ID)
		for i, cmd := range d.NextCmds {
			if i == 0 {
				fmt.Fprintf(&b, "  next         %s\n", cmd)
			} else {
				fmt.Fprintf(&b, "               %s\n", cmd)
			}
		}
		return b.String()
	}
	// styled: two-column key/value panel with a title strip.
	key := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true).Width(12)
	val := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	title := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#FFFFFF")).
		Background(lipgloss.Color("#2D7DD2")).
		Padding(0, 2)

	row := func(k, v string) string { return key.Render(k) + val.Render(v) }
	rows := []string{
		row("sandbox", d.ID),
		row("profile", d.Profile),
		row("agent", d.Agent),
		row("sandbox vm", fmt.Sprintf("%s  %s  Running", d.SandboxVM, d.SandboxIP)),
		row("gateway vm", fmt.Sprintf("%s  %s  Running", d.GatewayVM, d.GatewayIP)),
		row("workspace", fmt.Sprintf("default → %s  (agent: %s)", d.WorkspacePath, d.Agent)),
		row("", "host: "+d.HostPath),
		row("ssh", d.SSHUserHost),
		row("", "key: "+d.SSHKeyPath),
		row("", fmt.Sprintf("full command: asb ssh %s  (config block + one-liner)", d.ID)),
	}
	for i, cmd := range d.NextCmds {
		if i == 0 {
			rows = append(rows, row("next", cmd))
		} else {
			rows = append(rows, row("", cmd))
		}
	}
	body := lipgloss.JoinVertical(lipgloss.Left, rows...)
	return "\n" + title.Render("asb — sandbox ready") + "\n" +
		lipgloss.NewStyle().Padding(1, 2).Render(body) + "\n"
}
