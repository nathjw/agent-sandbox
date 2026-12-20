import { test } from "node:test";
import assert from "node:assert/strict";
import { resolve } from "node:path";
import { CliService, terminalCommand } from "../src/cli.ts";
import { invocation } from "../src/commands.ts";
import type { Action } from "../src/service.ts";

test("empty and updated inventory, malformed JSON, nonzero exit", async () => {
  const cli = new CliService(async ({ args }) => {
    assert.deepEqual(args, ["list", "--json"]);
    return 'config repo updated: 3 files from local (main @ abc)\n{"sandboxes":[]}';
  });
  assert.deepEqual(await cli.list(), []);
  await assert.rejects(
    new CliService(async () => "<html>").list(),
    /Unexpected/,
  );
  await assert.rejects(
    new CliService(async () => {
      throw Error("no runtime");
    }).list(),
    /no runtime/,
  );
});
test("no raw verbs, path traversal or injected flags", async () => {
  for (const id of ["--all", "..", "x/y", "a;echo", ""]) {
    assert.throws(() => invocation({ kind: "stop", id }));
    await assert.rejects(new CliService(async () => assert.fail()).inspect(id));
  }
  assert.throws(() => invocation({ kind: "spawn" } as unknown as Action));
  assert.throws(() => invocation({ kind: "configure", repository: "--help" }));
  assert.throws(() =>
    invocation({ kind: "addSecret", scope: "demo", preset: "gh;echo" }),
  );
});
test("use project cwd, preserve resource defaults, keep delete conservative", () => {
  const directory = resolve("two words");
  assert.deepEqual(
    invocation({
      kind: "create",
      directory,
      id: "dev",
      profile: "small",
      agent: "claude",
      cpus: "2",
      diagnostics: true,
      nested: false,
    }),
    {
      cwd: directory,
      args: [
        "new",
        "--name",
        "dev",
        "--profile",
        "small",
        "--agent",
        "claude",
        "--cpus",
        "2",
      ],
    },
  );
  assert.deepEqual(
    invocation({ kind: "delete", id: "dev", forget: false, deleteDisk: false })
      .args,
    ["delete", "dev"],
  );
  assert.throws(() => invocation({ kind: "resize", id: "dev" }));
});
test("workspace routing, command stays a single guest argument", () => {
  const ws = { id: "box", workspace: "docs" };
  assert.deepEqual(invocation({ kind: "pull", ...ws }).args, [
    "sync",
    "pull",
    "box",
    "--workspace",
    "docs",
  ]);
  const command = 'echo "$HOME" && pwd';
  assert.deepEqual(invocation({ kind: "execute", command, ...ws }).args, [
    "exec",
    "box",
    "--workspace",
    "docs",
    "--",
    "sh",
    "-lc",
    command,
  ]);
  const run = invocation({ kind: "run", ...ws, agent: "codex" });
  assert.ok(run.terminal);
  for (const platform of ["win32", "linux", "darwin"]) {
    const [, argv] = terminalCommand(platform, "a b", run.args);
    assert.deepEqual(argv.slice(-7), [
      "a b",
      "run",
      "box",
      "--workspace",
      "docs",
      "--agent",
      "codex",
    ]);
  }
});
test("config choices and old version fallback", async () => {
  const empty = { repository: null, profiles: [], agents: [], harnesses: [] };
  assert.deepEqual(
    await new CliService(async () => JSON.stringify(empty)).catalog(),
    empty,
  );
  const legacy = new CliService(async ({ args }) => {
    if (args.includes("--json")) throw Error("unknown flag: --json");
    return "url:         owner/repo\nlast commit: abc";
  });
  assert.deepEqual((await legacy.catalog()).repository, {
    url: "owner/repo",
    lastCommit: "abc",
  });
});
test("credentials stay out of config URLs and secret prompts run externally", async () => {
  assert.throws(
    () =>
      invocation({
        kind: "configure",
        repository: "https://user:pass@host/repo",
      }),
    /credentials/,
  );
  const c = new CliService(async () =>
    JSON.stringify({
      repository: { url: "https://token@host/repo", lastCommit: "commit" },
      profiles: [],
      agents: [],
      harnesses: [],
    }),
  );
  assert.equal((await c.catalog()).repository?.url, "https://host/repo");
  assert.deepEqual(
    invocation({ kind: "addSecret", scope: "demo", preset: "gh:org" }),
    { args: ["secret", "add", "demo", "gh:org"], terminal: true },
  );
});
test("interactive commands and updates keep their CLI confirmation prompts", () => {
  for (const kind of ["applyUpdates", "gatewayShell", "gatewayLogs"] as const)
    assert.ok(invocation({ kind, id: "demo" }).terminal);
  assert.deepEqual(invocation({ kind: "checkUpdates", id: "demo" }).args, [
    "update",
    "demo",
    "--check",
  ]);
  assert.deepEqual(
    invocation({ kind: "build", distro: "ubuntu", nested: true, force: false })
      .args,
    ["build", "--distro", "ubuntu", "--nested"],
  );
  assert.deepEqual(
    invocation({ kind: "resize", id: "demo", workspaceDisk: "80G" }).args,
    ["resize", "demo", "--workspace-disk", "80G"],
  );
});
