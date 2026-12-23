import { test, type TestContext } from "node:test";
import assert from "node:assert/strict";
import { chromium } from "playwright";
import type { Update } from "../src/update/controller.ts";
import type {
  Action,
  BindingReport,
  Desktop,
  Sandbox,
  Summary,
} from "../src/service.ts";

const items: Summary[] = ["api-server", "docs-site", "playground"].map(
  (id, i) => {
    const power = i === 0 ? "Running" : "Stopped";
    return {
      id,
      status: "Ready",
      profile: i === 2 ? "research" : "development",
      distro: "ubuntu",
      vms: { sandbox: power, gateway: power },
      ips: {},
      network: "nat",
      workspaces: [],
      hostServices: [],
      directRules: [],
      sizing: { cpus: 4, memoryBytes: 0, diskBytes: 0, workspaceDiskBytes: 0 },
    };
  },
);
const sample: Sandbox = {
  ...items[0],
  agent: "claude",
  nested: false,
  createdAt: "2026-05-11T12:00:00Z",
  updatedAt: "2026-05-18T12:30:00Z",
  vms: {
    sandbox: { name: "asb-api-server", ip: "192.168.122.77", state: "Running" },
    gateway: {
      name: "asb-api-server-gw",
      ip: "192.168.122.78",
      state: "Running",
    },
  },
  network: {
    subnet: "10.50.1.0/24",
    switch: "asb-private",
    egress: "10.50.1.1",
  },
  sizing: {
    cpus: 4,
    memoryBytes: 8 * 2 ** 30,
    diskBytes: 80 * 2 ** 30,
    workspaceDiskBytes: 60 * 2 ** 30,
  },
  allocated: { system: 2 * 2 ** 30, workspace: 60 * 2 ** 30 },
  workspaceDisk: {
    path: "/home/dev/.asb/sandboxes/api-server/workspace.qcow2",
    sizeBytes: 60 * 2 ** 30,
  },
  caFingerprint: "SHA256:ABC",
  secrets: ["github-token (global)"],
  harnesses: ["dsh"],
  workspaces: [
    {
      name: "default",
      agent: "claude",
      agents: ["claude", "codex"],
      hostPath: "/home/dev/api-server",
    },
  ],
  allowedHosts: {
    applied: [
      "*.githubusercontent.com",
      "api.anthropic.com",
      "api.github.com",
      "github.com",
      "host.agent-sbx.internal:3000",
      "packages.example.org:8443",
      "registry.npmjs.org",
    ],
    profile: [
      "*.githubusercontent.com",
      "api.github.com",
      "github.com",
      "host.agent-sbx.internal:3000",
      "packages.example.org:8443",
      "registry.npmjs.org",
      "updates.example.org",
    ],
  },
  hostServices: [{ name: "dashboard", port: 3000 }],
  directRules: [],
  webSocketGrants: [],
};
declare global {
  interface Window {
    calls: Action[];
    invocations: string[];
    updateCalls: string[];
    publishUpdate: (update: Update) => void;
  }
}
async function inventoryPage(t: TestContext) {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1160, height: 790 },
  });
  page.setDefaultTimeout(3500);
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.addInitScript(
    ({ items, sample }) => {
      window.calls = [];
      const api: Desktop = {
        copyText: async () => {},
        cancelReport: async () => {},
        platform: "linux",
        catalog: async () => ({
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "owner/config", lastCommit: "af25" },
          defaultSizing: {
            cpus: 11,
            memoryBytes: 15654 * 2 ** 20,
            diskBytes: 50 * 2 ** 30,
            workspaceDiskBytes: 50 * 2 ** 30,
          },
          profiles: ["development"],
          agents: ["claude", "codex"],
          harnesses: ["dsh"],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async ({ id }) => ({ ...sample, id }),
        chooseDirectory: async () => "/repo",
        perform: async (action, progress) => {
          window.calls.push(action);
          progress("All checks passed");
          return { ok: true };
        },
      };
      window.sandbox = api;
    },
    { items, sample },
  );
  return { page, errors };
}

test("dirty workspace sync offers a single, optional force retry for the same target", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.evaluate(() => {
    window.sandbox.perform = async (action) => {
      window.calls.push(action);
      if (action.kind === "push" && action.force) return { ok: true };
      return {
        code: "dirtyDestination",
        message: `error: sync ${action.kind} refused: destination has uncommitted changes (use --force to stash the destination, or --full)`,
      };
    };
  });
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  const dialog = page.getByRole("dialog");
  await button("Workspaces").click();
  const expected: Action[] = [];
  for (const kind of ["push", "pull"] as const) {
    const label = kind === "push" ? "Push" : "Pull";
    const target = { kind, id: "api-server", workspace: "default" };
    for (const confirm of [false, true]) {
      await button(label).click();
      await dialog.getByRole("button", { name: label, exact: true }).click();
      await dialog.getByText(/uncommitted changes/).waitFor();
      const warning = await dialog.innerText();
      assert.ok(
        warning.includes(
          kind === "push" ? "sandbox “api-server”" : "/home/dev/api-server",
        ),
      );
      assert.match(warning, /stash/);
      expected.push(target);
      assert.deepEqual(await page.evaluate(() => window.calls), expected);
      await button(confirm ? "Force " + kind : "Cancel").click();
      await dialog.waitFor({ state: "hidden" });
      if (confirm) {
        expected.push({ ...target, force: true });
        await page
          .locator(".output .status")
          .getByText(kind === "push" ? "Done" : "Failed")
          .waitFor();
        assert.equal(await dialog.count(), 0);
      }
      assert.deepEqual(await page.evaluate(() => window.calls), expected);
    }
  }
  assert.deepEqual(errors, []);
});

test("guest stderr quoting a sync refusal stays in Output without offering force", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.evaluate(() => {
    window.sandbox.perform = async () => {
      throw Error(
        "Syncing sandbox 'api-server'\nerror: inspect-repo exit 1: failed\n" +
          "error: sync pull refused: destination has uncommitted changes (use --force to stash the destination, or --full)",
      );
    };
  });
  await page.getByRole("button", { name: "Workspaces", exact: true }).click();
  await page.getByRole("button", { name: "Pull", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Pull" }).click();
  await page
    .locator("#operation-log")
    .getByText(/inspect-repo exit/)
    .waitFor();
  assert.equal(await page.getByRole("dialog").count(), 0);
  assert.deepEqual(errors, []);
});

test("other sync refusals stay in Output without offering force", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.evaluate(() => {
    window.sandbox.perform = async () => {
      throw Error(
        "error: sync pull refused: origin mismatch (use --force to stash the destination, or --full)",
      );
    };
  });
  await page.getByRole("button", { name: "Workspaces", exact: true }).click();
  await page.getByRole("button", { name: "Pull", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Pull" }).click();
  await page
    .locator("#operation-log")
    .getByText(/origin mismatch/)
    .waitFor();
  assert.equal(await page.getByRole("dialog").count(), 0);
  assert.deepEqual(errors, []);
});

test("SSH dialogs copy only the chosen section through the desktop", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const config = "Host api-server\n  HostName 192.168.122.77\n  User agent";
  const command = String.raw`ssh -i "C:\Users\Dev User\.asb\ssh\id_ed25519" agent@192.168.122.77`;
  await page.evaluate(
    ({ config, command }) => {
      window.invocations = [];
      window.sandbox.perform = async (action) => ({
        command,
        configuration: action.kind === "ssh" ? config : undefined,
      });
      window.sandbox.copyText = async (text) => {
        window.invocations.push(text);
      };
    },
    { config, command },
  );
  const ssh = page.getByRole("button", { name: "SSH", exact: true });
  const dialog = page.getByRole("dialog");
  const copy = dialog.getByRole("button", { name: /^Copy/ });
  await ssh.first().click();
  await dialog.getByText("SSH configuration").waitFor();
  assert.equal(await copy.count(), 2);
  await dialog.getByRole("button", { name: "Copy SSH configuration" }).click();
  await dialog.getByRole("button", { name: "Copy SSH command" }).click();
  assert.deepEqual(await page.evaluate(() => window.invocations), [
    config,
    command,
  ]);
  await dialog.getByRole("button", { name: "Done" }).click();

  await ssh.last().click();
  await dialog.getByText("SSH command").waitFor();
  assert.equal(await copy.count(), 1);
  await page.evaluate(() => {
    window.sandbox.copyText = async () => {
      throw Error("Clipboard unavailable");
    };
  });
  await copy.click();
  await dialog.getByRole("button", { name: "Copy failed" }).waitFor();
  assert.deepEqual(errors, []);
});

test("SSH dialogs connect through a terminal", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.evaluate(() => {
    window.calls = [];
    window.sandbox.perform = async (action) => {
      window.calls.push(action);
      if (action.kind === "shell" || action.kind === "gatewayShell")
        return { launched: true };
      return {
        command: "ssh -i key agent@192.168.122.77",
        configuration:
          action.kind === "ssh"
            ? "Host api-server\n  HostName 192.168.122.77\n  User agent"
            : undefined,
      };
    };
  });
  const ssh = page.getByRole("button", { name: "SSH", exact: true });
  const dialog = page.getByRole("dialog");
  await ssh.first().click();
  await dialog.getByText("SSH command").waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/ssh-connect.png" });
  await dialog.getByRole("button", { name: "Connect ↗" }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "ssh", id: "api-server" },
    { kind: "shell", id: "api-server", workspace: "default" },
  ]);
  await page.locator("#operation-log").getByText("Terminal launched").waitFor();

  await ssh.last().click();
  await dialog.getByText("SSH command").waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/ssh-connect-gateway.png" });
  await dialog.getByRole("button", { name: "Connect ↗" }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "ssh", id: "api-server" },
    { kind: "shell", id: "api-server", workspace: "default" },
    { kind: "gatewaySSH", id: "api-server" },
    { kind: "gatewayShell", id: "api-server" },
  ]);
  assert.deepEqual(errors, []);
});

