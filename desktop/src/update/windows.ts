// Adapted from Agent Orchestrator thin-client/update/windows.ts (Apache-2.0, see LICENSE-AO).
import type { BrowserWindow, Shell } from "electron";
import { execFile } from "node:child_process";
import { randomUUID } from "node:crypto";
import {
  existsSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join, win32 } from "node:path";
import { promisify } from "node:util";
import type { Installation } from "./install.ts";

export const windowsAppId = "io.nathjw.AgentSandbox";
type Shortcuts = Pick<Shell, "readShortcutLink" | "writeShortcutLink">;

// Install the launcher after the trial commits, before the window can be pinned.
// An unchanged launcher follows updates solely via the versions file.
export function configureWindowsLaunch(
  win: Pick<BrowserWindow, "setAppDetails">,
  { root, current }: Installation,
) {
  const launcher = join(root, "launch.exe");
  const source = join(root, "releases", current, "launch.exe");
  const bytes = readFileSync(source);
  if (!bytes.length) throw Error("Empty desktop launcher.");
  if (!existsSync(launcher) || !bytes.equals(readFileSync(launcher))) {
    const temp = join(root, ".launch-" + randomUUID());
    writeFileSync(temp, bytes, { flag: "wx" });
    try {
      renameSync(temp, launcher);
    } catch (error) {
      // An in-use launcher still selects the active version. Retry next start.
      if (!existsSync(launcher)) throw error;
    } finally {
      rmSync(temp, { force: true });
    }
  }
  win.setAppDetails({
    appId: windowsAppId,
    appIconPath: launcher,
    appIconIndex: 0,
    relaunchCommand: `"${launcher}"`,
    relaunchDisplayName: "Agent Sandbox",
  });
  return source;
}

export async function configureStartMenu(
  shell: Shortcuts,
  root: string,
  source: string,
) {
  const { stdout } = await promisify(execFile)(source, ["--programs"], {
    timeout: 5000,
  });
  if (!win32.isAbsolute(stdout)) throw Error("Missing Programs folder.");
  const link = win32.join(stdout, "Agent Sandbox.lnk");
  if (existsSync(link)) refreshShortcut(shell, link, root);
}

// Only migrate shortcuts owned by this installation. Older installers
// used the release executable as the icon for both kinds of shortcut.
export function refreshShortcut(shell: Shortcuts, link: string, root: string) {
  const old = shell.readShortcutLink(link);
  const target = win32.join(root, "launch.exe");
  if (!win32.relative(target, old.target)) {
    if (old.args || old.appUserModelId === windowsAppId) return;
  } else {
    if (!old.icon) return;
    if (
      win32.relative(old.target, old.icon) &&
      win32.basename(old.target).toLowerCase() !== "powershell.exe"
    )
      return;
    const icon = win32.relative(win32.join(root, "releases"), old.icon);
    if (!/^v\d+\.\d+\.\d+\\app\\agent-sandbox\.exe$/i.test(icon)) return;
  }
  if (
    !shell.writeShortcutLink(link, "replace", {
      target,
      args: "",
      cwd: root,
      icon: target,
      iconIndex: 0,
      appUserModelId: windowsAppId,
    })
  )
    throw Error("Could not update the Start menu shortcut.");
}
