import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { homedir } from "node:os";
import { stripVTControlCharacters } from "node:util";
import { z } from "zod";
import {
  HarnessResponse as endpoint,
  HarnessCommand,
  FailureResponse,
} from "./contracts.generated.ts";
import type {
  HarnessSession,
  HarnessService,
  HarnessTarget,
} from "./service.ts";

type Endpoint = z.infer<typeof endpoint>;
type Entry = {
  state: HarnessSession;
  child?: ChildProcessWithoutNullStreams;
  endpoint?: Endpoint;
};
function key(t: HarnessTarget) {
  return t.id + "/" + t.harness;
}

// stdout is reserved for the credential-bearing response. Only a validated
// loopback origin and the presence of a code are exposed in renderer state.
function connection(record: unknown): Endpoint {
  const data = endpoint.parse(record);
  const url = new URL(data.url);
  if (
    !/^https?:\/\/127\.0\.0\.1:\d+(?:[/?#]|$)/.test(data.url) ||
    url.hostname !== "127.0.0.1" ||
    url.username ||
    url.password ||
    /[\x00-\x20\\]/.test(data.url)
  )
    throw Error("Unexpected harness address.");
  return { ...data, url: url.href };
}

export class CliHarnesses implements HarnessService {
  private entries = new Map<string, Entry>();
  private executable: () => string;
  private launch: typeof spawnCli;
  private notify: () => void = () => {};
  constructor(executable: () => string, launch = spawnCli) {
    this.executable = executable;
    this.launch = launch;
  }
  subscribe(listener: () => void) {
    this.notify = listener;
  }
  list() {
    return Array.from(this.entries.values(), (entry) => entry.state);
  }
  get active() {
    return Array.from(this.entries.values()).some((e) => e.child);
  }
  start(target: HarnessTarget) {
    const name = key(target);
    if (this.entries.get(name)?.child)
      throw Error("This harness already has an active session.");
    const child = this.launch(this.executable(), target);
    const entry: Entry = {
      child,
      state: {
        id: target.id,
        harness: target.harness,
        phase: "Starting",
        progress: [],
      },
    };
    this.entries.set(name, entry);
    const publish = (patch: Partial<HarnessSession>) => {
      if (this.entries.get(name) !== entry) return;
      entry.state = { ...entry.state, ...patch };
      this.notify();
    };
    let failure = "";
    let pending = "";
    let status = "";
    const fail = (message: string) => {
      failure = message;
      this.stop(target);
    };
    child.stdin.on("error", () => {}); // The CLI may exit before disconnect.
    child.stdout.setEncoding("utf8").on("data", (chunk: string) => {
      if (entry.state.phase !== "Starting") return;
      pending += chunk;
      if (pending.length > 65536) return fail("Invalid connection response.");
      let end;
      while ((end = pending.indexOf("\n")) >= 0) {
        const line = pending.slice(0, end).trim();
        pending = pending.slice(end + 1);
        if (!line) continue;
        try {
          const record: unknown = JSON.parse(line);
          if (FailureResponse.safeParse(record).success)
            return fail(
              "Unable to start the harness. Check the session progress.",
            );
          const endpoint = connection(record);
          pending = "";
          entry.endpoint = endpoint;
          publish({
            phase: "Running",
            address: new URL(endpoint.url).origin,
            guestPort: endpoint.guestPort,
            pairing: !!endpoint.credential,
          });
        } catch {
          fail("Invalid harness connection details.");
        }
        return;
      }
    });
    // Assemble lines before redaction so split writes cannot expose URL fragments.
    child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
      status += chunk;
      const lines = status.split(/[\r\n]+/);
      status = lines.pop()!;
      if (status.length > 65536) return fail("Harness status line too long.");
      const safe = lines
        .map((line) => stripVTControlCharacters(line).trim())
        .filter(Boolean)
        .map((line) =>
          line
            .replace(
              /https?:\/\/\S+|(?:pairing code|password|token)\s*[:=].*/gi,
              "[redacted]",
            )
            .slice(0, 500),
        );
      if (safe.length)
        publish({ progress: [...entry.state.progress, ...safe].slice(-60) });
    });
    child.on("error", () => {
      failure = "Unable to run the harness CLI.";
    });
    child.once("close", (code) => {
      const stopped = entry.state.phase === "Disconnecting";
      entry.child = undefined;
      entry.endpoint = undefined;
      const error =
        failure ||
        (!stopped && (code !== 0 || entry.state.phase === "Starting")
          ? entry.state.progress.at(-1) ||
            "The harness CLI stopped unexpectedly."
          : "");
      publish({
        phase: error ? "Failed" : "Disconnected",
        address: undefined,
        guestPort: undefined,
        pairing: false,
        error,
      });
    });
    this.notify();
  }
  stop(target: HarnessTarget) {
    const entry = this.entries.get(key(target));
    if (!entry?.child || entry.state.phase === "Disconnecting") return;
    entry.state = {
      ...entry.state,
      phase: "Disconnecting",
      address: undefined,
      guestPort: undefined,
      pairing: false,
    };
    entry.endpoint = undefined;
    this.notify();
    const child = entry.child;
    child.stdin.end();
    const timeout = setTimeout(() => {
      if (entry.child === child) child.kill("SIGKILL");
    }, 5000);
    timeout.unref();
    child.once("close", () => clearTimeout(timeout));
  }
  stopAll() {
    for (const { state } of this.entries.values()) this.stop(state);
  }
  details(target: HarnessTarget) {
    const entry = this.entries.get(key(target));
    if (!entry?.endpoint || entry.state.phase !== "Running")
      throw Error("This tunnel is no longer connected.");
    return entry.endpoint;
  }
  dismiss(target: HarnessTarget) {
    const entry = this.entries.get(key(target));
    if (entry && !entry.child) {
      this.entries.delete(key(target));
      this.notify();
    }
  }
}
function spawnCli(binary: string, request: HarnessTarget) {
  const { id, harness } = HarnessCommand.parse(request);
  return spawn(binary, ["harness", harness, id, "--desktop", "--json"], {
    windowsHide: true,
    cwd: homedir(),
    stdio: "pipe",
    env: {
      ...process.env,
      NO_COLOR: "1",
      GIT_TERMINAL_PROMPT: "0",
      ASB_NO_UPDATE_CHECK: "1",
    },
  });
}