test("inventory, selection, theme, dialogs and operation output", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/overview.png" });
  await button("Stop").click();
  await page.locator("dialog button.primary").click();
  await page.getByText("All checks passed").waitFor();
  await button("Collapse output").click();
  await button("Use light theme").click();
  await page.getByRole("searchbox").fill("docs");
  await page.keyboard.press("Enter");
  await page.getByRole("heading", { name: "docs-site" }).waitFor();
  await button("Manage").click();
  await page.getByText(/Stop the sandbox before resizing/).waitFor();
  assert.ok(await button("Resize").isDisabled());
  await button("Delete").click();
  await page.getByLabel("Type docs-site to confirm").fill("wrong");
  await button("Delete sandbox").click();
  await page.getByRole("alert").waitFor();
  await page.keyboard.press("Escape");
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "stop", id: "api-server" },
  ]);
  await button("New sandbox").click();
  const resources = page.getByRole("group", { name: "Resources and options" });
  await resources.waitFor();
  for (const [label, expected] of [
    ["vCPUs", "11"],
    ["Memory", "15654M"],
    ["Disk", "50G"],
    ["Workspace disk", "50G"],
  ]) {
    const input = resources.getByLabel(label, { exact: true });
    assert.ok(await input.isVisible());
    assert.equal(await input.getAttribute("placeholder"), expected);
    assert.equal(await input.inputValue(), "");
  }
  assert.ok(
    await resources.getByLabel("Capture guest diagnostics").isChecked(),
  );
  assert.ok(
    await resources.getByLabel("Enable nested virtualization").isVisible(),
  );
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/new-sandbox.png" });
  await page.setViewportSize({ width: 820, height: 600 });
  assert.ok(
    await page
      .locator("dialog")
      .evaluate(
        (dialog) =>
          dialog.scrollHeight <= dialog.clientHeight &&
          dialog.scrollWidth <= dialog.clientWidth,
      ),
    "The complete new sandbox form should fit a small window",
  );
  await page.getByLabel("Sandbox name").fill("demo");
  await button("Choose folder").click();
  await resources.getByLabel("Memory").fill("8G");
  await resources.getByLabel("Enable nested virtualization").check();
  await button("Create sandbox").click();
  await button("Expand output").click();
  await page.getByText("All checks passed").waitFor();
  const created = await page.evaluate(() => window.calls[1]);
  assert.ok(created.kind === "create");
  assert.equal(created.memory, "8G");
  assert.equal(created.cpus, undefined);
  assert.equal(created.nested, true);
  await page.setViewportSize({ width: 820, height: 600 });
  await button("Collapse output").click();
  await button("Workspaces").click();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/workspaces.png" });
  assert.equal(
    await page.evaluate(() => document.documentElement.scrollWidth),
    820,
  );
  await button("Choose agent").click();
  await page.getByLabel("Agent", { exact: true }).fill("codex");
  await page.getByRole("option", { name: "codex", exact: true }).click();
  await page.getByRole("checkbox").check();
  await button("Continue").click();
  await button("Expand output").click();
  await page.getByText("All checks passed").waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls.at(-1)), {
    kind: "setAgent",
    id: "api-server",
    workspace: "default",
    agent: "codex",
  });
  await button("Collapse output").click();
  await button("Push").click();
  await page.locator("dialog").getByRole("button", { name: "Push" }).click();
  await button("Expand output").click();
  await page.getByText("All checks passed").waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls.at(-1)), {
    kind: "push",
    id: "api-server",
    workspace: "default",
  });
  await button("Host settings").click();
  await button("Collapse output").click();
  await page.getByText("Template build history is unavailable.").waitFor();
  assert.deepEqual(errors, []);
});

async function updatePage(t: TestContext, initial: Update) {
  const { page, errors } = await inventoryPage(t);
  await page.addInitScript((initial) => {
    window.updateCalls = [];
    const { current } = initial;
    window.updates = {
      mounted: async () => initial,
      subscribe: (notify) => {
        window.publishUpdate = notify;
        return () => {};
      },
      later: async () => {
        window.updateCalls.push("later");
        window.publishUpdate({ current, phase: "idle" });
      },
      check: async () => {
        window.updateCalls.push("check");
        window.publishUpdate({ current, phase: "available", tag: "v1.1.0" });
      },
      apply: async (tag) => {
        window.updateCalls.push(tag);
        window.publishUpdate({
          current,
          phase: "downloading",
          tag,
          percent: 42,
        });
      },
    };
  }, initial);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const dialog = page.getByRole("dialog", { name: "Desktop update available" });
  const calls = () => page.evaluate(() => window.updateCalls);
  t.after(() => assert.deepEqual(errors, []));
  return { page, dialog, calls };
}

test("desktop update at startup can be dismissed and offered again by a manual check", async (t) => {
  const { page, dialog, calls } = await updatePage(t, {
    current: "v1.0.0",
    phase: "available",
    tag: "v1.1.0",
  });
  await dialog.getByText(/Agent Sandbox v1.1.0/).waitFor();
  assert.match(
    await dialog.innerText(),
    /Restarting disconnects local sessions/,
  );
  assert.deepEqual(await calls(), []);
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await calls(), ["later"]);

  await page.getByRole("button", { name: "Host settings" }).click();
  await page.getByRole("button", { name: "Check for updates" }).click();
  await dialog.getByRole("button", { name: "Later" }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await calls(), ["later", "check", "later"]);

  await page.getByRole("button", { name: "Check for updates" }).click();
  await dialog.getByRole("button", { name: "Close dialog" }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await calls(), [
    "later",
    "check",
    "later",
    "check",
    "later",
  ]);
});

test("periodic desktop updates wait for active work and only install the confirmed version", async (t) => {
  const { page, dialog, calls } = await updatePage(t, {
    current: "v1.0.0",
    phase: "idle",
  });
  await page.evaluate(() => {
    window.sandbox.perform = () =>
      new Promise<{ ok: true }>((resolve) => {
        window.addEventListener("finish", () => resolve({ ok: true }), {
          once: true,
        });
      });
  });
  await page.getByRole("button", { name: "Stop", exact: true }).click();
  await page.locator("dialog button.primary").click();
  await page.evaluate(() =>
    window.publishUpdate({
      current: "v1.0.0",
      phase: "available",
      tag: "v1.1.0",
    }),
  );
  await page.getByRole("button", { name: "Update v1.1.0" }).click();
  assert.equal(await dialog.isVisible(), false);
  assert.ok(
    await page.getByRole("button", { name: "Update and restart" }).isDisabled(),
  );
  await page.getByRole("button", { name: /api-server development/ }).click();
  await page.evaluate(() => window.dispatchEvent(new Event("finish")));
  await dialog.waitFor();
  await page.mouse.click(5, 5);
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(await calls(), ["later"]);

  await page.evaluate(() =>
    window.publishUpdate({
      current: "v1.0.0",
      phase: "available",
      tag: "v1.2.0",
    }),
  );
  await dialog.getByText(/Agent Sandbox v1.2.0/).waitFor();
  assert.deepEqual(await calls(), ["later"]);
  await dialog.getByRole("button", { name: "Update and restart" }).click();
  const progress = page.getByRole("progressbar", {
    name: "Desktop update progress",
  });
  await progress.waitFor();
  await page.keyboard.press("Escape");
  assert.equal(await progress.getAttribute("value"), "42");
  const updating = page.getByRole("dialog", { name: "Updating Agent Sandbox" });
  await updating.getByText("Downloading v1.2.0 · 42%").waitFor();
  const bar = await progress.boundingBox();
  const frame = await updating.boundingBox();
  assert.ok(bar && frame && bar.width > frame.width * 0.85);
  assert.deepEqual(await calls(), ["later", "v1.2.0"]);
});

test("desktop update keeps controls locked when progress is indeterminate", async (t) => {
  const {
    page,
    dialog: offer,
    calls,
  } = await updatePage(t, {
    current: "v1.0.0",
    phase: "available",
    tag: "v1.1.0",
  });
  await offer.getByRole("button", { name: "Update and restart" }).click();
  const dialog = page.getByRole("dialog", { name: "Updating Agent Sandbox" });
  await dialog.getByText("Downloading v1.1.0 · 42%").waitFor();
  for (const [phase, message] of [
    ["downloading", "Downloading v1.1.0…"],
    ["verifying", "Verifying and unpacking v1.1.0…"],
    ["restarting", "Restarting into v1.1.0…"],
  ] as const) {
    await page.evaluate(
      (phase) =>
        window.publishUpdate({ current: "v1.0.0", tag: "v1.1.0", phase }),
      phase,
    );
    await dialog.getByText(message).waitFor();
    assert.equal(
      await dialog.getByRole("progressbar").getAttribute("value"),
      null,
    );
    for (const name of ["Close dialog", "Later", "Update and restart"]) {
      assert.ok(await dialog.getByRole("button", { name }).isDisabled());
    }
    await page.keyboard.press("Escape");
    await page.mouse.click(5, 5);
    assert.ok(await dialog.isVisible());
  }
  assert.deepEqual(await calls(), ["v1.1.0"]);
});

test("a desktop update waits for a pending secret save and the editor to close", async (t) => {
  const { page, dialog, calls } = await updatePage(t, {
    current: "v1.0.0",
    phase: "idle",
  });
  await page.evaluate(() => {
    window.sandbox.perform = async (action) =>
      action.kind === "bindings"
        ? { scope: action.scope, effective: true, secrets: [] }
        : { ok: true };
    window.secrets = {
      store: () =>
        new Promise<void>((resolve) => {
          window.addEventListener("finishSave", () => resolve(), {
            once: true,
          });
        }),
    };
  });
  await page.getByRole("button", { name: "Secrets", exact: true }).click();
  await page.getByRole("button", { name: "Add secret" }).click();
  await page.getByLabel("Secret value").fill("fixture only");
  await page.getByRole("button", { name: "Save secret" }).click();
  await page.getByRole("button", { name: "Saving…" }).waitFor();
  await page.evaluate(() =>
    window.publishUpdate({
      current: "v1.0.0",
      phase: "available",
      tag: "v1.1.0",
    }),
  );
  await page.locator("header").getByText("Update v1.1.0").waitFor();
  assert.equal(await dialog.isVisible(), false);
  assert.equal(await page.locator("dialog[open]").count(), 1);
  await page.evaluate(() => window.dispatchEvent(new Event("finishSave")));
  await dialog.getByText(/Agent Sandbox v1.1.0/).waitFor();
  assert.equal(
    await page.getByRole("dialog", { name: "Add secret" }).count(),
    0,
  );
  assert.deepEqual(await calls(), []);
});

test("a desktop update shows installation errors on the sandbox page and keeps check failures quiet", async (t) => {
  const { page, dialog, calls } = await updatePage(t, {
    current: "v1.0.0",
    phase: "available",
    tag: "v1.1.0",
  });
  await dialog.getByRole("button", { name: "Update and restart" }).click();
  await page.getByRole("progressbar").waitFor();
  await page.evaluate(() =>
    window.publishUpdate({
      current: "v1.0.0",
      phase: "failed",
      error: "Could not install the update.",
    }),
  );
  const failure = page.getByRole("dialog", { name: "Desktop update failed" });
  await failure.getByText("Could not install the update.").waitFor();
  await failure.getByRole("button", { name: "Dismiss" }).click();
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  assert.deepEqual(await calls(), ["v1.1.0"]);
  await page.evaluate(() =>
    window.publishUpdate({
      current: "v1.0.0",
      phase: "checking",
    }),
  );
  await page.evaluate(() =>
    window.publishUpdate({
      current: "v1.0.0",
      phase: "failed",
      error: "Could not check for updates.",
    }),
  );
  await page.getByRole("button", { name: "Host settings" }).click();
  await page.getByText("Could not check for updates.").waitFor();
  assert.equal(await page.locator("dialog[open]").count(), 0);
});

