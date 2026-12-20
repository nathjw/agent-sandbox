import { test } from "node:test";
import assert from "node:assert/strict";
import type { ShortcutDetails } from "electron";
import { refreshShortcut } from "../src/update/windows.ts";

const root = String.raw`C:\Users\Test User\.asb-desktop`;
const link = String.raw`C:\Menu\Agent Sandbox.lnk`;
const install = { root, current: "v0.2.1", versions: "v0.2.1\nv0.2.0\n" };
const old = root + String.raw`\releases\v0.2.0\app\agent-sandbox.exe`;
const target = root + String.raw`\releases\v0.2.1\app\agent-sandbox.exe`;

test("Windows updates replace managed shortcuts with a direct app target", () => {
  for (const previous of [
    { target: "powershell.exe", args: "obsolete", icon: old },
    { target: old, icon: old },
  ]) {
    const writes: unknown[][] = [];
    const shell = {
      readShortcutLink: () => previous,
      writeShortcutLink: (...args: unknown[]) => {
        writes.push(args);
        return true;
      },
    };
    refreshShortcut(shell, link, install);
    assert.deepEqual(writes, [
      [
        link,
        "replace",
        { target, args: "", cwd: root, icon: target, iconIndex: 0 },
      ],
    ]);
  }
});
test("leave current or unrelated Start menu shortcuts alone", () => {
  for (const previous of [
    { target, icon: target },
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
      install,
    );
  }
});
