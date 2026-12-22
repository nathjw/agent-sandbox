import { test } from "node:test";
import assert from "node:assert/strict";
import { resolve } from "node:path";
import { cliFailure, CliService, terminalCommand } from "../src/cli.ts";
import { invocation } from "../src/commands.ts";
import type { Action } from "../src/service.ts";

test("gateway renewal uses a non-interactive CLI command", async () => {
  const calls: unknown[] = [];
  const cli = new CliService(async (command) => {
    calls.push(command);
    return "Gateway renewal: running";
  });
  await cli.ensureGatewayRenewal();
  assert.deepEqual(calls, [{ args: ["auth", "ensure-renewal"] }]);
});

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
    assert.throws(() => invocation({ kind: "pushSecrets", scope: id }));
    await assert.rejects(new CliService(async () => assert.fail()).inspect(id));
  }
  assert.throws(() => invocation({ kind: "spawn" } as unknown as Action));
  assert.throws(() => invocation({ kind: "configure", repository: "--help" }));
  assert.throws(() =>
    invocation({ kind: "removeSecret", scope: "demo", name: "gh;echo" }),
  );
});
test("secret pushes use local configuration with an explicit scope", () => {
  assert.deepEqual(invocation({ kind: "pushSecrets", scope: "global" }), {
    args: ["config", "refresh", "--all"],
  });
  assert.deepEqual(invocation({ kind: "pushSecrets", scope: "demo" }), {
    args: ["config", "refresh", "demo"],
  });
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
test("workspace sync only adds --force on an explicit retry", () => {
  const ws = { id: "box", workspace: "docs" };
  for (const kind of ["push", "pull"] as const) {
    const args = ["sync", kind, "box", "--workspace", "docs"];
    assert.deepEqual(invocation({ kind, ...ws }).args, args);
    assert.deepEqual(invocation({ kind, ...ws, force: true }).args, [
      ...args,
      "--force",
    ]);
  }
});
test("only a top-level dirty destination refusal signals a sync retry", async () => {
  for (const kind of ["push", "pull"] as const) {
    const action = { kind, id: "box", workspace: "docs" };
    const refusal = `error: sync ${kind} refused: destination has uncommitted changes (use --force to stash the destination, or --full)`;
    const warning =
      "warning: config repo check skipped (unreachable): config repo unreachable: git ls-remote: fatal: offline";
    const debug =
      "[syncdebug] host: repo=true dirty=false | guest: repo=true dirty=true";
    const perform = (
      stderr: string,
      code = 1,
      stdout = "Syncing sandbox 'box'",
    ) =>
      new CliService(async ({ args }) => {
        throw cliFailure(args, code, stderr, `${stdout}\n${stderr}`.trimEnd());
      }).perform(action, () => {});
    for (const prefix of [
      "",
      warning + "\r\n",
      debug + "\n",
      warning + "\n" + debug + "\n",
    ]) {
      assert.deepEqual(await perform(prefix + refusal + "\r\n"), {
        dirtyDestination: `Syncing sandbox 'box'\n${prefix}${refusal}`,
      });
    }
    await assert.rejects(
      perform(`${warning}\nerror: inspect-repo exit 1: failed\n${refusal}\n`),
    );
    await assert.rejects(
      perform(
        `${warning}\n${refusal}\nerror: sync ${kind} refused: origin mismatch\n`,
      ),
    );
    await assert.rejects(
      perform(`error: inspect-repo exit 1: failed\n${refusal}\n`),
    );
    await assert.rejects(
      perform(`error: export-repo-bundle exit 1: failed\n${refusal}\n`),
    );
    await assert.rejects(perform("", 1, refusal));
    await assert.rejects(perform(refusal, 2));
  }
});
test("workspace routing keeps the command in one non-login shell argument", () => {
  const ws = { id: "box", workspace: "docs" };
  const command = 'echo "$HOME" && pwd';
  assert.deepEqual(invocation({ kind: "execute", command, ...ws }).args, [
    "exec",
    "box",
    "--workspace",
    "docs",
    "--",
    "sh",
    "-c",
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
  const images = {
    ...empty,
    baseImages: [
      {
        role: "gateway",
        distro: "ubuntu",
        name: "Ubuntu 24.04 LTS",
        build: {
          templateVmName: "asb-gw-template-demo",
          asbVersion: "0.3.1",
          contentHash: "a",
          baseImageHash: "b",
          builtAt: "2026-01-01T12:30:00Z",
        },
        upstream: { sha256: "c", checkedAt: "2026-01-01T13:30:00Z" },
      },
      { role: "sandbox", distro: "kali", name: "Kali Linux (current)" },
    ],
  };
  assert.deepEqual(
    await new CliService(async () => JSON.stringify(images)).catalog(),
    images,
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
test("credentials stay out of config URLs and removal uses exact stored names", async () => {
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
    invocation({ kind: "removeSecret", scope: "demo", name: "gh" }),
    { args: ["secret", "remove", "--literal", "demo", "gh"] },
  );
});
test("interactive shells use terminals and updates require a reviewed plan", () => {
  assert.ok(invocation({ kind: "gatewayShell", id: "demo" }).terminal);
  assert.deepEqual(invocation({ kind: "gatewayLogs", id: "demo" }), {
    args: ["gateway", "logs", "demo"],
  });
  assert.deepEqual(invocation({ kind: "checkUpdates", id: "demo" }).args, [
    "update",
    "demo",
    "--check",
    "--json",
  ]);
  const plan = "b".repeat(64);
  assert.throws(() =>
    invocation({ kind: "applyUpdates", id: "demo", plan: "" }),
  );
  assert.deepEqual(invocation({ kind: "applyUpdates", id: "demo", plan }), {
    args: ["update", "demo", "--all", "--confirm-plan", plan, "--json"],
  });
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

test("bindings validate scope and return metadata without values or raw progress", async () => {
  const cli = new CliService(async ({ args }, progress) => {
    assert.deepEqual(args, ["secret", "list", "demo", "--json"]);
    assert.equal(progress, undefined);
    return JSON.stringify({
      scope: "demo",
      effective: true,
      secrets: [
        {
          logicalName: "gh",
          value: "private",
          bindings: [
            {
              targetHostPattern: "github.com",
              headerName: "Authorization",
              scheme: "Bearer",
              source: "global",
            },
          ],
        },
      ],
    });
  });
  const data = await cli.perform({ kind: "bindings", scope: "demo" }, () =>
    assert.fail(),
  );
  assert.ok(!JSON.stringify(data).includes("private"));
  await assert.rejects(
    new CliService(async () =>
      JSON.stringify({ scope: "another", effective: true, secrets: [] }),
    ).perform({ kind: "bindings", scope: "demo" }, () => {}),
    /scope/,
  );
});

test("secret writes use stdin only and never relay CLI output, even on failure", async () => {
  const value = "  synthetic sensitive input  ";
  const target = { scope: "demo", binding: { preset: "gh:org" } };
  let calls = 0;
  const cli = new CliService(async (command, progress, signal, input) => {
    calls++;
    assert.equal(progress, undefined);
    assert.equal(input, value);
    assert.deepEqual(command, { args: ["secret", "add", "demo", "gh:org"] });
    return value;
  });
  assert.equal(await cli.storeSecret(target, value), undefined);
  await assert.rejects(cli.storeSecret(target, "bad\nline"));
  await assert.rejects(cli.storeSecret({ ...target, scope: "_global" }, value));
  await assert.rejects(
    cli.storeSecret({ ...target, binding: { preset: "--help" } }, value),
  );
  assert.equal(calls, 1);
  const failure = new CliService(async () => {
    throw Error(value);
  });
  await assert.rejects(
    failure.storeSecret(target, value),
    /Could not store this secret/,
  );
  const custom = new CliService(async ({ args }, _, __, input) => {
    assert.deepEqual(args, [
      "secret",
      "add",
      "global",
      "npm",
      "--host",
      "registry.example.org:443",
      "--header",
      "Authorization",
      "--scheme",
      "basic",
      "--username",
      "bot",
    ]);
    assert.equal(input, value);
    return "";
  });
  await custom.storeSecret(
    {
      scope: "global",
      binding: {
        name: "npm",
        host: "registry.example.org:443",
        header: "Authorization",
        scheme: "basic",
        username: "bot",
      },
    },
    value,
  );
});

test("configuration transport keeps document contents out of argv and progress", async () => {
  const base = "c".repeat(40);
  const change = {
    repository: "acme/config",
    files: { "agents/app/agent.json": "{}" },
    base,
    message: "Update agent",
    merge: true,
  };
  const service = new CliService(async ({ args }, progress, _, input) => {
    assert.deepEqual(args, ["config", "publish", "--json"]);
    assert.equal(progress, undefined);
    assert.deepEqual(JSON.parse(input!), change);
    return JSON.stringify({ merged: true, commit: base });
  });
  assert.deepEqual(await service.publish(change), {
    merged: true,
    commit: base,
  });
  await assert.rejects(
    new CliService(async () =>
      JSON.stringify({
        merged: false,
        commit: base,
        url: "https://untrusted.example",
      }),
    ).publish(change),
  );
});

test("template updates target one validated sandbox in a single operation", async () => {
  const cli = new CliService(async ({ args }) => {
    assert.deepEqual(args, ["update-template", "api-server"]);
    return "Updated";
  });
  assert.equal(
    await cli.perform({ kind: "updateTemplate", id: "api-server" }, () => {}),
    "Updated",
  );
  assert.throws(() => invocation({ kind: "updateTemplate", id: "--all" }));
});
