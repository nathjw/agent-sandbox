import type { z } from "zod";
import * as schema from "./contracts.generated.ts";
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
  type InspectRequest,
  type ResourcesRequest,
  type Progress,
  type Result,
  secretTarget,
  type SecretTarget,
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

export type Run = (
  command: Invocation,
  progress?: (chunk: Progress) => void,
  signal?: AbortSignal,
  input?: string,
) => Promise<string>;
const limit = 256 * 1024;
class DirtyDestinationError extends Error {}

function parse(raw: string) {
  try {
    return JSON.parse(raw) as unknown;
  } catch {
    throw Error("Unexpected asb output. Check the installed CLI version.");
  }
}

export function cliFailure(
  args: string[],
  code: number | null,
  stdout: string,
  fallback: string,
  diagnostics = "",
) {
  try {
    const failure = schema.FailureResponse.parse(parse(stdout));
    const message = plain(failure.message);
    const detail = (
      diagnostics && !diagnostics.endsWith(message)
        ? diagnostics + "\n" + message
        : diagnostics || message
    ).slice(-limit);
    if (
      code === 1 &&
      args[0] === "sync" &&
      ["push", "pull"].includes(args[1]) &&
      failure.code === "dirtyDestination"
    )
      return new DirtyDestinationError(detail);
    return Error(detail);
  } catch {
    /* A malformed response never authorizes retry. */
  }
  return Error(fallback);
}

export const run: Run = async ({ args, cwd }, progress, signal, input) => {
  if (cwd && !existsSync(join(cwd, ".git")))
    throw Error(
      "Choose the root of a Git repository. This folder has no .git entry.",
    );
  const file = executable();
  const stream = args[0] === "gateway" && args[1] === "logs";
  return new Promise((resolve, reject) => {
    const child = spawn(file, args, {
      signal,
      cwd: cwd || homedir(),
      windowsHide: true,
      stdio: [input === undefined ? "ignore" : "pipe", "pipe", "pipe"],
      env: { ...process.env, NO_COLOR: "1", GIT_TERMINAL_PROMPT: "0" },
    });
    if (input !== undefined) {
      child.stdin!.on("error", () =>
        reject(Error("Could not send input to the CLI.")),
      );
      child.stdin!.end(input);
    }
    let finalRecord: string | undefined;
    let execBytes = 0;
    let stdout = "",
      stderr = "";
    child.stdout!.setEncoding("utf8").on("data", (chunk: string) => {
      if (args[0] === "exec") {
        // Keep draining oversized responses without retaining or parsing partial JSON.
        if (execBytes > limit) return;
        execBytes += Buffer.byteLength(chunk);
        if (execBytes > limit) {
          stdout = "";
          return;
        }
      }
      stdout += chunk;
      if (!stream) return;
      try {
        let end;
        while ((end = stdout.indexOf("\n")) >= 0) {
          const line = stdout.slice(0, end);
          stdout = stdout.slice(end + 1);
          if (finalRecord !== undefined || line.length > limit)
            throw Error("Invalid gateway log record.");
          const record = parse(line);
          if (
            schema.CompletionResponse.safeParse(record).success ||
            schema.FailureResponse.safeParse(record).success
          )
            finalRecord = line;
          else progress?.(schema.GatewayLogResponse.parse(record));
        }
        if (stdout.length > limit) throw Error("Invalid gateway log record.");
      } catch (error) {
        child.kill();
        reject(error);
      }
    });
    child.stderr!.setEncoding("utf8").on("data", (chunk: string) => {
      stderr = (stderr + chunk).slice(-limit);
      if (!stream) progress?.(plain(chunk));
    });
    child.once("error", reject);
    child.once("close", (code, signal) => {
      if (execBytes > limit)
        return reject(
          Error(
            `Guest execution response exceeds the 256 KiB limit (asb exited with ${signal || code}).`,
          ),
        );
      const diagnostics = plain(stderr.trim());
      const message =
        diagnostics || file + " exited with " + (signal || code) + ".";
      if (stream) {
        if (stdout.trim() || !finalRecord) return reject(Error(message));
        stdout = finalRecord;
      }
      if (code !== 0) {
        try {
          const data = parse(stdout);
          if (
            code === 1 &&
            args[0] === "update" &&
            schema.SoftwareResponse.safeParse(data).success
          )
            return resolve(stdout);
          if (args[0] === "exec") {
            const execution = schema.ExecuteResponse.safeParse(data);
            if (execution.success)
              return reject(
                Error(
                  plain(execution.data.stdout + execution.data.stderr) ||
                    message,
                ),
              );
          }
          return reject(
            cliFailure(
              args,
              code,
              stdout,
              message,
              progress ? diagnostics : "",
            ),
          );
        } catch {
          /* Missing JSON on process or CLI version failures. */
        }
        return reject(Error(message));
      }
      resolve(stdout);
    });
  });
};