test("host shows independent template builds and refreshes them after a build", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1240, height: 830 },
  });
  page.setDefaultTimeout(4000);
  await page.addInitScript(
    ({ items, sample }) => {
      window.calls = [];
      const ubuntu = {
        distro: "ubuntu",
        name: "Ubuntu 24.04 LTS",
        upstream: { sha256: "a".repeat(64), checkedAt: "2026-05-20T00:00:00Z" },
      };
      const build = {
        templateVmName: "asb-sbx-template-123456",
        builtAt: "2026-05-11T12:00:00Z",
        asbVersion: "0.3.1+6543210",
        baseImageHash: "A".repeat(64),
        contentHash: "c".repeat(64),
      };
      window.sandbox = {
        platform: "win32",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "repo", lastCommit: "abc" },
          agents: [],
          profiles: [],
          harnesses: [],
          baseImages: [
            { ...ubuntu, role: "sandbox", build },
            {
              ...ubuntu,
              role: "gateway",
              build: {
                ...build,
                templateVmName: "asb-gw-template-123456",
                baseImageHash: window.calls.length
                  ? build.baseImageHash
                  : "b".repeat(64),
              },
            },
            { distro: "kali", name: "Kali Linux (current)", role: "sandbox" },
          ],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async () => sample,
        perform: async (action, progress) => {
          window.calls.push(action);
          progress("Built templates");
          return { ok: true };
        },
        chooseDirectory: async () => undefined,
        copyText: async () => {},
        cancelReport: async () => {},
      };
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  await button("Host settings").click();
  await page.getByText("Sandbox · Ubuntu 24.04 LTS").waitFor();
  await page.getByText("Sandbox · Kali Linux (current)").waitFor();
  await page.getByText("No build recorded").waitFor();
  await page.getByText("Matched at last check").waitFor();
  await page.getByText("Update available at last check").waitFor();
  await page.getByText("Gateway · Ubuntu 24.04 LTS").click();
  await page.getByText("asb-gw-template-123456").waitFor();
  for (const hash of ["a", "b", "c"]) {
    await page.getByText(hash.repeat(64)).filter({ visible: true }).waitFor();
  }
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/base-images.png" });
  await page.setViewportSize({ width: 820, height: 700 });
  assert.ok(
    await page
      .locator(".base-images")
      .evaluate((el) => el.scrollWidth <= el.clientWidth),
  );
  await button("Build…").click();
  await page.getByLabel("Guest distribution").selectOption("ubuntu");
  await button("Build").click();
  await page.getByText("Matched at last check").nth(1).waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "build", distro: "ubuntu", nested: false, force: false },
  ]);
});
test("retry, stale selection and failed actions preserve the current sandbox", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(4500);
  await page.addInitScript(
    ({ items, sample }) => {
      let first = true;
      const api: Desktop = {
        copyText: async () => {},
        cancelReport: async () => {},
        platform: "linux",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "repo", lastCommit: "abc" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => {
          if (first) {
            first = false;
            throw Error("Connection lost");
          }
          return { sandboxes: items };
        },
        inspect: async ({ id }) => {
          if (id === items[0].id)
            await new Promise((resolve) =>
              window.addEventListener("finish", resolve, { once: true }),
            );
          return { ...sample, id };
        },
        chooseDirectory: async () => undefined,
        perform: async () => {
          throw Error("VM runtime not available");
        },
      };
      window.sandbox = api;
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.getByText("Connection lost").waitFor();
  await page.getByRole("button", { name: "Retry" }).click();
  await page.getByRole("button", { name: /docs-site/ }).click();
  await page.getByRole("heading", { name: "docs-site" }).waitFor();
  await page.evaluate(() => window.dispatchEvent(new Event("finish")));
  await page.getByRole("button", { name: "Check health" }).click();
  await page.getByText("VM runtime not available").waitFor();
  assert.equal(await page.locator("h1").innerText(), "docs-site");
});

test("resizing panes, streaming logs, collapse, and saved layout", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1160, height: 790 },
  });
  page.setDefaultTimeout(3500);
  await page.addInitScript(
    ({ items, sample }) => {
      window.sandbox = {
        copyText: async () => {},
        cancelReport: async () => {},
        platform: "win32",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "repo", lastCommit: "abc" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async () => sample,
        chooseDirectory: async () => undefined,
        perform: async (_action, progress) => {
          progress("Starting");
          await new Promise((resolve) =>
            window.addEventListener("stream", resolve, { once: true }),
          );
          progress("\nline\n".repeat(500));
          await new Promise((resolve) =>
            window.addEventListener("finish", resolve, { once: true }),
          );
          throw Error("Operation failed");
        },
      };
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const resize = async (name: string, dx: number, dy: number) => {
    const box = (await page.getByRole("separator", { name }).boundingBox())!;
    const x = box.x + box.width / 2;
    const y = box.y + box.height / 2;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await page.mouse.move(x + dx, y + dy, { steps: 4 });
    await page.mouse.up();
  };
  const width = () => page.locator("aside").evaluate((el) => el.clientWidth);
  const height = () =>
    page.locator(".output").evaluate((el) => el.clientHeight);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  const initial = await width();
  await resize("Resize navigation", 90, 0);
  assert.equal(await width(), initial + 90);
  await button("Stop").click();
  await page.locator("dialog button.primary").click();
  await page.getByText("Starting").waitFor();
  assert.equal(await button("Close output tab #1").count(), 0);
  const start = await height();
  await resize("Resize output", 0, -65);
  assert.equal(await height(), start + 65);
  await page.evaluate(() => window.dispatchEvent(new Event("stream")));
  await page.waitForFunction(() => {
    const log = document.querySelector("pre")!;
    return log.scrollHeight > log.clientHeight;
  });
  assert.equal(await height(), start + 65);
  await button("Collapse output").click();
  await page.evaluate(() => window.dispatchEvent(new Event("finish")));
  await page.locator(".output .status").getByText("Failed").waitFor();
  assert.ok((await height()) < 50);
  assert.equal(
    await page
      .locator(".output")
      .evaluate((el) => el.getBoundingClientRect().bottom),
    790,
  );
  await button("Expand output").click();
  await page.getByText("Operation failed").waitFor();
  assert.equal(await height(), start + 65);
  await button("Close output tab #1").click();
  assert.equal(await page.locator(".output-tabs").count(), 0);
  await page.reload();
  await button("Expand output").click();
  assert.equal(await height(), start + 65);
  assert.equal(await width(), initial + 90);
  await page
    .getByRole("separator", { name: "Resize output" })
    .press("ArrowDown");
  await page.waitForFunction(
    (h) => document.querySelector(".output")!.clientHeight === h,
    start + 55,
  );
  await page.setViewportSize({ width: 820, height: 600 });
  await page.waitForFunction(
    () => document.querySelector("aside")!.clientWidth <= 230,
  );
  await page.setViewportSize({ width: 1160, height: 790 });
  await page.waitForFunction(
    (w) => document.querySelector("aside")!.clientWidth === w,
    initial + 90,
  );
});

