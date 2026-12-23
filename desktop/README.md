# Agent Sandbox Desktop

Use the desktop to manage the same local sandboxes as the CLI. It targets Windows
x64 with Hyper-V, Linux x64 with KVM/libvirt and macOS arm64 with QEMU/HVF.

## Install the desktop

Use the [one-command install](../README.md#install-agent-sandbox) for the desktop,
terminal CLI and host setup. Both applications share your existing state and
configuration. To install only the desktop on an already configured host, use
the same command with `--desktop-only` or `-DesktopOnly` in place of `--all` or
`-All`. That option leaves any standalone CLI on PATH alone.

On macOS, open **Apps** and search for **Agent Sandbox**. The installer
registers `~/Applications/Agent Sandbox.app` for your account. If an older
installation is missing from Apps, rerun the install command to replace the
old shortcut, even on the same version. The launcher follows desktop updates
and rollbacks automatically.

On Linux, open Agent Sandbox from the application menu. On either platform
you can also run `~/.local/bin/asb-desktop`.
Linux needs a working Chromium sandbox, either user namespaces or a system
Chrome or Chromium sandbox helper.

Open **Agent Sandbox** from Start. The shortcut runs
`%USERPROFILE%\.asb-desktop\launch.exe` without arguments or PowerShell.
This native launcher reads the active tag from `versions` and opens that
release's `app\agent-sandbox.exe`. You can pin the running window to the
taskbar. Its launch path stays the same across updates and rollbacks.

If you pinned an older shortcut, unpin it once and pin the new window.
Rerunning the installer replaces the Start shortcut even for the same release.
The older v0.2.0 archive has no launcher, so its repaired shortcut opens that
version directly until the first update that includes the launcher.

The installer downloads the platform archive from the latest stable tag,
checks its SHA-256 against both the immutable GitHub release and the checksum file, then installs the desktop
and matching CLI in `~/.asb-desktop/releases/<tag>`. The combined command also installs a separate copy of the CLI on PATH.

### First launch

[Get started](../README.md#first-launch) opens while the host has no connected
repository or no sandboxes. Choose the example or connect a trusted repository
on `main`. Pick a compatible profile to build just its guest distribution and
the Ubuntu gateway. Watch Output for progress. If a build fails, fix the
reported issue and select **Retry build**. You can return from Host settings
via **Get started**.

After the build, enter a [fine-grained GitHub token](https://github.com/settings/personal-access-tokens/new)
for the repositories you need, or select **Skip**. **Save token** adds it to
**Global secrets**, shared across sandboxes. Setup recognizes an existing
global GitHub token. For a token limited to one sandbox, skip this step and
use that sandbox’s **Secrets** tab.

If your configuration includes Claude or Codex, sign in to either or both.
Follow the prompts in the terminal and browser. Each provider’s button shows
**connected** once the host saves the login. Select **Continue** to create
your sandbox, or **Skip** to sign in later under **Global secrets**.

The desktop uses local CLI build records to resume setup. Creating a sandbox
still checks that its template disks exist and are current. You can also
go straight to **New sandbox** after connecting a repository and let creation
build any required templates. Use **Host settings → Maintenance** for other
distributions, nested tools or forced rebuilds.

**Host settings → Maintenance → Base images** shows the last recorded build
of each supported template, including its build time and CLI version. Expand
a row to see the template VM name, SHA-256 hashes and last upstream check.
The comparison uses cached data. Opening the page does not contact image
servers or verify the disks. Rebuilding updates templates for new sandboxes.
Existing sandboxes keep their original base until you update them.

A warning triangle marks sandboxes whose local sandbox or gateway template
has changed. Switching between standard and nested Ubuntu builds alone
does not require an update. Select the sandbox and choose **Update sandbox** to recreate
both VMs and start them on the current templates. Save your work first.
This ends active sessions and discards changes on the system disks. The
workspace disk, workspace mappings, sizing, nested virtualization, secrets
and CA are retained. The CLI loads the saved profile and default agent,
checks the templates and reattaches the disk without pushing a host checkout
or overwriting workspace agent settings.
If provisioning fails, fix the error shown in the operation log and choose
**Retry update**. For older records without template names, the comparison uses the saved
sandbox hash and local build times.

**New sandbox** always shows **Resources and options**. The suggested values
come from the host. A new sandbox uses one fewer vCPU than the host's logical
CPU count (minimum one) and half its RAM rounded down to whole GiB. Enter a
size such as `8G` or `7680M` to override it. When recreating a sandbox, blank
fields keep saved sizes.

### Disk size and live resources

**Overview** shows how much space each system and workspace disk file
occupies on the host alongside its maximum size when the two differ.
Shared base images are excluded. Deleting files inside a VM may leave the
disk file at its current size.

Open **Resources** to see used and available space on the host volume
containing the disk root and inside each running VM. The sandbox workspace
appears separately when mounted at `/data`. Each VM also reports CPU usage,
memory, one-minute load average and uptime. Desktop reads the guests over
SSH without starting them. It samples immediately and waits five seconds
after each result before sampling again. Switching tabs or sandboxes,
hiding the window or closing it stops the live checks.

### Updates

Managed installations check for a newer stable release on startup and every
30 minutes. When a new version is available, a dialog shows the version and
asks whether to update. If an operation is running, the prompt waits until
it finishes. You can also select the toolbar update or open **Host settings
→ Desktop updates**.

Choose **Later**, press Escape or click outside the dialog to dismiss that
version until the next launch or a manual **Check for updates** in Host
settings. A newer version can still prompt you.

**Update and restart** downloads and verifies the desktop and its private CLI.
Restarting disconnects local sessions. Services in your sandboxes keep running.
The launcher switches versions only after the new interface starts. If the
trial fails, the previous version opens again. Old release directories stay
on disk.

Development builds and manually unpacked archives run without automatic
updates. Desktop updates leave guest software and separately installed CLIs
alone. For sandbox software use **Manage → Software updates**.

### Resize the workspace

Drag the right edge of the sandbox list or the top edge of **Output**.
Use the arrow keys on a focused divider for smaller adjustments, or double-click
to reset it. Both sizes are saved. Output scrolls within its selected height.
Collapse it with the down chevron to keep just the status row, then use the up
chevron to expand it again. Select a sandbox or **Host settings** to return to
its latest operation. Select any previous run in the tab strip to revisit its log.

### Secrets

Manage Claude and Codex logins under **Global secrets → Host sign-in**.
The page checks both providers automatically and shows session expiry and
gateway renewal details. After signing in through the terminal, return to
the app to see the updated status.

At startup, the desktop runs `asb auth ensure-renewal` in the background.
It starts or reuses the shared worker for existing logins. Closing the desktop
leaves the worker running. You can run the same command after a host restart
without opening the desktop or starting a sandbox.

Use **Shared secrets** on the same page to manage shared credentials.
Open a sandbox’s **Secrets** tab to add a local credential or override an
inherited one. **Remove** only deletes credentials owned by the current scope.
Removing a local override restores the matching global value.

Choose **Add secret** for a GitHub token (optionally scoped to one owner), a
Claude token, or a custom HTTP header for an exact host and optional port.
**Replace** accepts a new value without revealing the old one. The desktop
passes the masked input to the CLI over stdin. Values stay out of command
arguments, task history and Output. Review all destinations for a name before
overriding it. The local value applies to every binding of that name, subject
to profile restrictions.

Choose **Push to all running sandboxes** on **Global secrets** or **Push to
sandbox** on a sandbox’s **Secrets** tab to apply saved secrets immediately.
Both actions also refresh local configuration without pulling the repository,
starting stopped VMs or launching agents. Output shows the result for each
sandbox. You can push even when nothing has changed or the last secret has
been removed. Otherwise changes take effect on the next agent run.

### Configuration

Open **Configuration** to connect, change or disconnect a repository and
see the profiles, agents and harnesses on this host. **Pull** replaces managed
local files from `main`. **Pull & apply** also refreshes running sandboxes
and reports the result for each one. Both actions overwrite local changes
to managed files.

Choose **Edit configuration** to search the committed JSON files under
`profiles/`, `agents/` and `harnesses/`. **Fields** edits individual
values, objects and lists while preserving unedited properties and numbers.
Use **Raw JSON** for direct edits. Drafts stay in memory while switching files
and pages. Select **Configuration** in the breadcrumb to return to the overview.
Review or discard edits before pulling or switching repositories.
**Review changes** shows the diff and commit message for every
edited file. Only commit settings you intend to share with the repository.
Use **Secrets** for credentials.

- Local Git repositories use a clean `main` checkout or a bare repository.
  **Commit and apply** commits locally using your Git identity.
- For GitHub, sign in with `gh auth login` using an account with write access.
  **Open PR** publishes a branch and pull request. **Commit and merge** also
  requests an immediate merge. If GitHub requires checks or approval, follow
  the link and merge manually. While the editor is open and idle it
  checks every 30 seconds and applies the verified merge. After a restart
  use **Pull & apply** to refresh from main.
- Repositories with insufficient permissions or unsupported providers open
  read-only. Pull the latest configuration before editing a stale checkout.

After a confirmed merge or local commit, the app pulls main and runs the
normal configuration refresh for each running sandbox. It reports individual
failures and skips stopped sandboxes. **Pull & apply** retries the refresh.
This replaces managed local files. Changes that require elevation, a new VM
or a harness restart still have the same requirements as the CLI.

### Allowed hosts

Open **Network → Allowed hosts** to search the gateway rules by host or port.
The last applied list comes from the last recorded HTTP and DNS refresh.
If the local profile differs, choose **Profile** to inspect its rules. Older
sandboxes show the profile alone until the next successful refresh.

Select `profiles/<profile>/ports.json` under **Allowed hosts** to open that
file in the configuration editor. Update `networkAllow` for web
destinations or `hostServices` for gateway access to host services. Review,
commit and merge to refresh running sandboxes. The profile is shared by
every sandbox using it.

### Harness sessions

Select **Launch harness** beside **Run agent** or open the **Harnesses** tab.
Choose **Launch** beside an available or installed harness. The desktop starts a background CLI process for that
sandbox and harness. Expand **Setup progress** for the recent steps or choose
**Cancel setup** to interrupt the launch. Other sessions remain connected.

When the tunnel is ready, click its loopback address to open the service in
your browser, or copy the full link. For a paired client, copy the address
and pairing code separately. Treat copied links and codes as credentials.
The desktop keeps these in the main process and out of the Output tabs.

For **orchestrator**, choose **Install Agent Orchestrator Desktop** and
confirm the official per-user installer. It requires PowerShell 7.4+ on
Windows or Bash, curl and an up-to-date Python 3.9+ on Linux and macOS
(Linux requires tarfile extraction filters). Choose **Launch**
to start the daemon inside the sandbox, then **Open in Agent Orchestrator
Desktop**. The client adds and pairs a new remote host or selects the
existing host. Keep the tunnel open while you work. If you disconnect,
choose **Reconnect** and open the host again.

Use **Harnesses** in the toolbar to manage sessions across sandboxes. Choose
**Disconnect** to close one tunnel and leave the service running inside the
sandbox. **Reconnect** starts a fresh tunnel. Closing the app or restarting
for an update disconnects all local sessions.

The packaged desktop includes the matching CLI.

## Run from source

Install [asb and the host prerequisites](../docs/installation.md), Git and Node.js 24.
From this directory, run

```sh
npm ci
npm start
```

The app looks for `asb` on PATH and then in the standard installation directory
(`~/.local/bin` or `%LOCALAPPDATA%\asb\bin`). For a development build, run
`go build -o bin/asb ./cmd/asb` from the repository root (use `bin/asb.exe` on
Windows). Set `ASB_DESKTOP_CLI` to the **absolute path** of that executable
before launching the app. Build both from the same checkout. The desktop requires
structured responses from every operation, including interactive launches.

Run with the same account and VM permissions as your CLI. The app doesn't install
a hypervisor or elevate privileges. Interactive actions marked ↗ open Windows
Terminal (`wt.exe`), Linux `x-terminal-emulator` or macOS Terminal. On macOS,
allow Terminal automation when prompted. The output panel reports the handoff.
Check the terminal for the result, then refresh the desktop. VS Code requires
the `code` command and Remote - SSH.

## First session

1. Open **Configuration** and connect a trusted configuration repository. The
   example button fills in the example repository. Check its contents before
   connecting. Use a Git credential helper or SSH for private repositories.
2. Sign in to your provider under **Global secrets**. For a private project,
   you can store a scoped GitHub token before creation with
   `asb secret add demo gh` in a terminal. Use the same sandbox name in the
   next step.
3. Choose **New sandbox** and select a Git repository root with at least one
   commit. Choose a profile and agent. Leave resource overrides blank to keep
   profile defaults. Monitor provisioning in **Output**.
4. Choose **Run agent**. Use **Workspaces** to open a shell, run a guest
   command, change agents, launch harnesses, or sync commits. Push goes to
   the sandbox. Pull brings commits back to the host. If the destination
   has uncommitted changes, choose **Cancel** to save them yourself.
   To retry, choose **Force push** or **Force pull**. A forced sync tries to stash
   the changes but continues if the stash fails. It can overwrite changes
   and commits that exist only at the destination.
5. Use **Check health** for live readiness checks. **Network** shows the
   recorded network, direct egress, host services and WebSocket grants.
   **Live logs** streams gateway traffic. Filter by host or status, show only
   denied requests, pause the display, or copy the visible rows. Closing the
   viewer stops streaming.
6. **Secrets** shows hosts, headers and the source of each credential. Under
   **Manage**, **Check for updates** previews installed and available
   software versions. Choose **Apply** to approve the displayed changes. A
   changed plan requires a new review. Stop both VMs before resizing.
7. Use **Delete** to remove a sandbox.
   The CLI keeps the sandbox record and workspace disk by default. Reuse the
   same name in **New sandbox** to recreate the VM pair.

Press Ctrl+K (⌘K on macOS) to find a sandbox by name, profile, distribution
or power state. The app remembers your theme and last selection. It keeps the
last 24 operation logs in memory, capped at 256 Ki characters each. Avoid putting
credentials in guest commands. Use **Secrets** to enter secret values.

## Build and test

From this directory, run

```sh
npm run check
npx playwright install --only-shell chromium
npm test
npm run smoke
npm run package
```

The tests cover the service and a Chromium renderer with simulated host data.
The smoke test requires a graphical session, Git and the CLI built in
`../bin`. It opens Electron with temporary app data, connects a local Git
configuration and inspects a fixture through the real CLI without provisioning VMs.
Pass an executable path to `node test/smoke.mjs` to exercise a packaged build.

Packaging writes an unsigned application directory under `out/` for the current
host. To target another platform, use `npm run package -- win32 x64`,
`npm run package -- linux x64` or `npm run package -- darwin arm64`.
This developer package expects a separate CLI.

The [ASB release workflow](../.github/workflows/build.yml) also runs
`npm run release` on each native runner. It passes the CLI asset name, stamped
CLI version and desktop version, then wraps the packaged application and CLI
in `asb-desktop-<platform>-<arch>.tar.gz` with a matching `.sha256` sidecar.
Pull requests and main builds upload workflow artifacts. Manual stable releases
verify the CLI and desktop archive for each platform before publishing them
together. They include macOS by default and can [skip it](../docs/development.md#publish-a-release).
For a workflow artifact, unpack the outer ZIP and then the desktop tarball.
Keep the app, CLI, BUILD file and Windows launcher (when present) together.

## Service boundary

The React renderer uses the typed desktop API in [service.ts](src/service.ts).
A sandboxed preload exposes narrow IPC methods. Electron owns the folder picker
and validates requests before forwarding them to a `SandboxService`. The local
[adapter](src/cli.ts) maps operations to [argument arrays](src/commands.ts),
spawns the installed CLI and streams progress. The guest command field invokes
a shell inside the selected workspace. Interactive operations launch a local
terminal. A host client can implement the same service and replace
`new CliService()` in [main.ts](src/main.ts). A remote implementation needs
a way to map host paths and hand off interactive sessions.

The theme tokens and updater activation logic are adapted from Agent Orchestrator
under the [Apache 2.0 license](LICENSE-AO). The build includes notices for
the bundled fonts, icons and libraries.

## Shared service contracts

[Go service types](../internal/contract) define commands for actions, requests
for reads, and response objects. After changing a type or operation mapping,
run `go generate ./internal/contract` from the repository root. Commit the
[generated Zod validators](src/contracts.generated.ts) with the Go change.
`go test ./internal/contract/...` checks that they agree. Desktop-specific
input restrictions live in [validation.ts](src/validation.ts).

The CLI adapter sends flags and positional arguments with `--json` before
any forwarded `--` arguments. Secret values and config editor bodies travel
on stdin. Stdout carries the response. Stderr carries progress and diagnostics.
A successful action with no data returns `{"ok":true}`. Interactive launches
return `{"launched":true}` when the terminal opens. The command running in
that terminal owns its own lifetime.

Gateway logs use newline-delimited JSON with a final completion or failure
record. A managed harness emits a single private connection record and stays
alive until stdin closes. Failed operations return a code and message.
Software plans and captured guest executions can return their typed results
on nonzero exit. Only the sync refusal code `dirtyDestination` permits the
desktop to offer a forced retry.
