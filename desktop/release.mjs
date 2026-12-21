// Create a self-contained desktop asset beside the corresponding CLI.
import { embedLauncherIcon, verifyIcon } from "./icons/build.mjs";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream } from "node:fs";
import {
  copyFile,
  chmod,
  mkdtemp,
  rename,
  writeFile,
  access,
} from "node:fs/promises";
import { join, resolve } from "node:path";
const targets = {
  linux: "linux-amd64",
  win32: "windows-amd64",
  darwin: "darwin-arm64",
};
const target = targets[process.platform];
const { VERSION, ASSET } = process.env;
const windows = process.platform === "win32";
const extension = windows ? ".exe" : "";
if (
  !target ||
  process.arch !== (process.platform === "darwin" ? "arm64" : "x64") ||
  ASSET !== "asb-" + target + extension ||
  !/^\d+\.\d+\.\d+(-dev)?\+[a-f0-9]{7}$/.test(VERSION)
)
  throw Error("Unexpected platform or build identity");
const tag = "v" + VERSION.split("+")[0];
const stage = await mkdtemp(resolve("out", "release-" + target + "-"));
const dest = resolve("../dist");
const cli = join(stage, "asb" + extension);
await copyFile(join(dest, ASSET), cli);
await chmod(cli, 0o755);
if (execFileSync(cli, ["version"], { encoding: "utf8" }).trim() !== VERSION)
  throw Error("CLI version mismatch");
const app = join(stage, "app");
await rename(
  resolve("out", `Agent Sandbox-${process.platform}-${process.arch}`),
  app,
);
const mac = process.platform === "darwin";
await access(
  join(
    app,
    mac
      ? "Agent Sandbox.app/Contents/MacOS/agent-sandbox"
      : "agent-sandbox" + extension,
  ),
);
await access(
  join(
    app,
    mac
      ? "Agent Sandbox.app/Contents/Resources/app.asar"
      : "resources/app.asar",
  ),
);
await writeFile(join(stage, "BUILD"), tag + " " + target + "\n");
await copyFile("../LICENSE", join(stage, "LICENSE"));
const asset = "asb-desktop-" + target + ".tar.gz";
const archive = join(dest, asset);
const files = ["app", "asb" + extension, "BUILD", "LICENSE"];
if (process.platform === "linux")
  await copyFile("dist/icon.png", join(app, "agent-sandbox.png"));
if (windows) {
  execFileSync(
    "go",
    [
      "build",
      "-trimpath",
      "-ldflags",
      "-s -w -H=windowsgui",
      "-o",
      join(stage, "launch.exe"),
      "../cmd/asb-desktop-launcher",
    ],
    { stdio: "inherit" },
  );
  await embedLauncherIcon(join(stage, "launch.exe"));
  await verifyIcon(join(stage, "launch.exe"));
  await verifyIcon(join(app, "agent-sandbox.exe"));
  files.push("launch.exe");
}
execFileSync(
  windows ? join(process.env.SystemRoot, "System32", "tar.exe") : "tar",
  ["-czf", archive, "-C", stage, ...files],
  { stdio: "inherit", env: { ...process.env, COPYFILE_DISABLE: "1" } },
);
const hash = createHash("sha256");
for await (const bytes of createReadStream(archive)) hash.update(bytes);
await writeFile(archive + ".sha256", hash.digest("hex") + "  " + asset + "\n");
console.log(asset, tag);
