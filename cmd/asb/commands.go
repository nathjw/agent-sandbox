// Verb command tree (flattened).
//
// Every constructor returns a FRESH *cobra.Command — wireCommands attaches
// each one to both the root and the hidden legacy `vm` shim. Verbs keep the
// int exit-code contract; runVerb adapts them to RunE.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf16"

	"asb/internal/agents"
	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"

	"github.com/spf13/cobra"
)

func verbCommands() []*cobra.Command {
	return []*cobra.Command{
		newNewCmd(),
		newBuildCmd(),
		newListCmd(),
		newStartCmd(),
		newStopCmd(),
		newDeleteCmd(),
		newStatusCmd(),
		newShowCmd(),
		&cobra.Command{
			Use:    "resources <id>",
			Hidden: true,
			Args:   cobra.ExactArgs(1),
			RunE:   runVerb(verbResources),
		},
		newRunCmd(),
		newHarnessCmd(),
		newUpdateCmd(),
		newUpdateTemplateCmd(),
		newWorkspaceCmd(),
		newResizeCmd(),
		newShellCmd(),
		newCodeCmd(),
		newSSHCmd(),
		newExecCmd(),
		newGatewayCmd(),
		newHostCmd(),
		newSyncCmd(),
		newSecretCmd(),
		newAuthCmd(),
		newMountCmd("mount"),
		newMountCmd("unmount"),
	}
}

func newNewCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "new",
		Short: "create a sandbox (VM pair + gateway + default workspace)",
		Long: `Create a sandbox from a profile.

The sandbox id comes ONLY from --name; without it the current directory's
basename is used. --profile and --agent are required.`,
		Args: cobra.NoArgs,
	}
	f := c.Flags()
	f.String("profile", "", "profile to build the sandbox from (required)")
	f.String("agent", "", "agent to seed the default workspace with (required)")
	f.String("name", "", "sandbox id (default: current directory basename)")
	f.Int64("cpus", 0, "sandbox vCPUs (new sandboxes use host logical CPUs minus one, minimum one)")
	f.String("memory", "", "sandbox memory, e.g. 4G (new sandboxes use half of host RAM rounded down to whole GiB)")
	f.String("disk", "", "sandbox disk override (e.g. 80G)")
	f.String("workspace-disk", "", "workspace disk override (e.g. 60G)")
	f.Bool("diag-capture", true, "capture guest diagnostics to /data/logs/diag (survives recreate; --diag-capture=false disables)")
	f.Bool("nested", false, "expose hardware virtualization to this sandbox so it can run its own hypervisor (nested sandboxes); requires host-level nested virt")
	c.RunE = runVerb(verbNew)
	return c
}

func newUpdateTemplateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "update-template <sandbox>",
		Short: "recreate both VMs with current templates, keeping the workspace disk",
		Long:  "Replace both VMs with current templates. This ends sessions and discards changes on the system disks. The workspace disk and saved settings are retained.",
		Args:  cobra.ExactArgs(1),
		RunE:  runVerb(verbUpdateTemplate),
	}
}

func newBuildCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "build",
		Short: "build the sandbox/gateway base image + templates (idempotent)",
		Long: `Build the base images and VM templates.

The upstream image check runs on every build. --distro selects which sandbox
guest distribution to build (the gateway is always Ubuntu); the default is
every supported distro, so a Kali sandbox is ready to create afterwards.`,
		Args: cobra.NoArgs,
	}
	f := c.Flags()
	f.Bool("force", false, "rebuild even when the content hash is unchanged")
	f.String("images", "", "comma-separated subset of template keys to build (default: all)")
	f.String("distro", "", "sandbox distro to build (default: all supported; e.g. ubuntu, kali)")
	f.Bool("nested", false, "bake the nested-sandbox toolchain (KVM/libvirt userspace) into the sandbox template")
	c.RunE = runVerb(verbBuild)
	return c
}

func newListCmd() *cobra.Command {
	c := gateFree(&cobra.Command{
		Use:   "list",
		Short: "list sandboxes",
		Args:  cobra.NoArgs,
	})
	c.Flags().Bool("json", false, "machine-readable output")
	c.RunE = runVerb(verbList)
	return c
}

func newStartCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "start [<id>]",
		Short: "start a sandbox's VM pair",
		Args:  cobra.MaximumNArgs(1),
	}
	c.RunE = runVerb(verbStart)
	return c
}

func newStopCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "stop [<id>]",
		Short: "stop a sandbox's VM pair (sandbox first, then gateway)",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().Bool("all", false, "stop every sandbox (skips already-stopped pairs)")
	c.RunE = runVerb(verbStop)
	return c
}

func newDeleteCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "delete [<id>]",
		Short: "tear a sandbox down (state, CA and workspace disk preserved by default)",
		Args:  cobra.MaximumNArgs(1),
	}
	f := c.Flags()
	f.Bool("force", false, "proceed on teardown errors + clean up orphan clones")
	f.Bool("forget", false, "also delete state.json, the CA and sandbox secrets")
	f.Bool("delete-disk", false, "also delete the workspace VHDX")
	c.RunE = runVerb(verbDelete)
	return c
}

func newStatusCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "status [<id>]",
		Short: "VM states + the seven gateway readiness checks + drift advisories",
		Args:  cobra.MaximumNArgs(1),
	}
	c.RunE = runVerb(verbStatus)
	return c
}

func newShowCmd() *cobra.Command {
	c := gateFree(&cobra.Command{
		Use:   "show [<id>]",
		Short: "show a sandbox's full record (identity, network, sizing, secrets, workspaces)",
		Long: `Show a sandbox's persisted record plus its derived network facts:
identity (id, status, timestamps, profile, agent, nested), the private
network (subnet, switch, egress IP), both VMs (name, IP, live state), sizing,
the workspace disk, the CA fingerprint, the effective secret names, and every
workspace / host service / harness.

Unlike 'asb status' (live gateway readiness dials), 'show' is static and
cheap — it works without a VM runtime, rendering VM states as Unknown.`,
		Args: cobra.MaximumNArgs(1),
	})
	c.Flags().Bool("json", false, "machine-readable output")
	c.RunE = runVerb(verbShow)
	return c
}

func newRunCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "run [<id>] [-- <agent args…>]",
		Short: "start the VM pair (if needed) and launch the workspace agent",
		Long: `Start the VM pair (if needed) and launch the workspace agent.

--agent launches a different agent for this one run (the workspace's
default is unchanged; first use of an agent on the workspace provisions
it). Everything after -- is forwarded verbatim to the agent, e.g.:
  asb run -- -c          claude with -c (continue)
  asb run sbx -- --model claude-opus-4-5

By default the run attaches a tmux session with the agent in the first
tab and a workspace shell in the second, so one terminal serves both.
Sessions are scoped to the workspace and agent, so changing the agent
starts or reattaches that agent's session instead of the previous one.
Detach with Ctrl-b d; the next run for the same agent reattaches to the
live session.
--no-tabs launches the agent alone (non-TTY runs do the same).
--tmux [id] attaches an EXTRA tmux session for the same workspace and
agent, so several agent+shell pairs can run side by side; without an id
it is the shared default session every plain run for that agent attaches
to.`,
		Args: cobra.ArbitraryArgs,
	}
	c.Flags().StringP("workspace", "w", "", "workspace to launch (default: default)")
	c.Flags().String("agent", "", "agent to launch (default: the workspace's agent)")
	c.Flags().Bool("force-agent-install", false, "re-run agent install + health even if already verified (stamped) on this VM")
	c.Flags().Bool("no-tabs", false, "launch the agent alone (no tmux tabs; tabs are the default)")
	c.Flags().String("tmux", "", "attach an extra named tmux session for this workspace and agent (empty = the shared default session)")
	_ = c.Flags().Lookup("tmux").NoOptDefVal // --tmux may be given with no value
	_ = c.RegisterFlagCompletionFunc("agent", agentNameCompletion)
	c.RunE = runVerb(verbRun)
	return c
}

// agentNameCompletion completes --agent values with the available agent
// names (a state-root directory read). env is nil only on paths that skip
// the root pre-run (it resolves it first) — nil answers nothing rather than
// dereferencing.
func agentNameCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if env == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	names, err := agents.List(env.StateRoot)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

func newHarnessCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "harness <harness> [<id>]",
		Short: "install/start a global harness (web UI) and tunnel to it",
		Long: `Install/start a global harness in the sandbox and open it on the host.

A tailnet harness takes one argument (asb harness tailnet). ASB provisions
its dedicated pair and prints the verified HTTPS address for AO Android.
Ctrl+C closes forwarding to the configured daemon.

A global harness is a sandbox-wide web service (e.g. dsh): it installs
once per sandbox VM, runs under systemd on the guest loopback, and is
reached through a foreground ssh tunnel. The tokenized launch URL prints
to stdout.

The tunnel rides the foreground: Ctrl-C closes it and the harness keeps
running in the sandbox. --no-tunnel prints the URL + ssh one-liner so you
can hold the tunnel yourself.`,
		Args: cobra.MaximumNArgs(2),
	}
	f := c.Flags()
	f.Bool("desktop", false, "hold a local tunnel until stdin closes and emit JSON connection details on stdout")
	f.Bool("no-tunnel", false, "print the URL + ssh one-liner and exit (tunnel yourself)")
	c.MarkFlagsMutuallyExclusive("desktop", "no-tunnel")
	f.Bool("force-harness-install", false, "re-run install+health even when stamped")
	f.Bool("reseed", false, "re-push the config seed and re-run the first-boot dance")
	f.String("bundle", "", "install a local service bundle through SSH")
	f.Bool("rollback", false, "activate the previous storage-compatible bundle")
	c.RunE = runVerb(verbHarness)
	return c
}

func newWorkspaceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "workspace",
		Short: "provision / delete / list sandboxes workspaces",
		RunE:  parentRun,
	}
	list := gateFree(&cobra.Command{
		Use:   "list [<id>]",
		Short: "list a sandbox's workspaces",
		Args:  cobra.MaximumNArgs(1),
	})
	list.RunE = runVerb(verbWorkspaceList)
	wn := &cobra.Command{
		Use:   "new [<id>]",
		Short: "provision a workspace (repo + agent-home + config seed)",
		Args:  cobra.MaximumNArgs(1),
	}
	wn.Flags().StringP("workspace", "w", "", "workspace name (required)")
	wn.Flags().String("agent", "", "agent to seed the workspace with (required)")
	_ = wn.MarkFlagRequired("workspace")
	_ = wn.MarkFlagRequired("agent")
	wn.RunE = runVerb(verbWorkspaceNew)
	// set-agent swaps the workspace's DEFAULT agent — a pure state op (the
	// seed + install converge on the next run), so unlike `new` it needs no
	// Ready sandbox; -w defaults to "default".
	wsa := &cobra.Command{
		Use:   "set-agent [<id>]",
		Short: "set the workspace's default agent",
		Args:  cobra.MaximumNArgs(1),
	}
	wsa.Flags().StringP("workspace", "w", "", "workspace name (default: default)")
	wsa.Flags().String("agent", "", "agent to make the workspace's default (required)")
	_ = wsa.MarkFlagRequired("agent")
	_ = wsa.RegisterFlagCompletionFunc("agent", agentNameCompletion)
	wsa.RunE = runVerb(verbWorkspaceSetAgent)
	wd := &cobra.Command{
		Use:   "delete [<id>]",
		Short: "delete a workspace (its repo stays on the host)",
		Args:  cobra.MaximumNArgs(1),
	}
	wd.Flags().StringP("workspace", "w", "", "workspace name (required)")
	wd.Flags().Bool("force", false, "delete without the confirmation guard")
	_ = wd.MarkFlagRequired("workspace")
	wd.RunE = runVerb(verbWorkspaceDelete)
	c.AddCommand(wn, wsa, wd, list)
	return c
}

func newResizeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "resize [<id>]",
		Short: "resize a stopped sandbox (disks grow-only; cpus/memory free)",
		Long: `Resize a stopped sandbox: disk and workspace disk are GROW-ONLY
(a VHDX cannot shrink); cpus and memory may move up or down.

With no sizing flags, prints the current sizing.`,
		Args: cobra.MaximumNArgs(1),
	}
	f := c.Flags()
	f.Int64("cpus", 0, "VM cpu count")
	f.String("memory", "", "VM memory (e.g. 4G)")
	f.String("disk", "", "sandbox disk (e.g. 80G)")
	f.String("workspace-disk", "", "workspace disk (e.g. 60G)")
	c.RunE = runVerb(verbResize)
	return c
}

func newShellCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "shell [<id>]",
		Short: "interactive ssh login shell in the workspace (as the agent user)",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().StringP("workspace", "w", "", "workspace to cd into (default: default)")
	c.RunE = runVerb(verbShell)
	return c
}

func newCodeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "code [<id>]",
		Short: "open the workspace in VS Code Remote-SSH",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().StringP("workspace", "w", "", "workspace to open (default: default)")
	c.RunE = runVerb(verbCode)
	return c
}

func newSSHCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ssh [<id>]",
		Short: "print the ssh config block + one-liner for the sandbox VM",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().Bool("write", false, "upsert the block into ~/.ssh/config instead of printing")
	c.RunE = runVerb(verbSSH)
	return c
}

func newExecCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "exec [<id>] -- <command…>",
		Short: "run a captured command in the workspace (as the agent user)",
		Long: `Run a captured command inside the workspace, as the agent user.

The command rides AFTER a literal --:
  asb exec -- go test ./...
  asb exec sbx -- systemctl --user status smbd`,
		Args: cobra.ArbitraryArgs,
	}
	c.Flags().StringP("workspace", "w", "", "workspace to run in (default: default)")
	c.RunE = runVerb(verbExec)
	return c
}

func newGatewayCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "gateway",
		Short: "gateway VM operations",
		RunE:  parentRun,
	}
	logs := &cobra.Command{
		Use:   "logs [<id>]",
		Short: "colour-coded live stream of the squid access log",
		Args:  cobra.MaximumNArgs(1),
	}
	logs.RunE = runVerb(verbGatewayLogs)
	c.AddCommand(logs)
	shell := &cobra.Command{
		Use:     "shell [<id>]",
		Aliases: []string{"sh"},
		Short:   "interactive login shell on the gateway VM (agent user)",
		Long: `Interactive login shell on the GATEWAY VM (as agent). For inspecting
squid/dnsmasq state: config files under /etc/squid + /etc/dnsmasq.d, the
journal (journalctl -u dnsmasq / -u squid), dig probes on 127.0.0.1, and the
access log tail.`,
		Args: cobra.MaximumNArgs(1),
	}
	shell.RunE = runVerb(verbGatewayShell)
	c.AddCommand(shell)
	ssh := &cobra.Command{
		Use:   "ssh [<id>]",
		Short: "print the ssh one-liner for the gateway VM",
		Args:  cobra.MaximumNArgs(1),
	}
	ssh.RunE = runVerb(verbGatewaySSH)
	c.AddCommand(ssh)
	diag := &cobra.Command{
		Use:   "diag [<id>]",
		Short: "run the DNS/proxy diagnostic bundle on the gateway VM",
		Long: `Runs the readiness diagnostic bundle on the gateway and prints it:
dnsmasq unit/listeners/config-test, the asb-allowlist include, the journal
tail, and live dig probes (include-derived domain, github.com, a random name,
direct-to-upstream). Use when gateway readiness or DNS behaviour looks wrong.`,
		Args: cobra.MaximumNArgs(1),
	}
	diag.RunE = runVerb(verbGatewayDiag)
	c.AddCommand(diag)
	return c
}

// newHostCmd groups the HOST-side diagnostics and repairs (the egress stack
// lives on the host: vEthernet (asb-egress) vNIC + NetNat — the known
// multi-NIC failure mode is host routing, where WinNAT follows the wrong
// egress interface).
func newHostCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "host",
		Short: "host-side diagnostics and egress-stack repairs",
		RunE:  parentRun,
	}
	// host diag is GATE-FREE — a pure host-side read (vNIC/NAT/routes +
	// one ICMP probe; the Hyper-V-module sections degrade to a one-line
	// skip when the module is absent). natfix and netreset stay gated (they
	// mutate the host stack). ALL THREE are Windows host-OS features — on
	// any other host OS the root PersistentPreRunE refuses them with exit 3
	// (platform) before the verb body runs.
	diag := hostOSWindows(gateFree(&cobra.Command{
		Use:   "diag",
		Short: "dump host egress stack + guest mgmt plane (vNIC, NAT, routes, Default Switch, VM IP reports)",
		Long: `Dumps everything that governs the gateway's internet path on the HOST:
the asb-egress vNIC and its IP, the NetNat entries (ours + collisions), the
egress route, all physical adapters (default route metrics — on multi-NIC
hosts WinNAT follows the wrong interface), and an ICMP probe to an upstream.
Read-only; safe to run anytime. Elevation is required for the full picture.

Also dumps the guest MGMT plane — how the sandbox/gateway declare their IPs
to Hyper-V: the Default Switch (the VMs' DHCP source; re-created with a new
subnet on every host boot), each VM's adapter IPs AS REPORTED via the guest
KVP channel (empty on a running VM = no lease or a dead hv-kvp-daemon), the
per-VM Key-Value Pair Exchange status ("No Contact" = dead guest daemon), and
the hns/WinNat service states.`,
		Args: cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int { return verbHostDiag(contract.HostDiagnosticsRequest{}) }),
	}))
	c.AddCommand(diag)
	natfix := hostOSWindows(&cobra.Command{
		Use:   "natfix",
		Short: "repair the host egress stack (vNIC IP, NAT, prefix) — elevated",
		Long: `Runs reconcile-host-nat.ps1 against the shared host egress stack:
re-asserts the static IP on vEthernet (asb-egress) after host churn (APIPA
steals it on multi-vSwitch hosts), removes colliding NetNat entries, and
re-binds the NAT prefix. Run this when egress is dead and 'asb host diag'
shows the vNIC IP or NAT drifted. Elevation is required.`,
		Args: cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int { return verbHostNATFix(contract.HostNATFixCommand{}) }),
	})
	c.AddCommand(natfix)
	// netreset repairs the MGMT plane after host churn (the other half of
	// the 2026-10-14 failure mode): the Default Switch vNIC bounce re-arms
	// DHCP for the guests; --heavy restarts hns (re-creates ALL HNS-managed
	// networks) when the vNIC bounce alone does not bring the switch back.
	netreset := hostOSWindows(&cobra.Command{
		Use:   "netreset",
		Short: "restart the Default Switch vNIC (guest mgmt plane) — elevated; --heavy restarts hns",
		Long: `Recovers guest mgmt-IP reporting after host churn. Without --heavy the
vEthernet (Default Switch) vNIC is bounced (guests re-lease DHCP on their
next retry); with --heavy the Host Network Service (hns) is restarted, which
re-creates ALL HNS-managed networks (Default Switch, Docker/WSL NAT) —
briefly disruptive to everything riding them.

Run 'asb host diag' first: a dead guest hv-kvp-daemon ("Key-Value Pair
Exchange: No Contact") is NOT fixed here (repair it in-guest) — this repairs
the HOST side. Elevation is required (Restart-NetAdapter / Restart-Service
are admin-only).`,
		Args: cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int {
			return verbHostNetReset(contract.HostNetResetCommand{Heavy: flagBoolOf(cmd, "heavy")})
		}),
	})
	netreset.Flags().Bool("heavy", false, "restart the hns service (re-creates ALL HNS networks) instead of bouncing the Default Switch vNIC")
	c.AddCommand(netreset)
	return c
}

