import { test } from "node:test";
import assert from "node:assert/strict";
import type { ShortcutDetails } from "electron";
import {
  mkdtempSync,
  mkdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  configureWindowsLaunch,
  windowsAppId,
  refreshShortcut,
} from "../src/update/windows.ts";

const root = String.raw`C:\Users\Test User\.asb-desktop`;
const link = String.raw`C:\Menu\Agent Sandbox.lnk`;
const install = { root, current: "v0.2.1", versions: "v0.2.1\nv0.2.0\n" };
const old = root + String.raw`\releases\v0.2.0\app\agent-sandbox.exe`;
const target = root + String.raw`\launch.exe`;

test("Windows updates migrate managed shortcuts to a single launcher and app ID", () => {
  for (const previous of [
    { target: "powershell.exe", args: "obsolete", icon: old },
    { target: old, icon: old },
    { target, icon: target },
  ]) {
    const writes: unknown[][] = [];
    const shell = {
      readShortcutLink: () => previous,
      writeShortcutLink: (...args: unknown[]) => {
        writes.push(args);
        return true;
      },
    };
    refreshShortcut(shell, link, root);
    assert.deepEqual(writes, [
      [
        link,
        "replace",
        {
          target,
          args: "",
          cwd: root,
          icon: target,
          iconIndex: 0,
          appUserModelId: windowsAppId,
        },
      ],
    ]);
  }
});
test("leave current or unrelated Start menu shortcuts alone", () => {
  for (const previous of [
    { target, icon: target, appUserModelId: windowsAppId },
    { target, args: "--custom" },
    { target: "other.exe" },
    { target: "other.exe", icon: old },
    { target: "other.exe", icon: "C:\\other.exe" },
  ] as ShortcutDetails[]) {
    refreshShortcut(
      {
        readShortcutLink: () => previous,
        writeShortcutLink: () => assert.fail("unexpected replacement"),
      },
      link,
      root,
    );
  }
});

test("the running window pins the same launcher across releases, even without a Start link", (t) => {
  const root = mkdtempSync(join(tmpdir(), "Test User "));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const launcher = join(root, "launch.exe");
  for (const current of ["v0.2.1", "v0.2.2"]) {
    const folder = join(root, "releases", current);
    mkdirSync(folder, { recursive: true });
    writeFileSync(join(folder, "launch.exe"), current);
    const setAppDetails = t.mock.fn();
    configureWindowsLaunch({ setAppDetails }, { ...install, root, current });
    assert.equal(readFileSync(launcher, "utf8"), current);
    assert.deepEqual(setAppDetails.mock.calls[0].arguments, [
      {
        appId: windowsAppId,
        appIconPath: launcher,
        appIconIndex: 0,
        relaunchCommand: `"${launcher}"`,
        relaunchDisplayName: "Agent Sandbox",
      },
    ]);
  }
});
