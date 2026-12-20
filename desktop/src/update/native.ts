import { spawn } from "node:child_process";
import { join } from "node:path";
import { executable } from "../package.ts";

const detached = { detached: true, stdio: "ignore" as const };
export function startMonitor(root: string, id: string) {
  return spawn(process.execPath, [], {
    ...detached,
    cwd: root,
    windowsHide: true,
    env: {
      ...process.env,
      ASB_DESKTOP_MONITOR: id,
      ASB_DESKTOP_ATTEMPT: undefined,
    },
  });
}
export function launch(root: string, trial?: { tag: string; id: string }) {
  const program = trial
    ? executable(join(root, "releases", trial.tag))
    : process.execPath;
  return spawn(program, [], {
    ...detached,
    cwd: root,
    env: {
      ...process.env,
      ASB_DESKTOP_MONITOR: undefined,
      ASB_DESKTOP_ATTEMPT: trial?.id ?? "retry",
    },
  });
}
