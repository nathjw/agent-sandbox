# Agent Sandbox Desktop

Use the desktop to manage the same local sandboxes as the CLI. It targets Windows
x64 with Hyper-V, Linux x64 with KVM/libvirt and macOS arm64 with QEMU/HVF.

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
before launching the app. This checkout adds `asb config show --json` for local
profile, agent and harness suggestions. With older CLIs that lack this flag,
type the names manually.

Run with the same account and VM permissions as your CLI. The app doesn't install
a hypervisor or elevate privileges. Interactive actions marked ↗ open Windows
Terminal (`wt.exe`), Linux `x-terminal-emulator` or macOS Terminal. On macOS,
allow Terminal automation when prompted. The output panel reports the handoff.
Check the terminal for the result, then refresh the desktop. VS Code requires
the `code` command and Remote - SSH.

## First session

1. Open **Host settings** and connect a trusted configuration repository. The
   example button fills in the example repository. Check its contents before
   connecting. Use a Git credential helper or SSH for private repositories.
2. Sign in to your provider. For a private project, you can store a scoped
   GitHub token before creation with `asb secret add demo gh` in a terminal.
   Use the same sandbox name in the next step.
3. Choose **New sandbox** and select a Git repository root with at least one
   commit. Choose a profile and agent. Leave resource overrides blank to keep
   profile defaults. Monitor provisioning in **Output**.
4. Choose **Run agent**. Use **Workspaces** to open a shell, run a guest
   command, change agents, launch harnesses, or sync commits. Push goes to
   the sandbox. Pull brings commits back to the host. Normal CLI safety
   checks apply.
5. Use **Check health** for live readiness checks. **Network** shows the
   recorded network, direct egress, host services and WebSocket grants.
   **Manage** includes software updates, scoped secrets, resizing and deletion.
   The CLI keeps the sandbox record and workspace disk by default. Reuse the
   same name in **New sandbox** to recreate the VM pair.

Press Ctrl+K (⌘K on macOS) to find a sandbox by name, profile, distribution
or power state. The app remembers your theme and last selection. It keeps the
latest operation output in memory, capped at 256 Ki characters. Avoid putting
credentials in guest commands. Secret values go directly into the terminal.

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
Distribute the entire directory. The CLI remains a separate installation.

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

The dark and light tokens are adapted from Agent Orchestrator's frontend
under the [Apache 2.0 license](LICENSE-AO). The build includes notices for
the bundled fonts, icons and libraries.