function displayUrl(url: string) {
  return url.replace(/(https?:\/\/)[^/\s]+@/gi, "$1");
}

export class CliService implements SandboxService {
  readonly harnesses = new CliHarnesses(executable);
  private run: Run;
  constructor(runner: Run = run) {
    this.run = runner;
  }
  async ensureGatewayRenewal(
    request: z.infer<typeof schema.EnsureRenewalCommand> = {},
  ) {
    schema.EnsureRenewalCommand.parse(request);
    return schema.RenewalResponse.parse(
      parse(await this.run({ args: ["auth", "ensure-renewal", "--json"] })),
    );
  }
  async documents(request: z.infer<typeof schema.DocumentsRequest> = {}) {
    schema.DocumentsRequest.parse(request);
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
  async mergeStatus(request: z.infer<typeof schema.MergeStatusRequest>) {
    const input = JSON.stringify(schema.MergeStatusRequest.parse(request));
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
  async catalog(request: z.infer<typeof schema.CatalogRequest> = {}) {
    schema.CatalogRequest.parse(request);
    const choices = schema.CatalogResponse.parse(
      parse(await this.run({ args: ["config", "show", "--json"] })),
    );
    if (choices.repository)
      choices.repository.url = displayUrl(choices.repository.url);
    return choices;
  }
  async list(request: z.infer<typeof schema.ListRequest> = {}) {
    schema.ListRequest.parse(request);
    return schema.ListResponse.parse(
      parse(await this.run({ args: ["list", "--json"] })),
    );
  }
  async resources(request: ResourcesRequest, signal: AbortSignal) {
    const { id } = schema.ResourcesRequest.parse(request);
    const sample = schema.ResourcesResponse.parse(
      parse(
        await this.run(
          { args: ["resources", id, "--json"] },
          undefined,
          signal,
        ),
      ),
    );
    if (sample.id !== id)
      throw Error("Sandbox identity changed. Refresh the inventory.");
    return sample;
  }
  async inspect(request: InspectRequest) {
    const { id } = schema.InspectRequest.parse(request);
    const record = schema.InspectResponse.parse(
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
      schema.CompletionResponse.parse(
        parse(
          await this.run(
            { args: [...args, "--json"] },
            undefined,
            undefined,
            value,
          ),
        ),
      );
    } catch {
      throw Error(
        "Could not store this secret. Check the binding details and local secret store.",
      );
    }
  }
  async perform(
    action: Action,
    progress: (text: Progress) => void,
    signal?: AbortSignal,
  ): Promise<Result> {
    const command = invocation(action);
    const quiet = [
      "bindings",
      "checkUpdates",
      "applyUpdates",
      "authStatus",
    ].includes(action.kind);
    try {
      const data = parse(
        await this.run(command, quiet ? undefined : progress, signal),
      );
      const response = schema.responses[action.kind].parse(data);
      if (
        action.kind === "bindings" &&
        (!("scope" in response) || response.scope !== action.scope)
      )
        throw Error("Binding scope changed. Check again.");
      return response;
    } catch (error) {
      if (error instanceof DirtyDestinationError)
        return { code: "dirtyDestination", message: error.message };
      throw error;
    }
  }
}
