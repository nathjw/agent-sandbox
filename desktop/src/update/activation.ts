// Adapted for Agent Sandbox from Agent Orchestrator thin-client/update/activation.ts (Apache-2.0, see LICENSE-AO).
import { randomUUID } from "node:crypto";
import {
  link,
  mkdir,
  readFile,
  rename,
  unlink,
  writeFile,
} from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import {
  exists,
  installation,
  parseVersions,
  readTransaction,
  removeTree,
  workDirectory,
  type Installation,
  type Transaction,
} from "./install.ts";
import { launch, startMonitor } from "./native.ts";
import { check, compareStable } from "./releases.ts";

function alive(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return (error as NodeJS.ErrnoException).code !== "ESRCH";
  }
}

async function move(from: string, to: string) {
  // A Windows scanner or a concurrent launcher can briefly hold a handle.
  for (let attempt = 0; ; attempt++) {
    try {
      await rename(from, to);
      return;
    } catch (error) {
      if (
        attempt >= 20 ||
        !["EACCES", "EPERM", "EBUSY"].includes(
          (error as NodeJS.ErrnoException).code ?? "",
        )
      )
        throw error;
      await delay(150);
    }
  }
}

function switched(tx: Transaction) {
  return tx.tag + "\n" + parseVersions(tx.original) + "\n";
}

async function pointer(root: string, work: string, versions: string) {
  const temp = join(work, randomUUID());
  await writeFile(temp, versions, { flag: "wx", flush: true });
  await move(temp, join(root, "versions"));
}

async function finish(root: string, tx: Transaction, success: boolean) {
  const work = workDirectory(root, tx.id);
  check((await readTransaction(root))?.id === tx.id);
  const versions = await readFile(join(root, "versions"), "utf8");
  const candidate = join(root, "releases", tx.tag);
  if (success) {
    check(versions === switched(tx));
  } else if (await exists(join(candidate, ".update-" + tx.id))) {
    // Until our package moves into place, the journal may still be
    // awaiting revalidation against a newer manual installation.
    check(versions === switched(tx) || versions === tx.original);
    if (versions !== tx.original) await pointer(root, work, tx.original);
    await move(candidate, join(work, "failed"));
  }
  await unlink(join(root, ".activate"));
  await removeTree(work);
}

async function waitFor(file: string, alive: () => boolean, timeout: number) {
  const deadline = Date.now() + timeout;
  while (!(await exists(file))) {
    if (!alive() || Date.now() >= deadline) return false;
    await delay(100);
  }
  return true;
}

// The old binary supervises the switch using a separate Electron profile.
// It must acknowledge the handoff before we close the working desktop.
export async function activate(
  install: Installation,
  tag: string,
  folder: string,
) {
  const { root, current, versions: original } = install;
  check(compareStable(tag, current) > 0);
  const tx = { id: randomUUID(), parent: process.pid, original, tag };
  const lock = join(root, ".activate");
  const destination = join(root, "releases", tag);
  const work = workDirectory(root, tx.id);
  await mkdir(work);
  try {
    // Publish a flushed journal and acquire the lock in one no-replace
    // operation. A directory rename could replace an empty installer lock.
    const journal = join(work, "update.json");
    await writeFile(journal, JSON.stringify(tx), { flag: "wx", flush: true });
    await link(journal, lock);
  } catch (error) {
    await removeTree(work);
    throw error;
  }
  try {
    const latest = await installation(current.slice(1));
    check(latest.versions === original && !(await exists(destination)));
    await writeFile(join(folder, ".update-" + tx.id), "", { flag: "wx" });
    await move(folder, destination);
    const child = startMonitor(root, tx.id);
    let running = true;
    child.once("error", () => {
      running = false;
    });
    child.once("exit", () => {
      running = false;
    });
    child.unref();
    check(
      (await waitFor(join(work, "monitor"), () => running, 20_000)) && running,
    );
  } catch (error) {
    await finish(root, tx, false);
    throw error;
  }
}

async function runTrial(root: string, work: string, tx: Transaction) {
  // The shortcut must remain bootable even if the monitor or machine
  // dies. Only commit versions after a successful renderer handoff.
  const child = launch(root, { tag: tx.tag, id: tx.id });
  let ready = false;
  let running = true;
  const exited = new Promise<void>((resolve) => {
    const done = () => {
      running = false;
      resolve();
    };
    child.once("exit", done);
    // An error on an already spawned process (e.g. a failed kill)
    // is not proof that it released its profile.
    child.on("error", () => {
      if (!child.pid) done();
    });
  });
  try {
    if (
      (await waitFor(join(work, "ready"), () => running, 60_000)) &&
      running
    ) {
      check((await readFile(join(work, "ready"), "utf8")) === tx.id);
      check((await readFile(join(root, "versions"), "utf8")) === tx.original);
      check(running);
      await pointer(root, work, switched(tx));
      ready = true;
      child.unref();
    }
  } finally {
    if (!ready && running) {
      child.kill("SIGKILL");
      await exited;
    }
  }
  return ready;
}

export async function monitor(install: Installation, id: string) {
  const { root } = install;
  const tx = await readTransaction(root);
  check(tx?.id === id && tx.original === install.versions && alive(tx.parent));
  const work = workDirectory(root, id);
  await writeFile(join(work, "monitor"), String(process.pid), { flag: "wx" });
  // Wait for all profile and single-instance handles to be released.
  for (let i = 0; alive(tx.parent); i++) {
    if (i === 300 || !(await exists(work))) return;
    await delay(100);
  }
  let ready = false;
  try {
    check(
      (await readTransaction(root))?.id === id &&
        (await readFile(join(root, "versions"), "utf8")) === tx.original,
    );
    ready = await runTrial(root, work, tx);
  } finally {
    // Windows can keep files locked even after the launcher exits. Once
    // the pointer is restored, cleanup must not prevent recovery.
    try {
      await finish(root, tx, ready);
    } finally {
      if (
        !ready &&
        (await readFile(join(root, "versions"), "utf8")) === tx.original
      ) {
        const previous = launch(root);
        previous.on("error", () => {});
        previous.unref();
      }
    }
  }
}

// Called after mounting the trusted UI. An interrupted monitor can leave its
// journal either side of the atomic pointer change. Never break installer locks.
export async function acknowledge(install: Installation) {
  const { root, versions } = install;
  const tx = await readTransaction(root);
  if (!tx) return process.env.ASB_DESKTOP_ATTEMPT === "retry";
  const work = workDirectory(root, tx.id);
  const file = join(work, "monitor");
  const pid = (await exists(file))
    ? Number(await readFile(file, "utf8"))
    : undefined;
  if (versions === switched(tx) && process.env.ASB_DESKTOP_ATTEMPT === tx.id) {
    const pending = join(work, "ready-" + tx.id);
    await writeFile(pending, tx.id, { flag: "wx" });
    await move(pending, join(work, "ready"));
    // Keep the window hidden and the app inactive until
    // the monitor has made this release the stable launch target.
    const deadline = Date.now() + 10_000;
    while ((await readFile(join(root, "versions"), "utf8")) !== versions) {
      check(Date.now() < deadline);
      await delay(100);
    }
    return false;
  }
  check(!alive(tx.parent) && !(pid && alive(pid)));
  const success = versions === switched(tx);
  await finish(root, tx, success);
  return !success;
}