test("output follows the selected sandbox and host without losing earlier runs", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(3500);
  await page.addInitScript(
    ({ items, sample }) => {
      let count = 0;
      window.sandbox = {
        copyText: async () => {},
        cancelReport: async () => {},
        platform: "linux",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "example", lastCommit: "123" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async ({ id }) => ({
          ...sample,
          id,
          vms: {
            sandbox: { ...sample.vms.sandbox, state: "Stopped" },
            gateway: { ...sample.vms.gateway, state: "Stopped" },
          },
        }),
        chooseDirectory: async () => undefined,
        perform: async (action, progress) => {
          progress(
            "Run " + ++count + " for " + ("id" in action ? action.id : "host"),
          );
          return { ok: true };
        },
      };
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const click = (name: string | RegExp) =>
    page.getByRole("button", { name, exact: typeof name === "string" }).click();
  const log = (s: string) =>
    page.locator("#operation-log").filter({ hasText: s }).waitFor();
  await click("Manage");
  assert.ok(
    await page.getByRole("button", { name: "Resize", exact: true }).isEnabled(),
  );
  await click("Start");
  await log("Run 1 for api-server");
  await click("Start");
  await log("Run 2 for api-server");
  await click(/docs-site/);
  await click("Start");
  await log("Run 3 for docs-site");
  await click("Configuration");
  await click("Pull");
  await page.locator("dialog button.primary").click();
  await log("Run 4 for host");
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/output-tabs.png" });
  const tabs = page.getByRole("group", { name: "Output tabs" });
  assert.equal(
    await tabs.getByRole("button", { name: /^Close output tab #/ }).count(),
    4,
  );
  await click(/docs-site development/);
  await log("Run 3 for docs-site");
  await click(/api-server development/);
  await log("Run 2 for api-server");
  await click(/#1 api-server/);
  await log("Run 1 for api-server");
  await click("Close output tab #3");
  assert.equal(await tabs.getByText(/#3 docs-site/).count(), 0);
  await log("Run 1 for api-server");
  await click("Close output tab #1");
  await log("Run 2 for api-server");
  await click("Host settings");
  await log("Run 4 for host");
});

test("gateway traffic, effective bindings and software review stay inside the desktop", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(3500);
  await page.addInitScript(
    ({ items, sample }) => {
      window.calls = [];
      let stop: () => void;
      window.sandbox = {
        platform: "win32",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "local", lastCommit: "abc" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async () => sample,
        chooseDirectory: async () => undefined,
        copyText: async () => {},
        cancelReport: async () => {
          stop();
          document.body.dataset.cancelled = "true";
        },
        perform: async (action, progress) => {
          window.calls.push(action);
          if (action.kind === "gatewayLogs") {
            progress({
              line: "1697779200.123 10.42.5.10 TCP_TUNNEL/200 403 CONNECT allowed.example:443 -",
              traffic: {
                timestamp: 1697779200.123,
                client: "10.42.5.10",
                result: "TCP_TUNNEL/200",
                bytes: "403",
                method: "CONNECT",
                destination: "allowed.example:443",
                denied: false,
                success: true,
              },
            });
            progress({
              line: "1697779200.124 10.42.5.10 TCP_DENIED/403 0 CONNECT blocked.example:443 -",
              traffic: {
                timestamp: 1697779200.124,
                client: "10.42.5.10",
                result: "TCP_DENIED/403",
                bytes: "0",
                method: "CONNECT",
                destination: "blocked.example:443",
                denied: true,
                success: false,
              },
            });
            window.addEventListener(
              "traffic",
              () =>
                progress({
                  line: "1697779200.125 10.42.5.10 NONE_NONE/500 0 GET next.example -",
                  traffic: {
                    timestamp: 1697779200.125,
                    client: "10.42.5.10",
                    result: "NONE_NONE/500",
                    bytes: "0",
                    method: "GET",
                    destination: "next.example",
                    denied: true,
                    success: false,
                  },
                }),
              { once: true },
            );
            await new Promise<void>((done) => {
              stop = done;
            });
            return { ok: true };
          }
          if (action.kind === "bindings")
            return {
              scope: "api-server",
              effective: true,
              secrets: [
                {
                  logicalName: "GitHub",
                  bindings: [
                    {
                      targetHostPattern: "api.github.com",
                      headerName: "Authorization",
                      scheme: "Bearer",
                      source: "global",
                    },
                  ],
                },
              ],
            };
          if (action.kind === "checkUpdates" || action.kind === "applyUpdates")
            return {
              plan: "a".repeat(64),
              tools: [
                {
                  name: "agent codex",
                  installed: "1.2",
                  available: "1.3",
                  source: "npm:codex",
                  pin: "none",
                  busy: "",
                  restart: "none",
                  action: "update",
                  ready: true,
                  result:
                    action.kind === "applyUpdates" ? "updated" : undefined,
                },
              ],
            };
          return {
            vms: [],
            checks: [
              { name: "Connected", pass: true, detail: "" },
              { name: "Timeout", pass: false, detail: "" },
            ],
            warnings: [],
          };
        },
      };
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const click = (name: string) =>
    page.getByRole("button", { name, exact: true }).click();
  await click("Check health");
  await page.getByLabel("Passed").waitFor();
  await click("Done");
  await click("Network");
  await page.getByText("profiles/development/ports.json").waitFor();
  await page.getByText("*.githubusercontent.com").waitFor();
  await page.getByText("host.agent-sbx.internal").waitFor();
  await page.getByText("api.anthropic.com").waitFor();
  if (process.env.SCREENSHOTS) {
    await page
      .getByRole("heading", { name: "Allowed hosts" })
      .evaluate((e) =>
        e.closest("section")!.scrollIntoView({ block: "center" }),
      );
    await page.screenshot({ path: "../bin/allowed-hosts.png" });
  }
  const hosts = page.getByRole("searchbox", { name: "Filter allowed hosts" });
  await hosts.fill("8443");
  assert.equal(await page.locator(".allowed-hosts tbody tr").count(), 1);
  await page.getByText("packages.example.org").waitFor();
  await hosts.fill("UPDATES");
  await page.getByText("No matching hosts").waitFor();
  await click("Profile");
  await page.getByText("updates.example.org").waitFor();
  await hosts.fill("");
  assert.equal(await page.getByText("api.anthropic.com").count(), 0);
  await click("Live logs");
  await page.getByText("allowed.example:443").waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/network-logs.png" });
  await click("Denied only");
  await page.getByText("allowed.example:443").waitFor({ state: "hidden" });
  await click("Pause");
  await page.evaluate(() => window.dispatchEvent(new Event("traffic")));
  assert.equal(await page.getByText("next.example").count(), 0);
  await click("Resume");
  await page.getByText("next.example").waitFor();
  await page.getByRole("searchbox", { name: "Filter logs" }).fill("blocked");
  await page.getByText("next.example").waitFor({ state: "hidden" });
  await page.getByText("blocked.example:443").waitFor();
  await click("Close");
  await page.waitForFunction(() => document.body.dataset.cancelled === "true");
  await click("Secrets");
  await page.getByText("api.github.com").waitFor();
  await page.getByText("Authorization · Bearer").waitFor();
  await page.getByText("Inherited", { exact: true }).waitFor();
  assert.equal(await page.getByText("Host sign-in").count(), 0);
  assert.equal(
    await page.getByRole("button", { name: "Remove", exact: true }).count(),
    0,
  );
  await click("Manage");
  await click("Check for updates");
  await page.getByText("agent codex").waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/software-preview.png" });
  assert.equal(
    await page.evaluate(() => window.calls.at(-1)?.kind),
    "checkUpdates",
  );
  await click("Apply 1 change");
  await page.getByText("updated", { exact: true }).waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls.at(-1)), {
    kind: "applyUpdates",
    id: "api-server",
    plan: "a".repeat(64),
  });
  await click("Done");
  assert.equal(await page.locator(".output-tabs").count(), 0);
});

test("prefilled choices show all options on each open and filter only new typing", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 820, height: 600 } });
  page.setDefaultTimeout(3500);
  await page.addInitScript(() => {
    window.sandbox = {
      platform: "win32",
      catalog: async () => ({
        defaultSizing: {
          cpus: 4,
          memoryBytes: 0,
          diskBytes: 0,
          workspaceDiskBytes: 0,
        },
        profileDistros: {},
        builtDistros: ["ubuntu"],
        repository: { url: "local", lastCommit: "abc" },
        profiles: ["agent", "development"],
        agents: [
          "claude",
          "claudelocal",
          "codex",
          "dsh",
          "octopus",
          "octopusopencode",
          "opencode",
        ],
        harnesses: [],
      }),
      list: async () => ({ sandboxes: [] }),
      inspect: async () => {
        throw Error("no sandbox");
      },
      perform: async () => ({ ok: true }),
      chooseDirectory: async () => undefined,
      copyText: async () => {},
      cancelReport: async () => {},
    };
  });
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.locator("aside .new").click();
  const agent = page.getByRole("combobox", { name: "Agent", exact: true });
  const options = page.getByRole("dialog").getByRole("option");
  await agent.click();
  assert.equal(await agent.inputValue(), "claude");
  assert.equal(await options.count(), 7);
  assert.ok(
    await page
      .getByRole("listbox")
      .evaluate((el) => el.scrollHeight <= el.clientHeight),
  );
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/choices.png" });
  await agent.pressSequentially("cod");
  assert.deepEqual(await options.allTextContents(), [
    "codex",
    "octopusopencode",
    "opencode",
  ]);
  await agent.press("ArrowDown");
  await agent.press("Enter");
  assert.equal(await agent.inputValue(), "codex");
  await agent.click();
  assert.equal(await options.count(), 7);
  await options.last().click();
  assert.equal(await agent.inputValue(), "opencode");
  const profile = page
    .getByRole("dialog")
    .getByRole("combobox", { name: "Profile" });
  await profile.click();
  assert.equal(await options.count(), 2);
  await profile.fill("dev");
  await profile.press("Escape");
  assert.equal(await profile.inputValue(), "agent");
  assert.ok(await page.locator("dialog").isVisible());
});

test("launch, monitor, open and disconnect harnesses across sandboxes", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(4000);
  await page.addInitScript(
    ({ items, sample }) => {
      window.sandbox = {
        platform: "win32",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "local", lastCommit: "abc" },
          profiles: [],
          agents: [],
          harnesses: ["dsh", "orchestrator"],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async ({ id }) => ({ ...sample, id }),
        chooseDirectory: async () => undefined,
        copyText: async () => {},
        cancelReport: async () => {},
        perform: async () => {
          throw Error("unexpected foreground operation");
        },
      };
      type Session = import("../src/service.ts").HarnessSession;
      let sessions: Session[] = [];
      let send: (s: Session[]) => void;
      let installed = false;
      window.harnesses = {
        orchestratorInstalled: async () => installed,
        list: async () => sessions,
        subscribe: (listener) => {
          send = listener;
          return () => {};
        },
        command: async ({ kind, id, harness }) => {
          const previous = sessions.find(
            (s) => s.id === id && s.harness === harness,
          );
          if (kind === "start") {
            const s: Session = {
              id,
              harness,
              phase: "Starting",
              progress: [
                "[network] Activating networks",
                "[harness] installing " + harness,
              ],
            };
            sessions = [...sessions, s];
            window.addEventListener(
              "ready",
              () => {
                sessions = sessions.map((item) =>
                  item === s
                    ? {
                        ...item,
                        phase: "Running",
                        guestPort: harness === "orchestrator" ? 3011 : 3080,
                        address:
                          harness === "orchestrator"
                            ? "http://127.0.0.1:18999"
                            : "http://127.0.0.1:3080",
                        pairing: harness === "orchestrator",
                      }
                    : item,
                );
                send(sessions);
              },
              { once: true },
            );
          } else if (kind === "installOrchestrator") installed = true;
          else if (kind === "disconnect")
            sessions = sessions.map((s) =>
              s === previous
                ? { ...s, phase: "Disconnected", address: undefined }
                : s,
            );
          else if (
            kind === "open" ||
            kind === "copyCode" ||
            kind === "openOrchestrator"
          )
            document.body.dataset.request = kind + "/" + id + "/" + harness;
          send(sessions);
        },
      };
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const click = (name: string) =>
    page.getByRole("button", { name, exact: true }).click();
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/launch-header.png" });
  await click("Launch harness");
  const picker = page.getByRole("dialog", {
    name: "Launch harness · api-server",
  });
  const install = picker.getByRole("button", {
    name: "Install Agent Orchestrator Desktop",
  });
  await install.waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/ao-install.png" });
  await install.click();
  await picker.getByText(/Desktop installed/).waitFor();
  assert.equal(
    await picker.getByText("Open in Agent Orchestrator Desktop").count(),
    0,
  );
  const row = picker.locator(".harness").filter({ hasText: "dsh" });
  await row.getByRole("button", { name: "Launch", exact: true }).click();
  await row.getByText("Starting", { exact: true }).waitFor();
  await click("Close");
  await click("Workspaces");
  await page.getByRole("button", { name: "New workspace" }).waitFor();
  assert.equal(await page.locator("article .harness").count(), 0);
  await click("Harnesses");
  const dsh = page.locator("article .harness").filter({ hasText: "dsh" });
  const ao = page
    .locator("article .harness")
    .filter({ hasText: "orchestrator" });
  await dsh.getByText("Starting", { exact: true }).waitFor();
  await dsh.locator("summary").click();
  await dsh
    .locator("pre")
    .getByText(/Activating networks/)
    .waitFor();
  await page.evaluate(() => window.dispatchEvent(new Event("ready")));
  await dsh.getByText("Running", { exact: true }).waitFor();
  await dsh.getByText("http://127.0.0.1:3080").click();
  assert.equal(
    await page.evaluate(() => document.body.dataset.request),
    "open/api-server/dsh",
  );
  await ao.getByText("Launch", { exact: true }).click();
  await ao.getByText("Starting", { exact: true }).waitFor();
  if (process.env.SCREENSHOTS) {
    await page.locator(".tunnel-note").scrollIntoViewIfNeeded();
    await page.screenshot({ path: "../bin/harnesses.png" });
  }
  await page.evaluate(() => window.dispatchEvent(new Event("ready")));
  await click("Launch harness");
  const open = picker.getByRole("button", {
    name: "Open in Agent Orchestrator Desktop",
  });
  await open.waitFor();
  assert.equal(await picker.getByRole("button", { name: /18999/ }).count(), 0);
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/ao-open.png" });
  await open.click();
  assert.equal(
    await page.evaluate(() => document.body.dataset.request),
    "openOrchestrator/api-server/orchestrator",
  );
  await picker.getByRole("button", { name: "Close", exact: true }).click();
  await click("Copy pairing code");
  assert.equal(
    await page.evaluate(() => document.body.dataset.request),
    "copyCode/api-server/orchestrator",
  );
  await page.getByRole("button", { name: /docs-site/ }).click();
  await page.getByRole("heading", { name: "docs-site" }).waitFor();
  await click("Launch harness");
  const other = page.getByRole("dialog", {
    name: "Launch harness · docs-site",
  });
  await other.getByText("orchestrator", { exact: true }).waitFor();
  assert.equal(await other.getByText("Running", { exact: true }).count(), 0);
  await click("Close");
  await click("Harnesses · 2");
  const dialog = page.getByRole("dialog", { name: "Harness sessions" });
  await dialog.getByText("api-server · dsh").waitFor();
  await dialog
    .locator(".harness")
    .filter({ hasText: "dsh" })
    .getByText("Disconnect", { exact: true })
    .click();
  await dialog.getByText("Disconnected", { exact: true }).waitFor();
  await dialog.getByText("Running", { exact: true }).waitFor();
  await click("Close");
  await page.getByRole("button", { name: "Harnesses · 1" }).waitFor();
  assert.equal(await page.locator(".output-tabs").count(), 0);
});

const githubBindings = [
  "api.github.com",
  "uploads.github.com",
  "github.com",
  "codeload.github.com",
].map((targetHostPattern, i) => ({
  targetHostPattern,
  scheme: i < 2 ? "token" : "basic",
  basicUsername: i < 2 ? undefined : "x-access-token",
  headerName: "Authorization",
}));

for (const scope of ["global", "api-server"]) {
  test(`pushing secrets to ${scope} makes no follow-up CLI calls`, async (t) => {
    const { page } = await inventoryPage(t);
    await page.goto(new URL("../dist/index.html", import.meta.url).href);
    await page.getByRole("heading", { name: "api-server" }).waitFor();
    await page.evaluate(() => {
      window.invocations = [];
      const api = window.sandbox;
      const { catalog, list, inspect } = api;
      api.catalog = () => {
        window.invocations.push("catalog");
        return catalog({});
      };
      api.list = () => {
        window.invocations.push("list");
        return list({});
      };
      api.inspect = (id) => {
        window.invocations.push("inspect");
        return inspect(id);
      };
      api.perform = async (action, progress) => {
        window.invocations.push(action.kind);
        if (action.kind === "bindings")
          return {
            scope: action.scope,
            effective: action.scope !== "global",
            secrets: [],
          };
        if (action.kind === "authStatus")
          return {
            providers: [
              { provider: "claude", configured: false },
              { provider: "codex", configured: false },
            ],
          };
        if (action.kind !== "pushSecrets") throw Error("Unexpected action");
        await new Promise((resolve) =>
          window.addEventListener("finishPush", resolve, { once: true }),
        );
        if (action.scope !== "global") throw Error("Sandbox push failed");
        progress("Global push succeeded");
        return { ok: true };
      };
    });
    const global = scope === "global";
    const button = (name: string) =>
      page.getByRole("button", { name, exact: true });
    await button(global ? "Global secrets" : "Secrets").click();
    await page.getByText("No secrets in this scope.").waitFor();
    await page.evaluate(() => {
      window.invocations = [];
    });
    const push = button(
      global ? "Push to all running sandboxes" : "Push to sandbox",
    );
    await push.click();
    await page.getByText("Waiting for output…").waitFor();
    assert.ok(await push.isDisabled());
    await page.evaluate(() => {
      window.dispatchEvent(new Event("focus"));
      window.dispatchEvent(new Event("finishPush"));
    });
    await page
      .getByText(global ? "Global push succeeded" : "Sandbox push failed")
      .waitFor();
    await push.click({ trial: true });
    assert.deepEqual(await page.evaluate(() => window.invocations), [
      "pushSecrets",
    ]);
  });
}

test("manage global and sandbox secrets without logging values or removing inherited credentials", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1240, height: 830 },
  });
  page.setDefaultTimeout(4000);
  await page.addInitScript(
    ({ items, sample, githubBindings }) => {
      window.calls = [];
      window.secrets = {
        store: async (target, value) => {
          if (value !== "fixture only")
            throw Error("Expected a synthetic secret");
          document.body.dataset.target = JSON.stringify(target);
        },
      };
      window.sandbox = {
        platform: "linux",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "owner/config", lastCommit: "test" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async ({ id }) => ({ ...sample, id }),
        copyText: async () => {},
        cancelReport: async () => {},
        chooseDirectory: async () => undefined,
        perform: async (action, progress) => {
          window.calls.push(action);
          if (action.kind === "authStatus")
            return {
              providers: [
                {
                  provider: "claude",
                  configured: true,
                  accessExpires: "2027-01-01T10:00:00Z",
                  loginEnds: "2027-02-01T10:00:00Z",
                },
                { provider: "codex", configured: false },
              ],
              renewal: {
                running: false,
                pid: 0,
                stopping: false,
                error:
                  "Claude: login expired\r\nCodex: refresh failed\r\nOAuth access-token deployment to docs-site failed",
              },
            };
          if (action.kind === "pushSecrets") {
            progress("Refreshed " + action.scope);
            return { ok: true };
          }
          if (action.kind !== "bindings") return { ok: true };
          const global = action.scope === "global";
          return {
            scope: action.scope,
            effective: !global,
            secrets: [
              {
                logicalName: "github-token",
                bindings: githubBindings.map((binding) => ({
                  ...binding,
                  source: "global",
                })),
              },
              {
                logicalName: "registry-token",
                bindings: [
                  {
                    targetHostPattern: "registry.example.org",
                    targetPort: 8443,
                    scheme: "bearer",
                    headerName: "Authorization",
                    source: global ? "global" : "sandbox",
                  },
                ],
              },
            ],
          };
        },
      };
    },
    { items, sample, githubBindings },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const click = (name: string) =>
    page.getByRole("button", { name, exact: true }).click();
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  assert.deepEqual(await page.locator("aside .host").allTextContents(), [
    "Global secrets",
    "Configuration",
    "Host settings",
  ]);
  await click("Host settings");
  await page.getByText("Maintenance").waitFor();
  assert.equal(await page.getByText("Host sign-in").count(), 0);
  await click("Global secrets");
  await page.getByText("registry.example.org:8443").waitFor();
  await page.getByText("Host sign-in").waitFor();
  const row = (name: string) =>
    page.locator(".row").filter({ has: page.getByText(name, { exact: true }) });
  await row("Claude")
    .getByText(/Configured · Access expires .* · Login ends/)
    .waitFor();
  await row("Codex").getByText("Not configured").waitFor();
  await row("Gateway renewal")
    .getByText("stopped (run asb auth ensure-renewal)")
    .waitFor();
  const renewal = await row("Gateway renewal").innerText();
  assert.match(renewal, /Renewal: Claude: login expired/);
  assert.match(renewal, /Codex: refresh failed/);
  assert.match(renewal, /OAuth access-token deployment to docs-site failed/);
  assert.equal(await page.getByText("Check status").count(), 0);
  assert.equal(await page.locator("dialog, .output-tabs").count(), 0);
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/global-secrets.png" });
  await click("Push to all running sandboxes");
  await page.getByText("Refreshed global").waitFor();
  await click("Add secret");
  await page.getByLabel("GitHub owner (optional)").fill("Acme-Team");
  const input = page.getByLabel("Secret value");
  assert.equal(await input.getAttribute("type"), "password");
  await input.fill("fixture only");
  await click("Save secret");
  await page.getByText("Secret saved in global.").waitFor();
  const target = () =>
    page.evaluate(() => JSON.parse(document.body.dataset.target!));
  assert.deepEqual(await target(), {
    scope: "global",
    binding: { preset: "gh:acme-team" },
  });
  await page.locator(".list button").first().click();
  await click("Secrets");
  await page.getByText("Inherited", { exact: true }).waitFor();
  assert.equal(await page.getByText("Host sign-in").count(), 0);
  assert.equal(
    await page.getByRole("button", { name: "Remove", exact: true }).count(),
    1,
  );
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/sandbox-secrets.png" });
  await page.setViewportSize({ width: 820, height: 600 });
  await click("Replace");
  assert.equal(await input.inputValue(), "");
  assert.equal(
    await page.getByLabel("Exact host and optional port").inputValue(),
    "registry.example.org:8443",
  );
  await input.fill("fixture only");
  await click("Replace secret");
  await page.getByText("Secret saved in api-server.").waitFor();
  assert.deepEqual(await target(), {
    scope: "api-server",
    binding: {
      name: "registry-token",
      host: "registry.example.org:8443",
      header: "Authorization",
      scheme: "bearer",
    },
  });
  await click("Push to sandbox");
  await page.getByText("Refreshed api-server").waitFor();
  await click("Remove");
  await page.getByText("Remove registry-token from api-server?").waitFor();
  await click("Remove secret");
  await page.getByText("Done", { exact: true }).first().waitFor();
  const actions = await page.evaluate(() => window.calls);
  assert.ok(
    actions.some(
      (a) =>
        a.kind === "removeSecret" &&
        a.scope === "api-server" &&
        a.name === "registry-token",
    ),
  );
  assert.deepEqual(
    actions.filter((a) => a.kind === "pushSecrets"),
    [
      { kind: "pushSecrets", scope: "global" },
      { kind: "pushSecrets", scope: "api-server" },
    ],
  );
  assert.ok(!JSON.stringify(actions).includes("fixture only"));
  assert.ok(
    !(await page.locator("body").textContent())?.includes("fixture only"),
  );
});

