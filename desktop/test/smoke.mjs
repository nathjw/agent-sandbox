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
    JSON.stringify({ distro: "ubuntu" }),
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
  const executablePath = process.argv[2];
  const app = await _electron.launch({
    executablePath,
    args: [
      "--user-data-dir=" + join(root, "profile"),
      ...(executablePath ? [] : ["."]),
    ],
    env: {
      ...process.env,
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
    await page.getByRole("button", { name: "Connect", exact: true }).waitFor();
    assert.equal(await page.evaluate(() => typeof window.require), "undefined");
    await page.getByRole("button", { name: "CLI version" }).click();
    await page.locator("dialog pre").waitFor();
    await page.getByText("Done", { exact: true }).waitFor();
    console.log(
      "Real CLI version",
      await page.locator("dialog pre").textContent(),
    );
    await page.getByRole("button", { name: "Done" }).click();
    await page.getByRole("button", { name: "Connect", exact: true }).click();
    await page.getByLabel("Configuration repository").fill(repo);
    await page
      .locator("dialog")
      .getByRole("button", { name: "Connect", exact: true })
      .click();
    await page
      .getByRole("heading", { name: "demo" })
      .waitFor({ timeout: 20000 });
    await page.getByText("ProvisioningFailed").waitFor();
    await page.getByRole("button", { name: "Network", exact: true }).click();
    await page.getByText("api.example.org", { exact: true }).waitFor();
    await page.getByText("*.example.test", { exact: true }).waitFor();
    await page.getByRole("button", { name: "Workspaces", exact: true }).click();
    await page.getByText("Default agent · claude").waitFor();
    // This fixture has no installed harness manifest. Verify the real
    // background CLI exits cleanly and the failed launch can be dismissed.
    const harness = page.locator("article .harness").filter({ hasText: "dsh" });
    await harness.getByRole("button", { name: "Launch" }).click();
    await harness.getByText("Failed", { exact: true }).waitFor();
    await harness.getByRole("button", { name: "Dismiss session" }).click();
    await page.getByRole("button", { name: "Manage", exact: true }).click();
    await page.getByRole("button", { name: "View bindings" }).click();
    await page.getByText("No bindings in this scope.").waitFor();
    await page.getByRole("button", { name: "Done", exact: true }).click();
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
      "Config, inventory, workspace, bindings and software review read through Electron IPC",
    );
  } finally {
    await app.close();
  }
} finally {
  await rm(root, { recursive: true, force: true });
}
