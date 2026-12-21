import { test } from "node:test";
import assert from "node:assert/strict";
import { chromium } from "playwright";
import type { Action, Desktop, Sandbox, Summary } from "../src/service.ts";

const items: Summary[] = ["api-server", "docs-site", "playground"].map(
  (id, i) => {
    const power = i === 0 ? "Running" : "Stopped";
    return {
      id,
      status: "Ready",
      profile: i === 2 ? "research" : "development",
      distro: "ubuntu",
      vms: { sandbox: power, gateway: power },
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
  hostServices: [],
  directRules: [],
  webSocketGrants: [],
};
declare global {
  interface Window {
    calls: Action[];
  }
}
test("inventory, selection, theme, dialogs and operation output", async (t) => {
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
        platform: "linux",
        catalog: async () => ({
          repository: { url: "owner/config", lastCommit: "af25" },
          profiles: ["development"],
          agents: ["claude", "codex"],
          harnesses: ["dsh"],
        }),
        list: async () => items,
        inspect: async (id) => ({ ...sample, id }),
        chooseDirectory: async () => "/repo",
        perform: async (action) => {
          window.calls.push(action);
          return "All checks passed";
        },
      };
      window.sandbox = api;
    },
    { items, sample },
  );
  await page.goto(new URL("../dist/index.html", import.meta.url).href);
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  await page.getByRole("heading", { name: "api-server" }).waitFor();
  if (process.env.SCREENSHOTS)
    await page.screenshot({ path: "../bin/overview.png" });
  await button("Check health").click();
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
    { kind: "status", id: "api-server" },
  ]);
  await button("New sandbox").click();
  await page.getByLabel("Sandbox name").fill("demo");
  await button("Choose folder").click();
  await button("Create sandbox").click();
  await button("Expand output").click();
  await page.getByText("All checks passed").waitFor();
  assert.equal(await page.evaluate(() => window.calls[1].kind), "create");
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
  await button("Store ↗").click();
  await page.getByLabel("GitHub owner (optional)").fill("dev");
  await button("Continue in terminal ↗").click();
  await button("Expand output").click();
  await page.getByText("All checks passed").waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls.at(-1)), {
    kind: "addSecret",
    scope: "global",
    preset: "gh:dev",
  });
  assert.deepEqual(errors, []);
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
        platform: "linux",
        catalog: async () => ({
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
          return items;
        },
        inspect: async (id) => {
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
        platform: "win32",
        catalog: async () => ({
          repository: { url: "repo", lastCommit: "abc" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => items,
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
  await button("Check health").click();
  await page.getByText("Starting").waitFor();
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
        platform: "linux",
        catalog: async () => ({
          repository: { url: "example", lastCommit: "123" },
          profiles: [],
          agents: [],
          harnesses: [],
        }),
        list: async () => items,
        inspect: async (id) => ({
          ...sample,
          id,
          vms: {
            sandbox: { ...sample.vms.sandbox, state: "Stopped" },
            gateway: { ...sample.vms.gateway, state: "Stopped" },
          },
        }),
        chooseDirectory: async () => undefined,
        perform: async (action) =>
          "Run " + ++count + " for " + ("id" in action ? action.id : "host"),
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
  await click("Host settings");
  await click("Pull");
  await page.locator("dialog button.primary").click();
  await log("Run 4 for host");
  await click(/api-server development/);
  await log("Run 2 for api-server");
  await click(/#1 api-server/);
  await log("Run 1 for api-server");
  await click("Close output tab");
  await log("Run 2 for api-server");
  await click(/docs-site development/);
  await log("Run 3 for docs-site");
  await click("Host settings");
  await log("Run 4 for host");
});