test("host sign-in retries inline and refreshes after terminal login and confirmed logout", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 820, height: 600 } });
  page.setDefaultTimeout(4000);
  await page.addInitScript(() => {
    let first = true;
    let configured = false;
    window.calls = [];
    window.sandbox = {
      platform: "linux",
      catalog: async () => ({
        defaultSizing: {
          cpus: 4,
          memoryBytes: 0,
          diskBytes: 0,
          workspaceDiskBytes: 0,
        },
        profileDistros: {},
        builtDistros: ["ubuntu"],
        repository: null,
        profiles: [],
        agents: [],
        harnesses: [],
      }),
      list: async () => ({ sandboxes: [] }),
      inspect: async () => {
        throw Error("No sandbox");
      },
      copyText: async () => {},
      cancelReport: async () => {},
      chooseDirectory: async () => undefined,
      perform: async (action, progress) => {
        window.calls.push(action);
        if (action.kind === "bindings")
          return { scope: action.scope, effective: false, secrets: [] };
        if (action.kind === "login") {
          window.addEventListener(
            "authorized",
            () => {
              configured = true;
            },
            { once: true },
          );
          return { launched: true };
        }
        if (action.kind === "logout") {
          configured = false;
          return { ok: true };
        }
        if (first) {
          first = false;
          throw Error("Cannot read host login");
        }
        return {
          providers: [
            { provider: "claude", configured: false },
            {
              provider: "codex",
              configured,
              accessExpires: configured ? "2027-01-01T10:00:00Z" : undefined,
            },
          ],
          renewal: configured
            ? { running: true, stopping: false, pid: 42 }
            : undefined,
        };
      },
    };
  });
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.getByText("Global secrets", { exact: true }).click();
  await page.getByRole("alert").getByText("Cannot read host login").waitFor();
  await page.getByText("No secrets in this scope.").waitFor();
  assert.ok(
    await page
      .getByRole("button", { name: "Push to all running sandboxes" })
      .isEnabled(),
  );
  assert.ok(await page.getByRole("button", { name: "Add secret" }).isEnabled());
  await page.getByRole("button", { name: "Retry" }).click();
  const codex = page
    .locator(".row")
    .filter({ has: page.getByText("Codex", { exact: true }) });
  await codex.getByText("Not configured").waitFor();
  await codex.getByText("Sign in ↗").click();
  await page.getByText("Terminal launched.").waitFor();
  await page.evaluate(() => {
    window.dispatchEvent(new Event("authorized"));
    window.dispatchEvent(new Event("focus"));
  });
  await codex.getByText(/Configured · Access expires/).waitFor();
  await page.getByText("running (PID 42)").waitFor();
  await codex.getByText("Sign out").click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Sign out" })
    .click();
  await codex.getByText("Not configured").waitFor();
  assert.equal(await page.getByText("Gateway renewal").count(), 0);
  assert.deepEqual(
    await page.evaluate(() =>
      window.calls.filter((a) => a.kind === "login" || a.kind === "logout"),
    ),
    [
      { kind: "login", provider: "codex" },
      { kind: "logout", provider: "codex" },
    ],
  );
});

