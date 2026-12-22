import { CliHarnesses } from "./harness.ts";
import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { homedir } from "node:os";
import { delimiter, isAbsolute, join } from "node:path";
import { stripVTControlCharacters as plain } from "node:util";
import {
  configDocuments,
  configChange,
  configPull,
  configApplied,
  configPublished,
  type ConfigChange,
  type ConfigPull,
  sandboxId,
  secretTarget,
  type SecretTarget,
  catalog,
  bindingReport,
  softwareReport,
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
  signal?: AbortSignal,
  input?: string,
) => Promise<string>;
const limit = 256 * 1024;
class DirtyDestinationError extends Error {}

export function cliFailure(
  args: string[],
  code: number | null,
  stderr: string,
  message: string,
) {
  // Warnings and sync debug output can precede the CLI error. Check the
  // complete error from its first line so a guest's quoted refusal never
  // qualifies, even when it is the last line of stderr.
  const start = stderr.search(/^error: /m);
  if (
    code === 1 &&
    args[0] === "sync" &&
    (args[1] === "push" || args[1] === "pull") &&
    start !== -1 &&
    stderr.length < limit &&
    stderr.slice(start).replace(/\r?\n$/, "") ===
      `error: sync ${args[1]} refused: destination has uncommitted changes (use --force to stash the destination, or --full)`
  )
    return new DirtyDestinationError(message);
  return Error(message);
}

export const run: Run = async (
  { args, cwd, terminal },
  progress,
  signal,
  input,
) => {
  if (cwd && !existsSync(join(cwd, ".git")))
    throw Error(
      "Choose the root of a Git repository. This folder has no .git entry.",
    );
  const binary = executable();
  const [file, argv] = terminal
    ? terminalCommand(process.platform, binary, args)
    : [binary, args];
  return new Promise((resolve, reject) => {
    const child = spawn(file, argv, {
      signal,
      cwd: cwd || homedir(),
      windowsHide: !terminal,
      stdio:
        terminal && process.platform === "linux"
          ? "ignore"
          : [input === undefined ? "ignore" : "pipe", "pipe", "pipe"],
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
    if (input !== undefined) {
      child.stdin!.on("error", () =>
        reject(Error("Could not send input to the CLI.")),
      );
      child.stdin!.end(input);
    }
    let truncated = false;
    let output = "",
      stdout = "";
    const json = args.at(-1) === "--json" && !args.includes("--");
    function append(chunk: string) {
      if (output.length + chunk.length > limit) truncated = true;
      output = (output + chunk).slice(-limit);
      progress?.(plain(chunk));
    }
    child.stdout!.setEncoding("utf8").on("data", (chunk: string) => {
      if (json) stdout += chunk;
      append(chunk);
    });
    let stderr = "";
    child.stderr!.setEncoding("utf8").on("data", (chunk: string) => {
      // Preserve the beginning even when the combined output rolls over.
      if (args[0] === "sync") stderr = (stderr + chunk).slice(0, limit);
      append(chunk);
    });
    child.once("error", (e) =>
      reject(
        Error(terminal ? "Could not open a terminal. " + e.message : e.message),
      ),
    );
    child.once("close", (code, signal) => {
      if (truncated)
        output = "[Showing the end of a long command log]\n" + output;
      // An update can succeed for some tools and fail for others. Its
      // structured result contains all per-tool errors even on exit 1.
      if (
        code === 1 &&
        json &&
        args[0] === "update" &&
        stdout.trim().endsWith("}")
      )
        return resolve(stdout.trim());
      if (code !== 0)
        reject(
          cliFailure(
            args,
            code,
            stderr,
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

function displayUrl(url: string) {
  return url.replace(/(https?:\/\/)[^/\s]+@/gi, "$1");
}

export class CliService implements SandboxService {
  readonly harnesses = new CliHarnesses(executable);
  private run: Run;
  constructor(runner: Run = run) {
    this.run = runner;
  }
  async ensureGatewayRenewal() {
    await this.run({ args: ["auth", "ensure-renewal"] });
  }
  async documents() {
    return configDocuments.parse(
      parse(await this.run({ args: ["config", "documents", "--json"] })),
    );
  }
  async publish(change: ConfigChange) {
    const body = JSON.stringify(configChange.parse(change));
    return configPublished.parse(
      parse(
        await this.run(
          { args: ["config", "publish", "--json"] },
          undefined,
          undefined,
          body,
        ),
      ),
    );
  }
  async mergeStatus(request: import("./service.ts").Published) {
    const input = JSON.stringify(configPublished.parse(request));
    return configPublished.parse(
      parse(
        await this.run(
          { args: ["config", "merge-status", "--json"] },
          undefined,
          undefined,
          input,
        ),
      ),
    );
  }
  async apply(request: ConfigPull) {
    const body = JSON.stringify(configPull.parse(request));
    return configApplied.parse(
      parse(
        await this.run(
          { args: ["config", "apply", "--json"] },
          undefined,
          undefined,
          body,
        ),
      ),
    );
  }
  async catalog() {
    try {
      const choices = catalog.parse(
        parse(await this.run({ args: ["config", "show", "--json"] })),
      );
      if (choices.repository)
        choices.repository.url = displayUrl(choices.repository.url);
      return choices;
    } catch (error) {
      if (!String(error).includes("unknown flag: --json")) throw error;
      const legacy = await this.run({ args: ["config", "show"] });
      const url = legacy.match(/^url:\s+(.+)$/m)?.[1];
      return {
        repository: url
          ? {
              url: displayUrl(url),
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
  async storeSecret(request: SecretTarget, value: string) {
    const { scope, binding } = secretTarget.parse(request);
    if (!value || /[\x00-\x1f\x7f]/.test(value))
      throw Error("Enter a nonempty secret without control characters.");
    const args = ["secret", "add", scope];
    if ("preset" in binding) args.push(binding.preset);
    else {
      args.push(
        binding.name,
        "--host",
        binding.host,
        "--header",
        binding.header,
        "--scheme",
        binding.scheme,
      );
      if (binding.scheme === "basic") {
        if (!binding.username)
          throw Error("Enter the Basic authentication username.");
        args.push("--username", binding.username);
      }
    }
    // Input travels only on stdin. Never forward subprocess text to the UI.
    try {
      await this.run({ args }, undefined, undefined, value);
    } catch {
      throw Error(
        "Could not store this secret. Check the binding details and local secret store.",
      );
    }
  }
  async perform(
    action: Action,
    progress: (text: string) => void,
    signal?: AbortSignal,
  ) {
    const command = invocation(action);
    if (action.kind === "bindings") {
      const report = bindingReport.parse(
        parse(await this.run(command, undefined, signal)),
      );
      if (report.scope !== action.scope)
        throw Error("Binding scope changed. Check again.");
      return report;
    }
    if (action.kind === "checkUpdates" || action.kind === "applyUpdates") {
      return softwareReport.parse(
        parse(await this.run(command, undefined, signal)),
      );
    }
    try {
      return await this.run(command, progress, signal);
    } catch (error) {
      if (error instanceof DirtyDestinationError)
        return { dirtyDestination: error.message };
      throw error;
    }
  }
}
