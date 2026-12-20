import { existsSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { homedir } from "node:os";

export const target =
  process.platform === "win32"
    ? "windows-amd64"
    : process.platform === "darwin"
      ? "darwin-arm64"
      : "linux-amd64";
export const root = join(homedir(), ".asb-desktop");
export const cliName = process.platform === "win32" ? "asb.exe" : "asb";
export function executable(folder: string) {
  return join(
    folder,
    "app",
    process.platform === "darwin"
      ? "Agent Sandbox.app/Contents/MacOS/agent-sandbox"
      : process.platform === "win32"
        ? "agent-sandbox.exe"
        : "agent-sandbox",
  );
}

// Release archives include a private CLI. Development packages keep using PATH.
export function releaseFolder(version: string, exec = process.execPath) {
  const folder = resolve(
    dirname(exec),
    process.platform === "darwin" ? "../../../.." : "..",
  );
  const marker = join(folder, "BUILD");
  if (!existsSync(marker) || exec !== executable(folder)) return;
  if (
    readFileSync(marker, "utf8").trim() !== "v" + version + " " + target ||
    !existsSync(join(folder, cliName))
  )
    throw Error("Incomplete or mismatched Agent Sandbox desktop package.");
  return folder;
}