// verbHostNATFix runs the host egress-stack repair (`asb host natfix`):
// re-assert the static vNIC IP after host churn, remove colliding NetNats,
// re-bind the NAT prefix. Elevated (NetNat/Set-NetIPAddress need it) — the
// same surface `asb host diag` reads. A host-churn repair is not a per-run
// hot-path step; create still reconciles at its network step.
func verbHostNATFix(req contract.HostNATFixCommand) int {
	c := env.Console
	err := c.Task("Repairing host egress stack (vNIC IP, NAT, prefix)", func(t *cli.TaskHandle) error {
		return app.RunHostNATFix(ctxOf(), env)
	})
	if err != nil {
		c.WriteError("host NAT repair failed: %v", err)
		return cli.ExitFailure
	}
	c.Success("host egress stack reconciled (vNIC IP, NAT, prefix)")
	return cli.ExitOK
}

func verbHostDiag(req contract.HostDiagnosticsRequest) int {
	c := env.Console
	var output strings.Builder
	if jsonMode() {
		c = &cli.Console{Out: &output}
	}
	c.WriteLine("%s", "=== vEthernet (asb-egress) vNIC ===")
	c.WriteLine("%s", runPS("Get-NetIPAddress -InterfaceAlias 'vEthernet (asb-egress)' -AddressFamily IPv4 -ErrorAction SilentlyContinue | Select-Object IPAddress,PrefixLength,InterfaceAlias | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== NetNat entries ===")
	c.WriteLine("%s", runPS("Get-NetNat -ErrorAction SilentlyContinue | Select-Object Name,InternalIPInterfaceAddressPrefix | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== route to 1.1.1.1 (the egress path WinNAT uses) ===")
	c.WriteLine("%s", runPS("Find-NetRoute -RemoteIPAddress 1.1.1.1 -ErrorAction SilentlyContinue | Select-Object -First 4 | Out-String"))
	c.WriteLine("%s", "=== physical adapters (default-route metrics; multi-NIC hosts) ===")
	c.WriteLine("%s", runPS("Get-NetIPConfiguration | Where-Object { $_.NetAdapter.Status -eq 'Up' } | ForEach-Object { [pscustomobject]@{ Alias=$_.InterfaceAlias; IPv4=($_.IPv4DefaultGateway.NextHop -join ','); Metric=$_.NetAdapter.InterfaceMetric; LinkSpeed=$_.NetAdapter.LinkSpeed } } | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== ICMP probe (host -> upstream) ===")
	c.WriteLine("%s", runPS("$r = Test-Connection 1.1.1.1 -Count 1 -Quiet -ErrorAction SilentlyContinue; \"ping 1.1.1.1: $r\""))
	// ---- guest mgmt plane (how the VMs declare their IPs to Hyper-V) ----
	// The egress stack above is asb-managed (natfix repairs it); the
	// Default Switch + the guest KVP channel are NOT. After a host reboot
	// the switch is re-created with a NEW subnet and the guests must
	// re-lease; the IPs surface in Get-VMNetworkAdapter.IPAddresses only if
	// the guest hv-kvp-daemon is alive. These sections surface exactly the
	// conditions that leave both VMs unreachable by SSH (2026-10-14):
	// no vNIC IPv4 (guests cannot lease) or KVP "No Contact" (dead daemon).
	c.WriteLine("%s", "=== Default Switch (guest mgmt plane — the VMs' DHCP source) ===")
	c.WriteLine("%s", runPS("if (Get-Command Get-VMSwitch -ErrorAction SilentlyContinue) { Get-VMSwitch -ErrorAction SilentlyContinue | Where-Object Name -eq 'Default Switch' | Select-Object Name,SwitchType | Format-Table -AutoSize | Out-String } else { '(Hyper-V module not available)' }"))
	c.WriteLine("%s", runPS("$ip = Get-NetIPAddress -InterfaceAlias 'vEthernet (Default Switch)' -AddressFamily IPv4 -ErrorAction SilentlyContinue | Select-Object -First 1; if ($ip) { $ip | Select-Object IPAddress,PrefixLength | Format-Table -AutoSize | Out-String } else { '(no IPv4 on vEthernet (Default Switch) - guests cannot lease an address)' }"))
	c.WriteLine("%s", "=== Hyper-V vNICs (candidates - localized Windows may name the Default Switch vNIC differently) ===")
	c.WriteLine("%s", runPS("Get-NetAdapter -IncludeHidden -ErrorAction SilentlyContinue | Where-Object { $_.InterfaceDescription -like '*Hyper-V*' } | Select-Object Name,Status,InterfaceDescription | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== VM network adapters - IPs as REPORTED to Hyper-V via guest KVP (empty on a running VM = no lease or a dead hv-kvp-daemon) ===")
	c.WriteLine("%s", runPS("if (Get-Command Get-VM -ErrorAction SilentlyContinue) { Get-VM -ErrorAction SilentlyContinue | Sort-Object Name | ForEach-Object { $vm = $_; Get-VMNetworkAdapter -VM $vm -ErrorAction SilentlyContinue | ForEach-Object { [pscustomobject]@{ VM=$vm.Name; State=$vm.State; StartAction=$vm.AutomaticStartAction; Switch=$_.SwitchName; IPs=($_.IPAddresses -join ', ') } } } | Format-Table -AutoSize | Out-String } else { '(Hyper-V module not available)' }"))
	c.WriteLine("%s", "=== Key-Value Pair Exchange per VM ('No Contact' = the guest hv-kvp-daemon is dead - a stop/start does NOT revive it; boot cold or repair in-guest) ===")
	c.WriteLine("%s", runPS("if (Get-Command Get-VMIntegrationService -ErrorAction SilentlyContinue) { Get-VM -ErrorAction SilentlyContinue | Get-VMIntegrationService -ErrorAction SilentlyContinue | Where-Object Name -eq 'Key-Value Pair Exchange' | Select-Object VMName,Enabled,@{n='Status';e={ $_.Status, $_.PrimaryStatusDescription, $_.StatusDescription | Where-Object { $_ } | Select-Object -First 1 }} | Format-Table -AutoSize | Out-String } else { '(Hyper-V module not available)' }"))
	c.WriteLine("%s", "=== HNS / WinNAT / Hyper-V host services (hns serves the Default Switch - stopped after a reboot = guests cannot lease) ===")
	c.WriteLine("%s", runPS("Get-Service hns,WinNat,vmcompute,vmms -ErrorAction SilentlyContinue | Select-Object Name,Status,StartType | Format-Table -AutoSize | Out-String"))
	if jsonMode() {
		respond(contract.DiagnosticsResponse{Output: output.String()})
	}
	return cli.ExitOK
}

// powerShellEncoded renders script as the base64 UTF-16LE payload pwsh's
// -EncodedCommand expects.
func powerShellEncoded(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, v := range u {
		b[2*i] = byte(v)
		b[2*i+1] = byte(v >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// execPowerShell runs one script through pwsh with the shared argv shape and
// returns its raw stdout/stderr.
func execPowerShell(ctx context.Context, script string) (string, string, error) {
	c := exec.CommandContext(ctx, "pwsh", "-NoProfile", "-NonInteractive", "-EncodedCommand", powerShellEncoded(script))
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	return stdout.String(), stderr.String(), err
}

// runPS runs one read-only PowerShell snippet DIRECTLY (host diag needs no
// Hyper-V module and should work without the gate; fang/cobra already handle
// elevation for the IP/NAT reads). Returns trimmed stdout; a failure prints
// the error line inline (one dead section must not kill the whole dump).
func runPS(script string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, _, err := execPowerShell(ctx, script)
	if err != nil {
		if len(out) > 0 {
			return strings.TrimSpace(out) // partial output beats nothing
		}
		return fmt.Sprintf("(ps error: %v)", err)
	}
	return strings.TrimSpace(out)
}

// netresetVnicScript bounces the Default Switch vNIC and waits (bounded) for
// it to come back Up, reporting the post-restart IPv4. The vNIC name is the
// English literal (the whole Hyper-V layer pins it); localized-Windows naming
// is surfaced by the diag vNIC-candidates section.
const netresetVnicScript = `
$name = 'vEthernet (Default Switch)'
$a = Get-NetAdapter -IncludeHidden -ErrorAction SilentlyContinue | Where-Object { $_.Name -eq $name }
if (-not $a) { throw "adapter '$name' not found (Hyper-V not running, or a localized Windows names the vNIC differently - see the vNIC candidates in 'asb host diag')" }
$a | Restart-NetAdapter -Confirm:$false
$deadline = (Get-Date).AddSeconds(60)
do {
  Start-Sleep -Seconds 2
  $a = Get-NetAdapter -IncludeHidden -ErrorAction SilentlyContinue | Where-Object { $_.Name -eq $name }
  $ip = Get-NetIPAddress -InterfaceAlias $name -AddressFamily IPv4 -ErrorAction SilentlyContinue | Select-Object -First 1
} while ((Get-Date) -lt $deadline -and (-not $a -or $a.Status -ne 'Up'))
if (-not $a) { throw "adapter '$name' did not come back after the restart" }
if ($a.Status -ne 'Up') { throw "adapter '$name' did not reach Up within 60 s (status: $($a.Status))" }
"adapter=Up ip=$(if ($ip) { $ip.IPAddress } else { '(no IPv4 yet - guests will lease on their next DHCP retry)' })"
`

// netresetHeavyScript restarts the Host Network Service: ALL HNS-managed
// networks (Default Switch, Docker/WSL NAT) are torn down and re-created, so
// the wait covers hns Running + the vNIC back Up + an IPv4 assigned (the
// re-created switch gets a NEW subnet — guests re-lease against it).
const netresetHeavyScript = `
Restart-Service -Name hns -Force
$deadline = (Get-Date).AddSeconds(180)
$name = 'vEthernet (Default Switch)'
do {
  Start-Sleep -Seconds 3
  $svc = Get-Service -Name hns -ErrorAction SilentlyContinue
  $a = Get-NetAdapter -IncludeHidden -ErrorAction SilentlyContinue | Where-Object { $_.Name -eq $name }
  $ip = Get-NetIPAddress -InterfaceAlias $name -AddressFamily IPv4 -ErrorAction SilentlyContinue | Select-Object -First 1
} while ((Get-Date) -lt $deadline -and (-not $svc -or $svc.Status -ne 'Running' -or -not $a -or $a.Status -ne 'Up' -or -not $ip))
if (-not $svc -or $svc.Status -ne 'Running') { throw "hns did not reach Running within 180 s (check 'Get-Service hns'; a host reboot may be needed)" }
if (-not $a -or $a.Status -ne 'Up') { throw "vEthernet (Default Switch) did not come back Up within 180 s after the hns restart" }
"service=Running adapter=Up ip=$(if ($ip) { $ip.IPAddress } else { '(no IPv4 yet - guests will lease on their next DHCP retry)' })"
`

// runPSChecked runs one PowerShell snippet to completion and returns its
// trimmed stdout; a non-zero exit or timeout is an error carrying the stderr
// tail. netreset MUTATES the host stack — unlike runPS (diag's best-effort
// reads, where one dead section must not kill the dump) its failures must
// fail the verb.
func runPSChecked(script string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stdout, stderr, err := execPowerShell(ctx, script)
	if err != nil {
		tail := strings.TrimSpace(stderr)
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		if tail == "" {
			return "", fmt.Errorf("pwsh: %w", err)
		}
		return "", fmt.Errorf("pwsh: %w: %s", err, tail)
	}
	return strings.TrimSpace(stdout), nil
}

// verbHostNetReset runs `asb host netreset`: bounce the Default Switch vNIC
// (default) or restart the hns service (--heavy). Host-restart recovery for
// the MGMT plane — the guests re-lease via DHCP on their next retry once the
// host serves again. A dead guest hv-kvp-daemon is NOT fixed here (that is
// the in-guest repair path); this repairs the host side. Elevated only —
// Restart-NetAdapter/Restart-Service are admin-only (Hyper-V-Admins without
// an elevated token gets a native access-denied from pwsh and the same
// failure exit).
func verbHostNetReset(req contract.HostNetResetCommand) int {
	c := env.Console
	heavy := req.Heavy
	if !app.Elevated() {
		c.WriteError("netreset must run from an elevated terminal (Restart-NetAdapter / Restart-Service are admin-only)")
		return cli.ExitNotElevated
	}
	script, budget, label := netresetVnicScript, 90*time.Second, "Restarting vEthernet (Default Switch)"
	if heavy {
		c.WriteLine("%s", "restarting hns: ALL HNS-managed networks (Default Switch, Docker/WSL NAT) are torn down and re-created")
		script, budget, label = netresetHeavyScript, 200*time.Second, "Restarting hns (re-creates the Default Switch)"
	}
	var out string
	err := c.Task(label, func(t *cli.TaskHandle) error {
		var e error
		out, e = runPSChecked(script, budget)
		return e
	})
	if err != nil {
		c.WriteError("netreset failed: %v (check 'asb host diag' and that this shell is elevated)", err)
		return cli.ExitFailure
	}
	c.Success("%s", out)
	c.WriteLine("%s", "guests re-lease via DHCP on their next retry; if a VM still reports no IP to Hyper-V, cold-boot the pair (a latched hv-kvp-daemon does not self-heal on old templates)")
	return cli.ExitOK
}

func newSyncCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "sync",
		Short: "git-bundle repo sync between host workspaces and the sandbox VM",
		RunE:  parentRun,
	}
	for _, dir := range []string{"push", "pull"} {
		s := &cobra.Command{
			Use:   dir + " [<id>]",
			Short: "sync host→sandbox (push) or sandbox→host (pull)",
			Args:  cobra.MaximumNArgs(1),
		}
		f := s.Flags()
		f.StringP("workspace", "w", "", "workspace to sync (default: default)")
		f.Bool("force", false, "sync even when the dirty/divergence gates refuse")
		f.Bool("full", false, "ignore the incremental thin-bundle base")
		s.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
			return verbSync(cmd, dir, args)
		})
		c.AddCommand(s)
	}
	return c
}

func newSecretCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "secret",
		Short: "credential store + gateway injection bindings",
		RunE:  parentRun,
	}
	add := &cobra.Command{
		Use:   "add gh|gh:<owner>|claude | add global gh[:owner] | add <id> gh[:owner] | add <scope> <name>",
		Short: "store a secret (value read from stdin; never argv)",
		Long: `Store a secret in the encrypted store. The value is read from stdin
(piped or prompted).

Presets — the bare form targets the CURRENT sandbox (local-only); pass a
scope to target global (every sandbox) or another sandbox:
  asb secret add gh                 this sandbox's default GitHub token
  asb secret add gh:example-user          this sandbox's token for github.com/example-user/*
  asb secret add gh:example-org   this sandbox's token for github.com/example-org/*
  asb secret add global gh          every sandbox (the shared default)
  asb secret add global gh:example-user   every sandbox's token for the example-user owner
  asb secret add mybox gh:example-org   sandbox 'mybox' only
  asb secret add claude             this sandbox (ANTHROPIC_AUTH_TOKEN → api.anthropic.com)
  asb secret add global claude      every sandbox

Owner-scoped tokens exist because a fine-grained PAT is limited to resources
owned by ONE user or organization. The gateway picks the token from the repo
path (git and REST) and from an owner placeholder for gh GraphQL calls; a
plain 'gh' token is the fallback when no owner is known.

Scopes: global (all sandboxes) or a sandbox id. A sandbox-scoped secret
overrides the global secret of the same name for that sandbox only.

Generic form:
  asb secret add <scope> <name> --host <h> [--port <n>] [--header <h>]
                                 [--scheme bearer|basic] [--username <u>]
  asb secret add <scope> <name> --service <profile service>`,
		Args: cobra.ArbitraryArgs,
	}
	f := add.Flags()
	f.String("host", "", "target host pattern the binding injects on")
	f.Int("port", 0, "target port (default: any)")
	f.String("header", "", "header to inject (default: Authorization)")
	f.String("scheme", "", "bearer (default) | basic")
	f.String("username", "", "username for basic auth")
	f.String("service", "", "resolve host:port from the sandbox profile's hostServices")
	add.RunE = runVerb(verbSecretAdd)
	list := &cobra.Command{
		Use:   "list [<scope>]",
		Short: "list secrets + bindings (metadata only; values never print)",
		Long: `List secret names + binding metadata (values never print).

With no argument, prints the EFFECTIVE view for the current sandbox (global
overlaid by its local secrets, each binding labelled with its source). Run
outside a sandbox directory (or pass 'global') for the global scope only.
Pass a sandbox id for that sandbox's effective view.`,
		Args: cobra.MaximumNArgs(1),
	}
	list.Flags().Bool("json", false, "machine-readable output")
	list.RunE = runVerb(verbSecretList)
	rm := &cobra.Command{
		Use:   "remove gh|gh:<owner>|claude | remove global gh[:owner] | remove <scope> <name>",
		Short: "remove a secret",
		Long: `Remove a secret. The bare preset form removes the CURRENT sandbox's
local preset; pass 'global' or a sandbox id to target another scope. A preset
token maps to its stored name (gh → github-token, gh:example-user →
github-token-example-user, claude → anthropic-auth-token).`,
		Args: cobra.ArbitraryArgs,
	}
	rm.Flags().Bool("literal", false, "remove by exact stored name without resolving preset aliases")
	rm.RunE = runVerb(verbSecretRemove)
	c.AddCommand(add, list, rm)
	return gateFree(c)
}

func resources(cmd *cobra.Command) contract.Resources {
	cpus, _ := cmd.Flags().GetInt64("cpus")
	return contract.Resources{
		CPUs:          cpus,
		Memory:        flagString(cmd, "memory"),
		Disk:          flagString(cmd, "disk"),
		WorkspaceDisk: flagString(cmd, "workspace-disk"),
	}
}

func workspace(cmd *cobra.Command, id string) contract.Workspace {
	return contract.Workspace{Sandbox: contract.Sandbox{ID: id}, Workspace: flagString(cmd, "workspace")}
}

func verbMount(cmd *cobra.Command, verb string, args []string) int {
	req := contract.MountCommand{
		Sandbox:   contract.Sandbox{ID: idOf(args)},
		Drive:     flagString(cmd, "drive"),
		Workspace: flagString(cmd, "workspace"),
		Path:      flagString(cmd, "path"),
	}
	if cmd.Flags().Changed("workspace") && req.Workspace == "" {
		env.Console.WriteError("a workspace name is required with -w")
		return cli.ExitUsage
	}
	if verb == "unmount" {
		return handleUnmountCommand(cmd.Context(), contract.UnmountCommand(req))
	}
	return handleMount(cmd.Context(), req, false)
}

func handleUnmountCommand(ctx context.Context, req contract.UnmountCommand) int {
	return handleMount(ctx, contract.MountCommand(req), true)
}
