// Adapted for Agent Sandbox from Agent Orchestrator thin-client/update/install.ts (Apache-2.0, see LICENSE-AO).
import * as fs from "node:fs";
import { lstat, readFile } from "node:fs/promises";
import { join } from "node:path";
import { root, releaseFolder } from "../package.ts";
import { check, compareStable, validTag } from "./releases.ts";
// Electron's virtual filesystem treats .asar as a directory. Never descend
// into an application archive while validating or removing an extracted tree.
const disk: typeof fs = process.versions.electron ? require("original-fs") : fs;
export async function removeTree(path: string) {
  await disk.promises
    .rm(path, { recursive: true, force: true, maxRetries: 3 })
    .catch(() => {});
}

export type Installation = { root: string; versions: string; current: string };
export async function exists(file: string) {
  try {
    await lstat(file);
    return true;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    return false;
  }
}

async function plain(file: string, directory = false) {
  const stat = await lstat(file);
  check(directory ? stat.isDirectory() : stat.isFile() && stat.size > 0);
}

export function parseVersions(versions: string) {
  const lines = versions.split("\n");
  check(
    lines.pop() === "" &&
      lines.length >= 1 &&
      lines.length <= 2 &&
      lines.every(validTag),
  );
  return lines[0];
}

export type Transaction = {
  id: string;
  parent: number;
  original: string;
  tag: string;
};

export function workDirectory(root: string, id: string) {
  return join(root, ".activate-" + id);
}

export async function readTransaction(
  root: string,
): Promise<Transaction | undefined> {
  const lock = join(root, ".activate");
  const stat = await lstat(lock, { bigint: true }).catch((error) => {
    if (error.code !== "ENOENT") throw error;
  });
  // Both manual installers own directories. Never recover those as updates.
  if (!stat?.isFile()) return;
  const tx = JSON.parse(await readFile(lock, "utf8"));
  check(
    typeof tx.id === "string" &&
      /^[a-f0-9-]{36}$/.test(tx.id) &&
      Number.isSafeInteger(tx.parent) &&
      tx.parent > 0,
  );
  check(compareStable(tx.tag, parseVersions(tx.original)) > 0);
  const work = workDirectory(root, tx.id);
  await plain(work, true);
  const journal = await lstat(join(work, "update.json"), { bigint: true });
  check(
    journal.isFile() && stat.dev === journal.dev && stat.ino === journal.ino,
  );
  return tx;
}

export async function installation(version: string): Promise<Installation> {
  const current = "v" + version;
  check(validTag(current));
  await plain(root, true);
  await plain(join(root, "releases"), true);
  await plain(join(root, "versions"));
  check(releaseFolder(version) === join(root, "releases", current));
  let versions = await readFile(join(root, "versions"), "utf8");
  const active = parseVersions(versions);
  if (current !== active) {
    // Only the monitor's specific trial can run before the pointer is
    // committed. All subsequent operations use the confirmed pair.
    const id = process.env.ASB_DESKTOP_ATTEMPT;
    check(
      id && /^[a-f0-9-]{36}$/.test(id) && compareStable(current, active) > 0,
    );
    const tx = await readTransaction(root);
    check(tx?.id === id && tx.original === versions && tx.tag === current);
    check(await exists(join(root, "releases", current, ".update-" + id)));
    versions = current + "\n" + active + "\n";
  }

  return { root, versions, current };
}
