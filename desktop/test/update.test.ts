import { test, type TestContext } from "node:test";
import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import { execFileSync } from "node:child_process";
import { tmpdir } from "node:os";
import {
  link,
  mkdir,
  mkdtemp,
  readFile,
  rm,
  writeFile,
} from "node:fs/promises";
import { join, dirname } from "node:path";
import {
  asset,
  download,
  stage,
  validTag,
  compareStable,
} from "../src/update/releases.ts";
import { acknowledge } from "../src/update/activation.ts";
import { parseVersions, exists, workDirectory } from "../src/update/install.ts";
import { Updater } from "../src/update/controller.ts";
import { cliName, executable, target } from "../src/package.ts";

const current = "v1.9.0",
  tag = "v1.10.0";
async function fixture(t: TestContext) {
  const root = await mkdtemp(join(tmpdir(), "desktop test-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  const versions = current + "\n";
  await writeFile(join(root, "versions"), versions);
  return { root, versions, current };
}

test("only stable tags and well-formed installation pointers are accepted", () => {
  for (const t of [
    "v02.0.0",
    "v0.0.0-dev",
    "v0.0.1/../",
    "1.2.3",
    "v3.0.0+build",
  ])
    assert.equal(validTag(t), false);
  assert.equal(compareStable(tag, current), 1);
  assert.equal(compareStable(current, tag), -1);
  assert.equal(compareStable(tag, tag), 0);
  for (const invalid of ["v1.0.0", "", current + "\n../\n"])
    assert.throws(() => parseVersions(invalid));
});

test("dismissal suppresses a repeated offer until manual check, stale approval is ignored", async (t) => {
  const install = await fixture(t);
  let exit = false;
  const updater = new Updater(
    install,
    () => {},
    () => {
      exit = true;
    },
  );
  const fetch = t.mock.method(
    globalThis,
    "fetch",
    async () => new Response(tag),
  );
  await updater.start();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(updater.state.tag, tag);
  updater.later();
  await updater.check();
  assert.equal(updater.state.phase, "idle");
  await updater.check(true);
  assert.equal(updater.state.phase, "available");
  await updater.apply("v2.0.0");
  assert.equal(fetch.mock.callCount(), 3);
  await updater.apply(tag);
  assert.equal(updater.state.phase, "failed");
  assert.equal(exit, false);
  assert.equal(
    await readFile(join(install.root, "versions"), "utf8"),
    install.versions,
  );
});

function inventory(data: Buffer, immutable = true) {
  return Response.json({
    tag_name: tag,
    draft: false,
    prerelease: false,
    immutable,
    assets: [
      {
        name: asset,
        state: "uploaded",
        digest: "sha256:" + createHash("sha256").update(data).digest("hex"),
      },
    ],
  });
}

test("checksum and pinned asset name are both required before extraction", async (t) => {
  const { root } = await fixture(t);
  let checksum = "0".repeat(64) + "  " + asset;
  const data = Buffer.from("invalid");
  t.mock.method(globalThis, "fetch", async (url: string) => {
    if (url.startsWith("https://api.github.com/")) return inventory(data);
    assert.ok(
      url.startsWith(
        "https://github.com/nathjw/agent-sandbox/releases/download/" +
          tag +
          "/" +
          asset,
      ),
    );
    return new Response(url.endsWith(".sha256") ? checksum : data);
  });
  await assert.rejects(download(tag, join(root, "a"), () => {}));
  checksum = createHash("sha256").update(data).digest("hex") + "  wrong";
  await assert.rejects(download(tag, join(root, "b"), () => {}));
});

test("an archive matching its checksum still needs the immutable GitHub digest", async (t) => {
  const { root } = await fixture(t);
  const data = Buffer.from("candidate");
  const checksum =
    createHash("sha256").update(data).digest("hex") + "  " + asset;
  let immutable = false;
  t.mock.method(globalThis, "fetch", async (url: string) => {
    if (url.startsWith("https://api.github.com/"))
      return inventory(immutable ? Buffer.from("other") : data, immutable);
    return new Response(url.endsWith(".sha256") ? checksum : data);
  });
  await assert.rejects(download(tag, join(root, "mutable"), () => {}));
  immutable = true;
  await assert.rejects(download(tag, join(root, "changed"), () => {}));
});

test("a verified package also has to match the selected platform and tag", async (t) => {
  const { root } = await fixture(t);
  const src = join(root, "fixture");
  await mkdir(dirname(executable(src)), { recursive: true });
  await writeFile(executable(src), "desktop");
  await writeFile(join(src, cliName), "cli");
  if (process.platform === "win32")
    await writeFile(join(src, "launch.exe"), "launcher");
  await writeFile(join(src, "BUILD"), tag + " " + target + "\n");
  const archive = join(root, "test.tar.gz");
  execFileSync("tar", ["-czf", archive, "-C", src, "."]);
  const data = await readFile(archive);
  const checksum =
    createHash("sha256").update(data).digest("hex") + "  " + asset + "\n";
  t.mock.method(globalThis, "fetch", async (url: string) =>
    url.startsWith("https://api.github.com/")
      ? inventory(data)
      : new Response(url.endsWith(".sha256") ? checksum : data),
  );
  const folder = await stage(tag, root, () => {});
  assert.equal(await readFile(executable(folder), "utf8"), "desktop");
  const other = join(root, "bad");
  await mkdir(other);
  await assert.rejects(stage("v2.0.0", other, () => {}));
});

for (const success of [true, false]) {
  test(
    "recover interrupted activation after " +
      (success ? "commit" : "failed trial"),
    async (t) => {
      const install = await fixture(t);
      const { root, versions: original } = install;
      const id = randomUUID(),
        work = workDirectory(root, id);
      await mkdir(work);
      const journal = join(work, "update.json");
      await writeFile(
        journal,
        JSON.stringify({ id, parent: 99999999, original, tag }),
      );
      await link(journal, join(root, ".activate"));
      const candidate = join(root, "releases", tag);
      await mkdir(candidate, { recursive: true });
      await writeFile(join(candidate, ".update-" + id), "");
      const versions = success ? tag + "\n" + original : original;
      await writeFile(join(root, "versions"), versions);
      assert.equal(await acknowledge({ ...install, versions }), !success);
      assert.equal(await exists(candidate), success);
      assert.equal(await exists(join(root, ".activate")), false);
      assert.equal(await readFile(join(root, "versions"), "utf8"), versions);
    },
  );
}