async function configurationPage(t: TestContext, sandboxes = items) {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1260, height: 820 },
  });
  page.setDefaultTimeout(4000);
  await page.addInitScript(
    ({ items, sample }) => {
      const repository = {
        url: "https://github.com/acme/sandbox-config",
        lastCommit: "a".repeat(40),
      };
      window.calls = [];
      window.sandbox = {
        platform: "linux",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository,
          profiles: ["development", "research"],
          agents: ["claude", "codex"],
          harnesses: ["dsh"],
        }),
        list: async () => ({ sandboxes: items }),
        inspect: async ({ id }) => ({
          ...sample,
          id,
          profile: items.find((item) => item.id === id)!.profile,
        }),
        perform: async (action, progress) => {
          window.calls.push(action);
          return { ok: true };
        },
        chooseDirectory: async () => undefined,
        copyText: async () => {},
        cancelReport: async () => {},
      };
      const profile = "profiles/development/profile.json";
      const files = {
        [profile]: JSON.stringify(
          {
            distro: "ubuntu",
            injectGitCredentials: true,
            globalAgents: { claude: "claude", codex: "codex", dsh: "dsh" },
            futureField: { extra: true },
          },
          null,
          2,
        ),
        "profiles/development/ports.json": JSON.stringify(
          {
            networkAllow: { tools: ["example.org", "registry.npmjs.org"] },
            hostServices: [],
          },
          null,
          2,
        ),
        "profiles/research/profile.json": "{}",
        "profiles/research/ports.json": "{}",
        "agents/claude/agent.json": "{}",
        "agents/codex/agent.json": "{}",
        "harnesses/dsh/harness.json": "{}",
        "harnesses/dsh/config/profiles/web/package.json": "{}",
      };
      window.configuration = {
        documents: async () => ({
          repository: "acme/sandbox-config",
          base: repository.lastCommit,
          files,
          mode: document.body.dataset.readonly ? "readonly" : "github",
          reason: "A writable repository is required to manage configuration.",
        }),
        mergeStatus: async (input) => ({
          ...input,
          merged: true,
          commit: "c".repeat(40),
        }),
        publish: async (change) => {
          document.body.dataset.published = JSON.stringify(change);
          const merged = !!document.body.dataset.merge;
          if (merged) {
            Object.assign(files, change.files);
            repository.lastCommit = "b".repeat(40);
          }
          return {
            merged,
            commit: "b".repeat(40),
            url: "https://github.com/acme/sandbox-config/pull/23",
            note: merged ? undefined : "Merge manually, then pull and apply.",
          };
        },
        apply: async (request) => {
          document.body.dataset.request = JSON.stringify(request);
          document.body.dataset.applied = request.base;
          return {
            commit: "b".repeat(40),
            sandboxes: [
              { id: "api-server", status: "Applied" },
              { id: "docs-site", status: "Failed", error: "Gateway offline" },
              { id: "playground", status: "Skipped" },
            ],
          };
        },
        open: async () => {},
      };
    },
    { items: sandboxes, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  return { page, click: (name: string) => button(name).click(), button };
}

test("Network opens the exact ports file and preserves configuration drafts", async (t) => {
  const { page, click } = await configurationPage(t);
  const ports = "profiles/development/ports.json";
  const sandbox = page.getByRole("button", { name: /api-server development/ });
  const search = page.getByLabel("Filter configuration files");
  await click("Network");
  await page.getByRole("button", { name: ports }).press("Enter");
  await click("Raw JSON");
  const raw = page.getByRole("textbox", { name: "Raw JSON" });
  const draft = (await raw.inputValue()).replace(
    "example.org",
    "edited.example.org",
  );
  assert.match(draft, /edited.example.org/);
  await raw.fill(draft);
  await search.fill("codex");
  await page.getByTitle("agents/codex/agent.json").click();
  await raw.fill('{"other":true}');
  await page.getByRole("button", { name: /playground research/ }).click();
  await click("Network");
  await click("profiles/research/ports.json");
  assert.equal(await search.inputValue(), "");
  assert.equal(await raw.inputValue(), "{}");
  await sandbox.click();
  await click("Network");
  await click(ports);
  assert.equal(await search.inputValue(), "");
  assert.equal(
    await page.getByTitle(ports).getAttribute("aria-current"),
    "true",
  );
  assert.equal(await raw.inputValue(), draft);
  await click("Review changes · 2");
  const review = page.getByRole("dialog");
  await review.getByText(/edited.example.org/).waitFor();
  await review.getByText(/"other":true/).waitFor();
});

test("configuration links stay disabled through repository change and catalog reload", async (t) => {
  const { page, click, button } = await configurationPage(t);
  const path = "profiles/development/ports.json";
  await click("Configuration");
  await page.evaluate((path) => {
    const api = window.sandbox;
    const catalog = api.catalog;
    const waitFor = (event: string) =>
      new Promise<void>((resolve) =>
        window.addEventListener(event, () => resolve(), { once: true }),
      );
    api.perform = async (action) => {
      if (action.kind !== "configure") throw Error("Expected configure");
      await waitFor("finishClone");
      const reload = waitFor("finishReload");
      api.catalog = async () => {
        await reload;
        const previous = await catalog({});
        return {
          ...previous,
          repository: { url: action.repository, lastCommit: "b".repeat(40) },
        };
      };
      const { files } = await window.configuration.documents({});
      delete files[path];
      return { ok: true };
    };
  }, path);
  await click("Change repository");
  await page.getByLabel("Configuration repository").fill("acme/other");
  await click("Connect");
  await page.getByRole("button", { name: /api-server development/ }).click();
  await click("Network");
  const link = button(path);
  assert.ok(await link.isDisabled());
  await link.evaluate((element: HTMLButtonElement) => element.click());
  await page.evaluate(() => window.dispatchEvent(new Event("finishClone")));
  await page.getByTitle("Connect configuration · Done").waitFor();
  assert.ok(await link.isDisabled());
  await page.evaluate(() => window.dispatchEvent(new Event("finishReload")));
  await page.locator('button[aria-label="Refresh"]:enabled').waitFor();
  assert.equal(await page.locator(".config-document").count(), 0);
  assert.ok(await link.isEnabled());
  await link.click();
  await page.getByRole("alert").getByText(path).waitFor();
});

test("a missing network file never opens a different profile for editing", async (t) => {
  const { page, click } = await configurationPage(t);
  await page.evaluate(async () => {
    const { files } = await window.configuration.documents({});
    delete files["profiles/development/ports.json"];
  });
  await click("Network");
  await click("profiles/development/ports.json");
  const alert = page.getByRole("alert");
  await alert.waitFor();
  assert.match(
    await alert.innerText(),
    /profiles\/development\/ports.json is unavailable/,
  );
  assert.equal(await page.locator(".config-document").count(), 0);
  await page.getByTitle("profiles/research/ports.json").click();
  await click("Raw JSON");
});

test("setup links offer matching profiles and open a unique file read-only", async (t) => {
  const { page, click } = await configurationPage(t, []);
  await click("profile.json");
  await page.getByText(/Choose a profile’s/).waitFor();
  assert.deepEqual(
    await page
      .locator(".config-files button")
      .evaluateAll((buttons) => buttons.map((b) => b.getAttribute("title"))),
    ["profiles/development/profile.json", "profiles/research/profile.json"],
  );
  await click("Get started");
  await page.evaluate(async () => {
    document.body.dataset.readonly = "true";
    const { files } = await window.configuration.documents({});
    delete files["profiles/development/ports.json"];
    files["profiles/development/extra/ports.json"] = "{}";
  });
  await click("ports.json");
  await click("Raw JSON");
  assert.equal(
    await page
      .getByTitle("profiles/research/ports.json")
      .getAttribute("aria-current"),
    "true",
  );
  assert.ok(
    !(await page.getByRole("textbox", { name: "Raw JSON" }).isEditable()),
  );
});

test("a configuration draft blocks repository changes in setup and error recovery", async (t) => {
  const { page, click, button } = await configurationPage(t, []);
  await click("Configuration");
  await click("Edit configuration");
  const codex = page.getByLabel("codex", { exact: true });
  await codex.fill("local-codex");
  await click("Get started");
  assert.ok(await button("Change").isDisabled());
  await page.evaluate(() => {
    window.sandbox.list = async () => {
      throw Error("Cannot read inventory");
    };
  });
  await click("Refresh");
  await page.getByText("Cannot read inventory").waitFor();
  assert.ok(await button("Connect configuration").isDisabled());
  await click("Configuration");
  await click("Edit configuration");
  assert.equal(await codex.inputValue(), "local-codex");
  await click("Discard all");
  await click("Discard edits");
  await click("Get started");
  assert.ok(await button("Connect configuration").isEnabled());
});

test("a pending merge can be stopped after the configuration snapshot fails to load", async (t) => {
  const { page, click, button } = await configurationPage(t, []);
  await click("Configuration");
  await click("Edit configuration");
  await page.getByLabel("codex", { exact: true }).fill("local-codex");
  await click("Review changes · 1");
  await click("Open PR");
  await page.getByText(/Merge manually/).waitFor();
  await click("Get started");
  assert.ok(await button("Change").isDisabled());
  await click("Configuration");
  await page.evaluate(() => {
    window.configuration.documents = async () => {
      throw Error("Snapshot unavailable");
    };
  });
  await click("Edit configuration");
  await page.getByText(/Snapshot unavailable/).waitFor();
  await click("Back to configuration");
  assert.ok(await button("Pull").isDisabled());
  await click("Stop checking");
  assert.ok(await button("Pull").isEnabled());
  await click("Pull");
  await page.locator("dialog button.primary").click();
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "pullConfig" },
  ]);
  await click("Get started");
  await button("Change").click();
  await page.getByLabel("Configuration repository").waitFor();
});

