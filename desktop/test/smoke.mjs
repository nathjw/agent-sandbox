import { _electron } from "playwright";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import assert from "node:assert/strict";
const root = await mkdtemp(join(tmpdir(), "asb-desktop-"));
try {
  const app = await _electron.launch({
    args: ["--user-data-dir=" + join(root, "profile"), "."],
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
  } finally {
    await app.close();
  }
} finally {
  await rm(root, { recursive: true, force: true });
}
