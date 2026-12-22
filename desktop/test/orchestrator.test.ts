import { clientInstaller } from "../src/update/releases.ts";
import { createHash } from "node:crypto";
import { test } from "node:test";
import assert from "node:assert/strict";
import { join } from "node:path";
import { tmpdir } from "node:os";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { openOrchestrator, orchestratorLauncher } from "../src/orchestrator.ts";

const target = { id: "blue", harness: "orchestrator" };
const endpoint = {
  url: "http://127.0.0.1:18999/?irrelevant",
  credential: "private-code",
};
const current = { details: () => endpoint };

test("the managed installer receipt and stable launcher must both be present", async (t) => {
  const folder = await mkdtemp(join(tmpdir(), "asb client "));
  t.after(() => rm(folder, { recursive: true, force: true }));
  const file = join(
    folder,
    process.platform === "win32" ? "launch.exe" : "launch",
  );
  await writeFile(file, "launcher", { mode: 0o700 });
  assert.equal(await orchestratorLauncher(folder), undefined);
  const receipt = join(folder, "install.json");
  await writeFile(
    receipt,
    JSON.stringify({ managedBy: "ao-client", publisher: "someone/other" }),
  );
  assert.equal(await orchestratorLauncher(folder), undefined);
  await writeFile(
    receipt,
    JSON.stringify({
      managedBy: "ao-client",
      publisher: "nathjw/agent-orchestrator",
    }),
  );
  assert.equal(await orchestratorLauncher(folder), file);
});

for (const windows of [true, false]) {
  const name = windows ? "install-client.ps1" : "install-client.sh";
  test(
    "only accepts the immutable Orchestrator release installer " + name,
    async (t) => {
      const script = "verified";
      const digest =
        "sha256:" + createHash("sha256").update(script).digest("hex");
      const release = {
        tag_name: "v1.2.3",
        draft: false,
        prerelease: false,
        immutable: true,
        assets: [{ name, state: "uploaded", digest }],
      };
      let content = script;
      t.mock.method(globalThis, "fetch", async (url: string) => {
        if (
          url ===
          "https://api.github.com/repos/nathjw/agent-orchestrator/releases/latest"
        )
          return Response.json(release);
        assert.equal(
          url,
          "https://github.com/nathjw/agent-orchestrator/releases/download/v1.2.3/" +
            name,
        );
        return new Response(content);
      });
      assert.equal((await clientInstaller(windows)).toString(), script);
      content = "tampered";
      await assert.rejects(clientInstaller(windows));
      content = script;
      release.immutable = false;
      await assert.rejects(clientInstaller(windows));
    },
  );
}

function client(link: string) {
  assert.match(link, /^ao:\/\/sandbox\/\d+\/[a-f0-9]{64}$/);
  const [, port, key] = new URL(link).pathname.split("/");
  const url = "http://127.0.0.1:" + port + "/sandbox";
  const request = (extra: Record<string, string> = {}) =>
    fetch(url, {
      headers: { Authorization: "Bearer " + key, ...extra },
      signal: AbortSignal.timeout(1500),
    });
  return request;
}

test("launcher links are single-use, local, origin-free and tied to the running session", async () => {
  await openOrchestrator(target, current, async (link) => {
    const read = client(link);
    assert.equal((await read({ Authorization: "Bearer other" })).status, 403);
    assert.equal((await read({ Origin: "https://example.org" })).status, 403);
    assert.deepEqual(await (await read()).json(), {
      sandbox: "blue",
      port: 18999,
      code: "private-code",
    });
    await assert.rejects(read());
  });
  let changed = false;
  await assert.rejects(
    openOrchestrator(
      target,
      { details: () => (changed ? { ...endpoint } : endpoint) },
      async (link) => {
        changed = true;
        assert.equal((await client(link)()).status, 410);
      },
    ),
    /harness changed/,
  );
});

test("refuses other harnesses, absent tunnels, invalid addresses and expired links", async () => {
  const start = async () => {};
  await assert.rejects(
    openOrchestrator({ ...target, harness: "dsh" }, current, start),
    /Orchestrator harness/,
  );
  await assert.rejects(
    openOrchestrator(
      target,
      {
        details() {
          throw Error("Disconnected");
        },
      },
      start,
    ),
    /Disconnected/,
  );
  await assert.rejects(
    openOrchestrator(
      target,
      { details: () => ({ ...endpoint, url: "http://host.test:1234" }) },
      start,
    ),
    /local/,
  );
  await assert.rejects(
    openOrchestrator(target, current, start, 20),
    /did not accept/,
  );
});