test("configuration fields, raw edits, access checks, manual merge and rollout", async (t) => {
  const { page, click } = await configurationPage(t);
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  await click("Host settings");
  assert.equal(await page.getByText(/acme\/sandbox-config/).count(), 0);
  await click("Configuration");
  await page.getByText("development, research").waitFor();
  await page.getByText("claude, codex").waitFor();
  await page.getByText("dsh", { exact: true }).waitFor();
  assert.equal(await page.getByLabel("Filter configuration files").count(), 0);
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/config-overview.png" });
  const fitsWindow = () =>
    page
      .locator("article:visible")
      .evaluate((el) => el.scrollWidth <= el.clientWidth);
  await page.setViewportSize({ width: 820, height: 600 });
  assert.ok(await fitsWindow());
  await click("Change repository");
  await page.getByLabel("Configuration repository").waitFor();
  await click("Cancel");
  await click("Pull & apply");
  await click("Cancel");
  assert.equal(
    await page.evaluate(() => document.body.dataset.applied),
    undefined,
  );
  await click("Pull & apply");
  await click("Pull and apply");
  await page.getByText(/Gateway offline/).waitFor();
  assert.deepEqual(
    await page.evaluate(() => JSON.parse(document.body.dataset.request!)),
    { repository: "acme/sandbox-config", base: "" },
  );
  await click("Dismiss refresh results");
  await click("Edit configuration");
  await page.getByRole("checkbox", { name: "injectGitCredentials" }).uncheck();
  assert.ok(await fitsWindow());
  await page.setViewportSize({ width: 1260, height: 820 });
  await page.getByLabel("codex", { exact: true }).fill("local-codex");
  await click("Back to configuration");
  for (const name of [
    "Pull",
    "Pull & apply",
    "Change repository",
    "Disconnect",
  ])
    assert.ok(
      await page.getByRole("button", { name, exact: true }).isDisabled(),
    );
  await click("Host settings");
  await click("Configuration");
  await click("Edit configuration");
  assert.equal(
    await page.getByLabel("codex", { exact: true }).inputValue(),
    "local-codex",
  );
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/configuration.png" });
  await page.getByTitle("profiles/development/ports.json").click();
  await click("Raw JSON");
  const raw = page.getByRole("textbox", { name: "Raw JSON" });
  const value = await raw.inputValue();
  await raw.fill("{");
  assert.ok(
    await page.getByRole("button", { name: /Review changes/ }).isDisabled(),
  );
  const search = page.getByLabel("Filter configuration files");
  await search.fill("codex");
  await page.getByTitle("agents/codex/agent.json").click();
  await click("Fix profiles/development/ports.json");
  assert.equal(await search.inputValue(), "");
  assert.equal(await raw.inputValue(), "{");
  await raw.fill(value.replace("example.org", "api.example.org"));
  await click("Review changes · 2");
  await page.getByText(/local-codex/).waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/config-review.png" });
  await click("Commit and merge");
  await page.getByText(/Merge manually/).waitFor();
  await click("Back to configuration");
  assert.ok(
    await page
      .getByRole("button", { name: "Pull & apply", exact: true })
      .isDisabled(),
  );
  await click("Edit configuration");
  const state = await page.evaluate(() => ({ ...document.body.dataset }));
  assert.equal(state.applied, "");
  const sent = JSON.parse(state.published!);
  assert.equal(sent.merge, true);
  const profile = JSON.parse(sent.files["profiles/development/profile.json"]);
  assert.equal(profile.injectGitCredentials, false);
  assert.deepEqual(profile.futureField, { extra: true });
  await click("Check merge now");
  await page.waitForFunction(
    () => document.body.dataset.applied === "c".repeat(40),
  );
  await page.evaluate(() => (document.body.dataset.merge = "1"));
  await raw.fill(value.replace("example.org", "another.example.org"));
  await click("Review changes · 1");
  await click("Commit and merge");
  await page.getByText(/Gateway offline/).waitFor();
  assert.equal(
    await page.evaluate(() => document.body.dataset.applied),
    "b".repeat(40),
  );
  await click("Host settings");
  await page.evaluate(() => (document.body.dataset.readonly = "1"));
  await click("Configuration");
  await click("Edit configuration");
  await page.getByText(/writable repository/).waitFor();
  assert.ok(await raw.evaluate((el) => (el as HTMLTextAreaElement).readOnly));
  await click("Fields");
  assert.equal(
    await page.getByRole("button", { name: /Review changes/ }).count(),
    0,
  );
  assert.equal(
    await page.getByRole("button", { name: /Add field|Add item/ }).count(),
    0,
  );
});

async function firstRunPage(t: TestContext, agents = ["claude", "codex"]) {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1110, height: 780 },
  });
  page.setDefaultTimeout(4200);
  await page.addInitScript((agents) => {
    window.secrets = {
      store: async () => {
        document.body.dataset.stored = "yes";
      },
    };
    window.calls = [];
    window.sandbox = {
      copyText: async () => {},
      cancelReport: async () => {},
      platform: "win32",
      catalog: async () => ({
        defaultSizing: {
          cpus: 4,
          memoryBytes: 0,
          diskBytes: 0,
          workspaceDiskBytes: 0,
        },
        repository: localStorage.repo
          ? { url: localStorage.repo, lastCommit: "abc" }
          : null,
        profiles: ["development", "research"],
        profileDistros: { development: "ubuntu", research: "kali" },
        builtDistros: localStorage.built ? [localStorage.built] : [],
        agents,
        harnesses: [],
      }),
      list: async () => ({ sandboxes: [] }),
      inspect: async () => {
        throw Error("unexpected inspection");
      },
      chooseDirectory: async () => "/repo",
      perform: async (action, progress) => {
        window.calls.push(action);
        if (action.kind === "bindings")
          return { scope: action.scope, effective: false, secrets: [] };
        if (action.kind === "authStatus") {
          if (localStorage.statusError) throw Error("Unavailable");
          return {
            providers: (["claude", "codex"] as const).map((provider) => ({
              provider,
              configured: !!localStorage[provider],
              ...(localStorage[provider + "Ends"] && {
                accessExpires: "2001-01-01T00:00:00Z",
                loginEnds: localStorage[provider + "Ends"],
              }),
            })),
          };
        }
        if (action.kind === "configure") {
          if (action.repository === "/repo")
            throw Error("Cannot read this repository");
          localStorage.repo = action.repository;
        }
        if (action.kind === "build") {
          if (window.calls.filter((a) => a.kind === "build").length === 1)
            throw Error("Hyper-V is unavailable");
          progress("Preparing the gateway");
          await new Promise((resolve) =>
            window.addEventListener("finish", resolve, { once: true }),
          );
          localStorage.built = action.distro;
        }
        if (action.kind === "create") {
          progress("Preparing template images");
          await new Promise((resolve) =>
            window.addEventListener("finish", resolve, { once: true }),
          );
          throw Error("Sandbox creation failed");
        }
        return { ok: true };
      },
    };
  }, agents);
  return page;
}

test("first run connects, retries the selected image pair, and resumes at project creation", async (t) => {
  const page = await firstRunPage(t);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  await page.getByText("Step 1 of 5", { exact: false }).waitFor();
  assert.ok(await button("New sandbox").isDisabled());
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/first-run.png" });
  await button("Configuration").click();
  assert.equal(await button("Edit configuration").count(), 0);
  await button("Connect").click();
  await page.getByLabel("Configuration repository").waitFor();
  await button("Cancel").click();
  await button("Get started").click();
  await button("Use my repository…").click();
  await button("Choose folder").click();
  await button("Connect").click();
  await page
    .getByRole("alert")
    .filter({ hasText: "Cannot read this repository" })
    .waitFor();
  await button("Use example repository").click();
  await button("Build templates").waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "configure", repository: "/repo" },
    { kind: "configure", repository: "nathjw/agent-sandbox-config-example" },
  ]);
  await page.reload();
  await page.getByText(/Step 2 of 5/).waitFor();
  await page.getByLabel("Profile").selectOption("research");
  await page.getByText(/Kali sandbox and Ubuntu gateway/).waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/build-templates.png" });
  await button("Build templates").click();
  await page
    .getByRole("alert")
    .filter({ hasText: "Hyper-V is unavailable" })
    .waitFor();
  await button("Retry build").click();
  await page.getByText("Preparing the gateway").waitFor();
  assert.ok(await page.getByLabel("Profile").isDisabled());
  await page.evaluate(() => window.dispatchEvent(new Event("finish")));
  await page.getByText(/Step 3 of 5/).waitFor();
  await page.getByLabel("GitHub personal access token").fill("discard-me");
  await page.evaluate(() => {
    localStorage.codex = "configured";
  });
  await button("Skip").click();
  await page.getByText(/Step 4 of 5/).waitFor();
  assert.equal(
    await page.evaluate(() => document.body.dataset.stored),
    undefined,
  );
  await button("Codex connected").waitFor();
  assert.ok(await button("Codex connected").isDisabled());
  assert.equal(
    await page.locator(".setup").getByText("New sandbox").count(),
    0,
  );
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "build", distro: "kali", force: false, nested: false },
    { kind: "build", distro: "kali", force: false, nested: false },
    { kind: "bindings", scope: "global" },
    { kind: "authStatus" },
  ]);
  await page.setViewportSize({ width: 820, height: 600 });
  await button("Sign in to Claude ↗").click();
  await page.waitForFunction(() => window.calls.at(-1)?.kind === "authStatus");
  assert.ok(await button("Sign in to Claude ↗").isEnabled());
  assert.deepEqual(
    await page.evaluate(() => window.calls.filter((a) => a.kind === "login")),
    [{ kind: "login", provider: "claude" }],
  );
  await page.evaluate(() => {
    localStorage.claude = "configured";
    window.dispatchEvent(new Event("focus"));
  });
  await button("Claude connected").waitFor();
  assert.ok(await button("Claude connected").isDisabled());
  assert.ok(await button("Codex connected").isDisabled());
  await button("Continue").click();
  await page.getByText(/Step 5 of 5/).waitFor();
  await button("Host settings").click();
  await button("Get started").click();
  await page.locator("aside .new").click();
  assert.equal(
    await page
      .locator("dialog")
      .getByLabel("Profile", { exact: true })
      .inputValue(),
    "research",
  );
  await page.keyboard.press("Escape");
  await page.reload();
  await page.getByText(/Step 5 of 5/).waitFor();
  assert.equal(await page.getByLabel("Profile").inputValue(), "research");
  assert.deepEqual(await page.evaluate(() => window.calls), []);
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/setup-ready.png" });
  const newSandbox = page
    .locator(".setup")
    .getByRole("button", { name: "New sandbox" });
  await newSandbox.click();
  assert.ok(await page.getByLabel("Capture guest diagnostics").isVisible());
  assert.equal(
    await page
      .locator("dialog")
      .getByLabel("Profile", { exact: true })
      .inputValue(),
    "research",
  );
  await page.getByLabel("Sandbox name").fill("demo");
  await button("Choose folder").click();
  await button("Create sandbox").click();
  await page.getByText("Preparing template images").waitFor();
  const status = page.locator(".setup").getByRole("status");
  assert.match(await status.innerText(), /Creating sandbox.*Output/);
  assert.ok(await newSandbox.isDisabled());
  assert.ok(
    await status.evaluate((el) => {
      const bounds = el.getBoundingClientRect();
      const pane = el.closest(".scroll")!.getBoundingClientRect();
      return bounds.top >= pane.top && bounds.bottom <= pane.bottom;
    }),
    "Creation progress should stay in view when Output opens",
  );
  await page.evaluate(() => window.dispatchEvent(new Event("finish")));
  await page.getByText("Sandbox creation failed").waitFor();
  assert.equal(await status.count(), 0);
  assert.ok(await newSandbox.isEnabled());
});

async function signInPage(
  t: TestContext,
  agents: string[],
  statusError = false,
) {
  const page = await firstRunPage(t, agents);
  await page.addInitScript((statusError) => {
    localStorage.repo = "/config";
    localStorage.built = "ubuntu";
    if (statusError) localStorage.statusError = "1";
    sessionStorage.skipGitHubToken = "1";
  }, statusError);
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  return page;
}

test("first run allows reauthorization for expired logins and recognizes renewable access", async (t) => {
  const page = await signInPage(t, ["claude", "codex"]);
  await page.evaluate(() => {
    localStorage.claude = localStorage.codex = "configured";
    localStorage.claudeEnds = "2001-01-02T00:00:00Z";
    localStorage.codexEnds = "2099-01-01T00:00:00Z";
    window.dispatchEvent(new Event("focus"));
  });
  await page.getByText("Codex connected").waitFor();
  assert.equal(await page.getByText("Claude connected").count(), 0);
  await page.getByText("Sign in to Claude ↗").click();
  assert.deepEqual(
    await page.evaluate(() => window.calls.filter((a) => a.kind === "login")),
    [{ kind: "login", provider: "claude" }],
  );
});

