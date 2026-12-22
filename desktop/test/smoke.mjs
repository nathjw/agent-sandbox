import { _electron } from "playwright";
import { execFileSync } from "node:child_process";
import { mkdtemp, rm, writeFile, mkdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import assert from "node:assert/strict";
const root = await mkdtemp(join(tmpdir(), "asb-desktop-"));
try {
  const repo = join(root, "local config");
  for (const path of [
    "profiles/development",
    "agents/claude",
    "harnesses/dsh",
  ]) {
    await mkdir(join(repo, path), { recursive: true });
    await writeFile(join(repo, path, ".gitkeep"), "");
  }
  await writeFile(
    join(repo, "profiles/development/profile.json"),
    JSON.stringify({
      distro: "ubuntu",
      injectGitCredentials: false,
      unknown: { nested: [1, true] },
    }),
  );
  await writeFile(
    join(repo, "profiles/development/ports.json"),
    JSON.stringify({
      networkAllow: { tools: ["api.example.org", "*.example.test:8080"] },
    }),
  );
  const git = (...args) => execFileSync("git", args, { cwd: repo });
  git("init", "-b", "main");
  git("add", ".");
  git(
    "-c",
    "user.name=Smoke",
    "-c",
    "user.email=test@example.com",
    "commit",
    "-m",
    "fixture",
  );
  const executablePath = process.argv[2];
  const app = await _electron.launch({
    executablePath,
    args: [
      "--user-data-dir=" + join(root, "profile"),
      ...(executablePath ? [] : ["."]),
    ],
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "Desktop Test",
      GIT_AUTHOR_EMAIL: "desktop@example.com",
      GIT_COMMITTER_NAME: "Desktop Test",
      GIT_COMMITTER_EMAIL: "desktop@example.com",
      ASB_STATE_ROOT: join(root, "data"),
      ASB_DESKTOP_CLI: resolve(
        "../bin/" + (process.platform === "win32" ? "asb.exe" : "asb"),
      ),
    },
    timeout: 12000,
  });
  try {
    const page = await app.firstWindow();
    page.setDefaultTimeout(6000);
    await page.getByRole("heading", { name: "Set up Agent Sandbox" }).waitFor();
    await page.getByRole("button", { name: "Host settings" }).click();
    assert.equal(await page.evaluate(() => typeof window.require), "undefined");
    await page.getByRole("button", { name: "CLI version" }).click();
    await page.locator("dialog pre").waitFor();
    await page.getByText("Done", { exact: true }).waitFor();
    console.log(
      "Real CLI version",
      await page.locator("dialog pre").textContent(),
    );
    await page.getByRole("button", { name: "Done" }).click();
    await page.getByRole("button", { name: "Get started" }).click();
    await page.getByRole("button", { name: "Use my repository…" }).click();
    await page.getByLabel("Configuration repository").fill(repo);
    await page
      .locator("dialog")
      .getByRole("button", { name: "Connect", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Build templates" })
      .waitFor({ timeout: 20000 });
    assert.equal(
      await page.getByRole("combobox", { name: "Profile" }).inputValue(),
      "development",
    );
    const defaults = await page.evaluate(
      async () => (await window.sandbox.catalog({})).defaultSizing,
    );
    assert.ok(defaults.cpus >= 1 && defaults.memoryBytes > 0);
    await page.getByRole("button", { name: "New sandbox" }).first().click();
    const resources = page.getByRole("group", {
      name: "Resources and options",
    });
    assert.equal(
      await resources.getByLabel("vCPUs").getAttribute("placeholder"),
      String(defaults.cpus),
    );
    const memory = await resources
      .getByLabel("Memory")
      .getAttribute("placeholder");
    assert.equal(
      parseInt(memory, 10) * (memory.endsWith("G") ? 2 ** 30 : 2 ** 20),
      defaults.memoryBytes,
    );
    await page
      .locator("dialog")
      .getByRole("button", { name: "Cancel" })
      .click();
    const sandbox = join(root, "data", "sandboxes", "demo");
    await mkdir(sandbox, { recursive: true });
    await writeFile(
      join(sandbox, "state.json"),
      JSON.stringify({
        schemaVersion: 2,
        id: "demo",
        status: "ProvisioningFailed",
        config: { profileName: "development", distro: "ubuntu" },
        workspaces: [{ name: "default", agent: "claude" }],
      }),
    );
    await page.getByRole("button", { name: "Refresh", exact: true }).click();
    await page
      .getByRole("heading", { name: "demo" })
      .waitFor({ timeout: 20000 });
    await page.getByText("ProvisioningFailed").waitFor();
    await page.getByRole("button", { name: "Network", exact: true }).click();
    await page.getByText("api.example.org", { exact: true }).waitFor();
    await page.getByText("*.example.test", { exact: true }).waitFor();
    await page.getByRole("button", { name: "Workspaces", exact: true }).click();
    await page.getByText("Default agent · claude").waitFor();
    await page.getByRole("button", { name: "Harnesses", exact: true }).click();
    // This fixture has no installed harness manifest. Verify the real
    // background CLI exits cleanly and the failed launch can be dismissed.
    const harness = page.locator("article .harness").filter({ hasText: "dsh" });
    await harness.getByRole("button", { name: "Launch" }).click();
    await harness.getByText("Failed", { exact: true }).waitFor();
    await harness.getByRole("button", { name: "Dismiss session" }).click();
    const click = (name) =>
      page.getByRole("button", { name, exact: true }).click();
    await click("Configuration");
    await click("Pull & apply");
    await click("Pull and apply");
    await page.getByText(/demo · Skipped/).waitFor({ timeout: 15000 });
    await click("Dismiss refresh results");
    await click("Edit configuration");
    await page.getByRole("checkbox", { name: "injectGitCredentials" }).check();
    await click("Review changes · 1");
    await click("Commit and apply");
    await page.getByText(/Pulled main/).waitFor({ timeout: 15000 });
    await page.getByText(/demo · Skipped/).waitFor();
    const committed = JSON.parse(
      git("show", "main:profiles/development/profile.json").toString(),
    );
    assert.equal(committed.injectGitCredentials, true);
    assert.deepEqual(committed.unknown, { nested: [1, true] });
    await click("Global secrets");
    await page.getByText("No secrets in this scope.").waitFor();
    await click("Add secret");
    await page.getByLabel("Secret value").fill("synthetic-global");
    await click("Save secret");
    await page.getByText("github-token", { exact: true }).waitFor();
    await page.locator(".list button").first().click();
    await click("Secrets");
    await click("Override");
    await page.getByLabel("Secret value").fill("synthetic-local");
    await click("Override secret");
    await page.getByText("Secret saved in demo.").waitFor();
    await click("Remove");
    await click("Remove secret");
    await page.getByText("Inherited", { exact: true }).waitFor();
    assert.ok(
      !(await page.locator("body").textContent()).includes("synthetic-"),
    );
    await click("Add secret");
    await page.getByRole("combobox", { name: "Type" }).selectOption("custom");
    await page.getByLabel("Secret name").fill("registry-token");
    await page
      .getByLabel("Exact host and optional port")
      .fill("registry.example.org:8443");
    await page.getByLabel("Secret value").fill("synthetic-private");
    await click("Save secret");
    await page
      .getByText("registry.example.org:8443", { exact: true })
      .waitFor();
    await click("Manage");
    // This fixture lacks a software manifest. A failed probe still returns a
    // structured per-tool report and cannot offer to apply a change.
    await page.getByRole("button", { name: "Check for updates" }).click();
    await page.locator("dialog footer").waitFor();
    await page
      .locator("dialog .tool")
      .getByText("agent claude", { exact: true })
      .waitFor();
    assert.equal(await page.locator("dialog button.primary").count(), 0);
    console.log(
      "Verified config, inventory, workspace, allowed hosts, secret overrides, custom bindings and software review through Electron IPC",
    );
  } finally {
    await app.close();
  }
} finally {
  await rm(root, { recursive: true, force: true });
}
