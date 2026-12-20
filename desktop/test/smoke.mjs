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
    await page.locator("pre").waitFor();
    await page.getByText("Done", { exact: true }).waitFor();
    console.log("Real CLI version", await page.locator("pre").textContent());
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
    await page.getByRole("button", { name: "Workspaces", exact: true }).click();
    await page.getByText("Default agent · claude").waitFor();
    console.log("Config, inventory and workspace read through Electron IPC");
  } finally {
    await app.close();
  }
} finally {
  await rm(root, { recursive: true, force: true });
}