test("first run detects overlapping logins finishing in reverse order without a focus change", async (t) => {
  const page = await signInPage(t, ["claude", "codex"]);
  await page.getByText("Sign in to Claude ↗").click();
  await page.getByText("Sign in to Codex ↗").click();
  await page.waitForFunction(() => window.calls.at(-1)?.kind === "authStatus");
  assert.ok(await page.getByRole("button", { name: "Skip" }).isEnabled());
  await page.evaluate(() => {
    localStorage.codex = "configured";
  });
  await page.getByText("Codex connected").waitFor();
  await page.evaluate(() => {
    localStorage.claude = "configured";
  });
  await page.getByText("Claude connected").waitFor();
  assert.ok(await page.getByText("Codex connected").isDisabled());
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByText(/Step 5 of 5/).waitFor();
});

test("first run offers only available sign-ins and can skip even when status fails", async (t) => {
  const page = await signInPage(t, ["codex"], true);
  await page.getByText("Could not check sign-in status.").waitFor();
  assert.equal(await page.getByText(/Sign in to Claude/).count(), 0);
  assert.ok(await page.getByText("Sign in to Codex ↗").isEnabled());
  await page.getByRole("button", { name: "Skip" }).click();
  await page.getByText(/Step 5 of 5/).waitFor();
  await page.reload();
  await page.getByText(/Step 5 of 5/).waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls), []);
});

// Playwright exposes these host calls to each new document, as the preload does.
declare function readTestSecrets(): Promise<BindingReport["secrets"]>;
declare function saveTestGitHubBinding(): Promise<void>;

test("first run saves a masked global GitHub token and recognizes it on reload", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(4200);
  // Keep the simulated host store independent of file:// storage across reloads.
  let secrets: BindingReport["secrets"] = [];
  let failRead = true;
  await page.exposeFunction("readTestSecrets", () => {
    if (failRead) {
      failRead = false;
      throw Error("Unavailable");
    }
    return secrets;
  });
  await page.exposeFunction("saveTestGitHubBinding", () => {
    secrets = [{ logicalName: "github-token", bindings: githubBindings }];
  });
  await page.addInitScript(() => {
    window.calls = [];
    window.sandbox = {
      platform: "linux",
      catalog: async () => ({
        defaultSizing: {
          cpus: 4,
          memoryBytes: 0,
          diskBytes: 0,
          workspaceDiskBytes: 0,
        },
        profileDistros: { development: "ubuntu" },
        repository: { url: "/config", lastCommit: "abc" },
        profiles: ["development"],
        builtDistros: ["ubuntu"],
        agents: [],
        harnesses: [],
      }),
      list: async () => ({ sandboxes: [] }),
      copyText: async () => {},
      cancelReport: async () => {},
      chooseDirectory: async () => "/repo",
      inspect: async () => {
        throw Error("unexpected inspection");
      },
      perform: async (action, progress) => {
        window.calls.push(action);
        return {
          scope: "global",
          effective: false,
          secrets: await readTestSecrets(),
        };
      },
    };
    window.secrets = {
      store: async (target, value) => {
        if (value !== "synthetic-token") throw Error(value);
        document.body.dataset.target = JSON.stringify(target);
        await saveTestGitHubBinding();
      },
    };
  });
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  await page.getByText("Could not check Global secrets.").waitFor();
  assert.ok(await button("Skip").isEnabled());
  assert.equal(await button("Save token").count(), 0);
  await button("Retry").click();
  const token = page.getByLabel("GitHub personal access token");
  assert.equal(await token.getAttribute("type"), "password");
  await token.fill("synthetic-failure");
  await button("Save token").click();
  await page.getByRole("alert").filter({ hasText: "Could not save" }).waitFor();
  assert.equal(await token.inputValue(), "");
  assert.ok(!(await page.locator("body").innerText()).includes("synthetic-"));
  await token.fill(" synthetic-token ");
  await button("Save token").click();
  await page.getByText(/Step 4 of 4/).waitFor();
  assert.deepEqual(
    await page.evaluate(() => JSON.parse(document.body.dataset.target!)),
    {
      scope: "global",
      binding: { preset: "gh" },
    },
  );
  const exposed = await page.evaluate(() =>
    JSON.stringify([
      window.calls,
      localStorage,
      sessionStorage,
      document.body.textContent,
    ]),
  );
  assert.doesNotMatch(exposed, /synthetic-/);
  await page.reload();
  await page.getByText(/Step 4 of 4/).waitFor();
  assert.equal(await token.count(), 0);
  assert.deepEqual(await page.evaluate(() => window.calls), [
    { kind: "bindings", scope: "global" },
  ]);

  secrets = [
    {
      logicalName: "github-token",
      bindings: [
        {
          targetHostPattern: "git.example.org",
          headerName: "Authorization",
          scheme: "bearer",
        },
      ],
    },
  ];
  await page.reload();
  await page.getByRole("alert").waitFor();
  assert.match(await page.locator(".setup .hero").innerText(), /Step 3 of 4/);
  assert.match(
    await page.getByRole("alert").innerText(),
    /github-token.*Global secrets/,
  );
  assert.equal(await token.count(), 0);
  assert.equal(await button("Save token").count(), 0);
  await button("Skip").click();
  await page.getByText(/Step 4 of 4/).waitFor();
  assert.equal(
    await page.evaluate(() => document.body.dataset.target),
    undefined,
  );
});

test("a changed template offers a one-click update and refreshes the pair", async (t) => {
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(4500);
  await page.addInitScript(
    ({ items, sample }) => {
      window.calls = [];
      const warning = (id: string) =>
        id !== items[1].id || window.calls.length > 1
          ? {}
          : window.calls.length === 1
            ? { templateUpdatePending: true, status: "ProvisioningFailed" }
            : { templatesChanged: true };
      const api: Desktop = {
        platform: "linux",
        catalog: async () => ({
          defaultSizing: {
            cpus: 4,
            memoryBytes: 0,
            diskBytes: 0,
            workspaceDiskBytes: 0,
          },
          profileDistros: {},
          builtDistros: ["ubuntu"],
          repository: { url: "repo", lastCommit: "abc" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => ({
          sandboxes: items.map((s) => ({ ...s, ...warning(s.id) })),
        }),
        inspect: async ({ id }) => ({
          ...sample,
          id,
          ...warning(id),
        }),
        chooseDirectory: async () => undefined,
        copyText: async () => {},
        cancelReport: async () => {},
        perform: async (action, progress) => {
          window.calls.push(action);
          if (window.calls.length === 1) throw Error("Provisioning failed");
          await new Promise((resolve) =>
            window.addEventListener("finish", resolve, { once: true }),
          );
          progress("Sandbox updated");
          return { ok: true };
        },
      };
      window.sandbox = api;
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  const update = page.getByRole("button", {
    name: "Update sandbox",
    exact: true,
  });
  assert.equal(await update.count(), 0);
  const marker = page.locator("aside .template-warning");
  await marker.click();
  await page.getByText(/Changes on the system disks are lost/).waitFor();
  await update.click();
  await page.getByText("Provisioning failed").waitFor();
  const retry = page.getByRole("button", { name: "Retry update", exact: true });
  await retry.click();
  await page.waitForFunction(() => window.calls.length === 2);
  assert.ok(await retry.isDisabled());
  await page.evaluate(() => window.dispatchEvent(new Event("finish")));
  await page.getByText("Sandbox updated").waitFor();
  await marker.waitFor({ state: "detached" });
  await retry.waitFor({ state: "detached" });
  await page.getByRole("heading", { name: "docs-site" }).waitFor();
  assert.deepEqual(
    await page.evaluate(() => window.calls),
    Array(2).fill({ kind: "updateTemplate", id: "docs-site" }),
  );
});

test("disk allocation and live resources refresh only while visible", async (t) => {
  const { page, errors } = await inventoryPage(t);
  await page.clock.install();
  await page.addInitScript(() => {
    window.invocations = [];
    let count = 0;
    const gib = 2 ** 30;
    const storage = { total: 20 * gib, used: 8 * gib, available: 11 * gib };
    const usage = {
      cpus: 4,
      cpuPercent: 26.5,
      load: 0.4,
      uptimeSeconds: 3700,
      memory: { total: 8 * gib, used: 2 * gib, available: 6 * gib },
      system: storage,
    };
    window.resources = {
      sample: async ({ id }) => {
        window.invocations.push(id);
        count++;
        if (count === 3) return new Promise(() => {});
        return {
          id,
          diskRoot: "/var/lib/libvirt/asb",
          host: { total: 500 * gib, used: 205 * gib, available: 275 * gib },
          allocated: {
            system: 3 * gib,
            workspace: gib,
            gateway: 488 * 2 ** 20,
          },
          sandbox: {
            state: "Running",
            usage: {
              ...usage,
              workspace: { total: 60 * gib, used: 0, available: 58 * gib },
            },
          },
          gateway:
            count === 1
              ? {
                  state: "Running",
                  usage: { ...usage, cpus: 2, cpuPercent: 2 },
                }
              : { state: "Running", error: "SSH connection failed" },
        };
      },
      cancel: async () => {
        window.invocations.push("cancel");
      },
    };
  });
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  const calls = () => page.evaluate(() => window.invocations);
  const metrics = page.locator(".metrics");
  await metrics.waitFor();
  assert.match(await metrics.innerText(), /2 GiB on host/);
  assert.match(await metrics.innerText(), /80 GiB max/);
  assert.doesNotMatch(await metrics.innerText(), /60 GiB max/);
  await page.clock.fastForward(15000);
  assert.deepEqual(await calls(), []);
  await button("Resources").click();
  await page.getByText("26.5%").waitFor();
  await page.getByText("2.0%", { exact: true }).waitFor();
  await page.getByText("0 B of 60 GiB used · 58 GiB available").waitFor();
  await page.getByText("205 GiB of 500 GiB used · 275 GiB available").waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/resources.png" });
  await page.clock.fastForward(5100);
  await page.getByText("SSH connection failed").waitFor();
  await page.getByText("26.5%").waitFor();
  assert.deepEqual(await calls(), ["api-server", "api-server"]);
  const visibility = (hidden: boolean) =>
    page.evaluate((hidden) => {
      Object.defineProperty(document, "hidden", {
        value: hidden,
        configurable: true,
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }, hidden);
  await visibility(true);
  await page.clock.fastForward(15000);
  assert.equal((await calls()).length, 2);
  await visibility(false);
  await page.clock.fastForward(15000);
  assert.equal((await calls()).length, 3);
  await button("Overview").click();
  await metrics.waitFor();
  assert.match(await metrics.innerText(), /3 GiB on host/);
  await page.clock.fastForward(15000);
  assert.deepEqual(await calls(), [
    "api-server",
    "api-server",
    "api-server",
    "cancel",
  ]);
  assert.deepEqual(errors, []);
});
