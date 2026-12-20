import { mkdtemp } from "node:fs/promises";
import { join } from "node:path";
import { acknowledge, activate } from "./activation.ts";
import { removeTree, type Installation } from "./install.ts";
import { compareStable, latest, stage } from "./releases.ts";

export interface Update {
  current: string;
  phase:
    | "unmanaged"
    | "idle"
    | "checking"
    | "available"
    | "downloading"
    | "verifying"
    | "restarting"
    | "failed";
  tag?: string;
  percent?: number;
  error?: string;
}
export class Updater {
  state: Update;
  private install: Installation;
  private notify: (update: Update) => void;
  private exit: () => void;
  private timer?: NodeJS.Timeout;
  private dismissed?: string;
  private retry = 60_000;
  private started = false;
  constructor(
    install: Installation,
    notify: (update: Update) => void,
    exit: () => void,
  ) {
    this.state = { phase: "idle", current: install.current };
    this.install = install;
    this.notify = notify;
    this.exit = exit;
  }
  get busy() {
    return ["downloading", "verifying", "restarting"].includes(
      this.state.phase,
    );
  }
  private publish(update: Omit<Update, "current">) {
    this.state = { current: this.install.current, ...update };
    this.notify(this.state);
  }
  private schedule(ms = 30 * 60_000) {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => void this.check(), ms);
    this.timer.unref();
  }
  async start() {
    if (this.started) return;
    const rolledBack = await acknowledge(this.install);
    this.started = true;
    if (rolledBack) {
      this.publish({
        phase: "failed",
        error:
          "The new version could not start. The previous desktop is active.",
      });
      this.schedule();
    } else void this.check();
  }
  async check(manual = false) {
    if (!this.started || this.busy || this.state.phase === "checking") return;
    clearTimeout(this.timer);
    if (manual) this.dismissed = undefined;
    this.publish({ phase: "checking" });
    try {
      const tag = await latest();
      this.retry = 60_000;
      if (
        compareStable(tag, this.install.current) > 0 &&
        tag !== this.dismissed
      )
        this.publish({ phase: "available", tag });
      else this.publish({ phase: "idle" });
      this.schedule();
    } catch {
      this.publish({
        phase: "failed",
        error: "Could not check GitHub for updates. Retrying automatically.",
      });
      this.schedule(this.retry);
      this.retry = Math.min(15 * 60_000, this.retry * 2);
    }
  }
  later() {
    if (this.state.phase !== "available") return;
    this.dismissed = this.state.tag;
    this.publish({ phase: "idle" });
  }
  async apply(tag: unknown) {
    if (
      this.state.phase !== "available" ||
      !this.state.tag ||
      this.state.tag !== tag
    )
      return;
    clearTimeout(this.timer);
    this.publish({ phase: "downloading", tag });
    let scratch: string | undefined;
    try {
      scratch = await mkdtemp(join(this.install.root, ".update-"));
      const folder = await stage(tag, scratch, (percent) =>
        this.publish({
          phase: percent === undefined ? "verifying" : "downloading",
          tag,
          percent,
        }),
      );
      this.publish({ phase: "restarting", tag });
      await activate(this.install, tag, folder);
    } catch {
      this.publish({
        phase: "failed",
        error:
          "Could not install the update. The current desktop is still active.",
      });
      this.schedule();
      return;
    } finally {
      if (scratch) await removeTree(scratch);
    }
    this.exit();
  }
}
