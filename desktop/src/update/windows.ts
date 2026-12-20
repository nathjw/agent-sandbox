import type { Shell } from "electron";
import { win32 } from "node:path";
import type { Installation } from "./install.ts";

// Called after the trial commits. Never create a deleted shortcut or redirect
// another application's link. The original installer also set the app icon.
export function refreshShortcut(
  shell: Pick<Shell, "readShortcutLink" | "writeShortcutLink">,
  link: string,
  { root, current }: Installation,
) {
  const old = shell.readShortcutLink(link);
  const releases = win32.join(root, "releases");
  const target = win32.join(releases, current, "app", "agent-sandbox.exe");
  if (old.target === target && !old.args) return;
  if (!old.icon) return;
  if (
    win32.relative(old.target, old.icon) &&
    win32.basename(old.target).toLowerCase() !== "powershell.exe"
  )
    return;
  const icon = win32.relative(releases, old.icon);
  if (!/^v\d+\.\d+\.\d+\\app\\agent-sandbox\.exe$/i.test(icon)) return;
  if (
    !shell.writeShortcutLink(link, "replace", {
      target,
      args: "",
      cwd: root,
      icon: target,
      iconIndex: 0,
    })
  )
    throw Error("Could not update the Start menu shortcut.");
}
