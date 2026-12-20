import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { homedir } from "node:os";
import { delimiter, isAbsolute, join } from "node:path";
import { stripVTControlCharacters as plain } from "node:util";
import {
  sandboxId,
  catalog,
  inventory,
  detail,
  type Action,
  type SandboxService,
} from "./service.ts";
import { invocation, type Invocation } from "./commands.ts";

function executable() {
  const windows = process.platform === "win32";
  const installed = windows
    ? join(
        process.env.LOCALAPPDATA || join(homedir(), "AppData", "Local"),
        "asb",
        "bin",
      )
    : join(homedir(), ".local", "bin");
  const dirs = [...(process.env.PATH || "").split(delimiter), installed];
  const binary =
    process.env.ASB_DESKTOP_CLI ||
    dirs
      .filter(isAbsolute)
      .map((dir) => join(dir, windows ? "asb.exe" : "asb"))
      .find((path) => existsSync(path));
  if (!binary || !isAbsolute(binary) || !existsSync(binary))
    throw Error(
      "Install asb on PATH or set ASB_DESKTOP_CLI to its absolute path, then refresh.",
    );
  return binary;
}

export function terminalCommand(
  platform: string,
  binary: string,
  args: string[],
): [string, string[]] {
  if (platform === "win32") return ["wt.exe", ["new-tab", binary, ...args]];
  if (platform === "darwin") {
    // AppleScript quotes each argument for Terminal, including the executable path.
    const script = `on run argv
 set cmd to ""
 repeat with arg in argv
 set cmd to cmd & " " & quoted form of (contents of arg)
 end repeat
 tell application "Terminal"
 activate
 do script cmd
 end tell
 end run`;
    return ["/usr/bin/osascript", ["-e", script, binary, ...args]];
  }
  return ["x-terminal-emulator", ["-e", binary, ...args]];
}

export type Run = (
  command: Invocation,
  progress?: (chunk: string) => void,
) => Promise<string>;
const limit = 256 * 1024;
export const run: Run = async ({ args, cwd, terminal }, progress) => {
  const binary = executable();
  const [file, argv] = terminal
    ? terminalCommand(process.platform, binary, args)
    : [binary, args];
  return new Promise((resolve, reject) => {
    const child = spawn(file, argv, {
      cwd: cwd || homedir(),
      windowsHide: !terminal,
      stdio:
        terminal && process.platform === "linux"
          ? "ignore"
          : ["ignore", "pipe", "pipe"],
      env: {
        ...process.env,
        ...(!terminal && { NO_COLOR: "1", GIT_TERMINAL_PROMPT: "0" }),
      },
    });
    if (terminal && process.platform === "linux") {
      child.once("error", reject);
      child.once("spawn", () => {
        child.unref();
        resolve(
          "Terminal launched. Follow the command there and refresh when finished.",
        );
      });
      return;
    }
    let output = "",
      stdout = "";
    const json = args.at(-1) === "--json";
    function append(chunk: string) {
      output = (output + chunk).slice(-limit);
      progress?.(plain(chunk));
    }
    child.stdout!.setEncoding("utf8").on("data", (chunk: string) => {
      if (json) stdout += chunk;
      append(chunk);
    });
    child.stderr!.setEncoding("utf8").on("data", append);
    child.once("error", (e) =>
      reject(
        Error(terminal ? "Could not open a terminal. " + e.message : e.message),
      ),
    );
    child.once("close", (code, signal) => {
      if (code !== 0)
        reject(
          Error(
            plain(output.trim()) || `${file} exited with ${signal || code}.`,
          ),
        );
      else
        resolve(
          terminal
            ? "Terminal opened. Follow the command there and refresh when finished."
            : plain(json ? stdout : output).trim(),
        );
    });
  });
};

// A config auto-pull can print a one-line notice before the JSON document.
function parse(raw: string) {
  try {
    return JSON.parse(raw.replace(/^config repo updated: .*\r?\n/, ""));
  } catch {
    throw Error("Unexpected asb output. Check the installed CLI version.");
  }
}

export class CliService implements SandboxService {
  private run: Run;
  constructor(runner: Run = run) {
    this.run = runner;
  }
  async catalog() {
    try {
      return catalog.parse(
        parse(await this.run({ args: ["config", "show", "--json"] })),
      );
    } catch (error) {
      if (!String(error).includes("unknown flag: --json")) throw error;
      const legacy = await this.run({ args: ["config", "show"] });
      const url = legacy.match(/^url:\s+(.+)$/m)?.[1];
      return {
        repository: url
          ? {
              url,
              lastCommit: legacy.match(/^last commit:\s+(.+)$/m)?.[1] || "",
            }
          : null,
        profiles: [],
        agents: [],
        harnesses: [],
      };
    }
  }
  async list() {
    return inventory.parse(parse(await this.run({ args: ["list", "--json"] })))
      .sandboxes;
  }
  async inspect(id: string) {
    sandboxId.parse(id);
    const record = detail.parse(
      parse(await this.run({ args: ["show", id, "--json"] })),
    );
    if (record.id !== id)
      throw Error("Sandbox identity changed. Refresh the inventory.");
    return record;
  }
  async perform(action: Action, progress: (text: string) => void) {
    return this.run(invocation(action), progress);
  }
}
