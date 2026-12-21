import { spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { access, lstat, readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { homedir } from "node:os";
import { join } from "node:path";
import type { HarnessService, HarnessTarget } from "./service.ts";

const root = join(homedir(), ".ao", "client");
const windows = process.platform === "win32";

export async function orchestratorLauncher(directory = root) {
  const launcher = join(directory, windows ? "launch.exe" : "launch");
  const receipt = join(directory, "install.json");
  try {
    if (
      !(await lstat(directory)).isDirectory() ||
      !(await lstat(launcher)).isFile() ||
      !(await lstat(receipt)).isFile()
    )
      return;
    const install = JSON.parse(await readFile(receipt, "utf8"));
    if (
      install.managedBy !== "ao-client" ||
      install.publisher !== "nathjw/agent-orchestrator"
    )
      return;
    await access(launcher, windows ? 0 : 1);
    return launcher;
  } catch {
    return;
  }
}

export function installer(platform = process.platform): [string, string[]] {
  const base =
    "https://raw.githubusercontent.com/nathjw/agent-orchestrator/main/install-client";
  if (platform === "win32")
    return [
      "pwsh.exe",
      [
        "-NoProfile",
        "-NonInteractive",
        "-Command",
        "$ErrorActionPreference = 'Stop'; & ([scriptblock]::Create((Invoke-RestMethod '" +
          base +
          ".ps1').TrimStart([char]0xFEFF))) public",
      ],
    ];
  return [
    "/bin/bash",
    [
      "-c",
      "script=$(curl -q -fsSL --proto '=https' " +
        base +
        '.sh) && /bin/bash -c "$script" -- public',
    ],
  ];
}

export async function installOrchestrator() {
  const [program, args] = installer();
  const hint = windows
    ? "PowerShell 7.4 or newer"
    : "Bash, curl and an up-to-date Python 3.9 or newer";
  const child = spawn(program, args, {
    cwd: homedir(),
    windowsHide: true,
    stdio: "ignore",
    timeout: 600000,
  });
  const [status] = await once(child, "close").catch(() => [-1]);
  if (status !== 0 || !(await orchestratorLauncher()))
    throw Error(
      "Desktop installation failed. Check your connection and that you have " +
        hint +
        ", then retry.",
    );
}

async function launch(link: string) {
  const launcher = await orchestratorLauncher();
  if (!launcher) throw Error("Install Agent Orchestrator Desktop first.");
  const child = spawn(launcher, [], {
    cwd: root,
    detached: true,
    stdio: "ignore",
    windowsHide: true,
    env: { ...process.env, AO_SANDBOX_LINK: link },
  });
  await once(child, "spawn").catch(() => {
    throw Error("Cannot start Agent Orchestrator Desktop.");
  });
  child.unref();
}

// Pass a one-use capability through the stable launcher. The actual code
// never goes into a process argument, environment, file or renderer.
export async function openOrchestrator(
  target: HarnessTarget,
  sessions: Pick<HarnessService, "details">,
  start = launch,
  ttl = 45000,
) {
  if (target.harness !== "orchestrator")
    throw Error("Choose the Orchestrator harness.");
  const endpoint = sessions.details(target);
  const url = new URL(endpoint.url);
  if (
    url.protocol !== "http:" ||
    url.hostname !== "127.0.0.1" ||
    !Number(url.port)
  )
    throw Error("Expected a local Orchestrator tunnel.");
  const key = randomBytes(32).toString("hex");
  let used = false;
  const server = createServer((req, res) => {
    if (
      used ||
      req.method !== "GET" ||
      req.url !== "/sandbox" ||
      req.headers.origin ||
      req.headers.authorization !== "Bearer " + key
    ) {
      res.writeHead(403).end();
      return;
    }
    used = true;
    server.close();
    try {
      if (sessions.details(target) !== endpoint) throw Error();
      const body = JSON.stringify({
        sandbox: target.id,
        port: Number(url.port),
        code: endpoint.credential,
      });
      res
        .writeHead(200, {
          "Content-Type": "application/json",
          "Cache-Control": "no-store",
          "Content-Length": Buffer.byteLength(body),
          Connection: "close",
        })
        .end(body);
    } catch {
      res.writeHead(410).end();
    }
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  try {
    const address = server.address();
    if (!address || typeof address === "string")
      throw Error("Cannot prepare the local desktop connection.");
    const done = once(server, "close");
    const timeout = setTimeout(() => {
      server.close();
      server.closeAllConnections();
    }, ttl);
    timeout.unref();
    server.once("close", () => clearTimeout(timeout));
    await start("ao://sandbox/" + address.port + "/" + key);
    await done;
    if (!used)
      throw Error(
        "Agent Orchestrator did not accept the link. Try opening it again.",
      );
    if (sessions.details(target) !== endpoint)
      throw Error("The harness changed. Try opening it again.");
  } finally {
    server.close();
    server.closeAllConnections();
  }
}
