import { createHash } from "node:crypto";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import {
  stat,
  symlink,
  unlink,
  open,
  mkdir,
  readFile,
  lstat,
  realpath,
} from "node:fs/promises";
import { join, relative } from "node:path";
import { target, executable, cliName } from "../package.ts";

const base = "https://github.com/nathjw/agent-sandbox/releases";
export const asset = "asb-desktop-" + target + ".tar.gz";
export function check(value: unknown): asserts value {
  if (!value) throw Error("Invalid desktop release or installation.");
}
export function validTag(tag: unknown): tag is string {
  return (
    typeof tag === "string" &&
    /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(tag)
  );
}
export function compareStable(left: string, right: string) {
  check(validTag(left) && validTag(right));
  const parts = left.slice(1).split("."),
    current = right.slice(1).split(".");
  for (let i = 0; i < 3; i++) {
    const diff = BigInt(parts[i]) - BigInt(current[i]);
    if (diff) return diff > 0 ? 1 : -1;
  }
  return 0;
}

async function get(url: string, timeout: number) {
  const signal = AbortSignal.timeout(timeout);
  for (let redirects = 0; redirects <= 5; redirects++) {
    const response = await fetch(url, { redirect: "manual", signal });
    if (response.status === 200 && response.body) return response;
    await response.body?.cancel();
    const location = response.headers.get("location");
    check(response.status >= 300 && response.status < 400 && location);
    const next = new URL(location, url);
    check(next.protocol === "https:");
    url = next.href;
  }
  throw Error("Too many redirects");
}
async function bytes(url: string, limit: number) {
  const response = await get(url, 20000);
  const chunks = [];
  let length = 0;
  for await (const chunk of response.body!) {
    length += chunk.length;
    check(length <= limit);
    chunks.push(chunk);
  }
  return Buffer.concat(chunks);
}
async function metadata(url: string) {
  return (await bytes(url, 256)).toString("utf8").trim();
}

async function releaseAsset(
  repo: "agent-orchestrator" | "agent-sandbox",
  name: string,
  tag?: string,
) {
  const endpoint = tag ? "tags/" + tag : "latest";
  const raw = await bytes(
    "https://api.github.com/repos/nathjw/" + repo + "/releases/" + endpoint,
    1024 ** 2,
  );
  const release = JSON.parse(raw.toString());
  check(
    release.immutable === true &&
      release.draft === false &&
      release.prerelease === false &&
      validTag(release.tag_name) &&
      (!tag || tag === release.tag_name) &&
      Array.isArray(release.assets),
  );
  const matches = release.assets.filter(
    (a: { name: string }) => a.name === name,
  );
  check(
    matches.length === 1 &&
      matches[0].state === "uploaded" &&
      typeof matches[0].digest === "string" &&
      /^sha256:[0-9a-f]{64}$/.test(matches[0].digest),
  );
  return { tag: release.tag_name, digest: matches[0].digest as string };
}

export async function clientInstaller(windows: boolean) {
  const name = windows ? "install-client.ps1" : "install-client.sh";
  const { tag, digest } = await releaseAsset("agent-orchestrator", name);
  const script = await bytes(
    "https://github.com/nathjw/agent-orchestrator/releases/download/" +
      tag +
      "/" +
      name,
    1024 ** 2,
  );
  check(
    script.length &&
      digest === "sha256:" + createHash("sha256").update(script).digest("hex"),
  );
  return script;
}
export async function latest() {
  const tag = await metadata(base + "/latest/download/VERSION");
  check(validTag(tag));
  return tag;
}
export async function download(
  tag: string,
  archive: string,
  progress: (percent?: number) => void,
) {
  check(validTag(tag));
  const url = base + "/download/" + tag + "/" + asset;
  const { digest } = await releaseAsset("agent-sandbox", asset, tag);
  const expected = await metadata(url + ".sha256");
  const response = await get(url, 600000);
  const size = Number(response.headers.get("content-length"));
  const hash = createHash("sha256");
  let received = 0,
    last = -1;
  const file = await open(archive, "wx", 0o600);
  try {
    for await (const chunk of response.body!) {
      received += chunk.length;
      check(received <= 512 * 1024 ** 2);
      hash.update(chunk);
      await file.writeFile(chunk);
      const percent = Math.floor((100 * received) / size);
      if (size > 0 && percent !== last) {
        progress(percent);
        last = percent;
      }
    }
  } finally {
    await file.close();
  }
  progress();
  const actual = hash.digest("hex");
  check(
    received > 0 &&
      (!size || size === received) &&
      digest === "sha256:" + actual &&
      expected === actual + "  " + asset,
  );
}

export async function stage(
  tag: string,
  scratch: string,
  progress: (percent?: number) => void,
) {
  const archive = join(scratch, "archive");
  await download(tag, archive, progress);
  const folder = join(scratch, "package");
  await mkdir(folder);
  const tar =
    process.platform === "win32"
      ? join(process.env.SystemRoot || "C:\\Windows", "System32", "tar.exe")
      : "/usr/bin/tar";
  await promisify(execFile)(tar, ["-xzf", archive, "-C", folder], {
    windowsHide: true,
    timeout: 180000,
    env: { ...process.env, TAR_OPTIONS: "", GZIP: "" },
  });
  const base = await realpath(folder);
  for (const file of [
    executable(folder),
    join(folder, cliName),
    ...(process.platform === "win32" ? [join(folder, "launch.exe")] : []),
    join(folder, "BUILD"),
  ]) {
    const stat = await lstat(file);
    check(
      stat.isFile() &&
        stat.size > 0 &&
        !relative(base, await realpath(file)).startsWith(".."),
    );
  }
  check(
    (await readFile(join(folder, "BUILD"), "utf8")).trim() ===
      tag + " " + target,
  );
  if (process.platform === "linux") {
    for (const helper of [
      "/opt/google/chrome/chrome-sandbox",
      "/usr/lib/chromium/chrome-sandbox",
      "/usr/lib/chromium-browser/chrome-sandbox",
    ]) {
      const info = await stat(helper).catch(() => undefined);
      if (info?.uid === 0 && (info.mode & 0o7777) === 0o4755) {
        const local = join(folder, "app", "chrome-sandbox");
        await unlink(local).catch((error) => {
          if (error.code !== "ENOENT") throw error;
        });
        await symlink(helper, local);
        break;
      }
    }
  }
  return folder;
}
