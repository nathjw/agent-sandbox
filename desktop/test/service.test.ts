import { test, type TestContext } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { cliFailure, CliService, run } from "../src/cli.ts";
import { invocation } from "../src/commands.ts";
import type { Action } from "../src/service.ts";

test("gateway renewal uses a non-interactive CLI command", async () => {
  const calls: unknown[] = [];
  const cli = new CliService(async (command) => {
    calls.push(command);
    return JSON.stringify({ running: true });
  });
  await cli.ensureGatewayRenewal();
  assert.deepEqual(calls, [{ args: ["auth", "ensure-renewal", "--json"] }]);
});

test("empty and updated inventory, malformed JSON, nonzero exit", async () => {
  const cli = new CliService(async ({ args }) => {
    assert.deepEqual(args, ["list", "--json"]);
    return '{"sandboxes":[]}';
  });
  assert.deepEqual(await cli.list(), { sandboxes: [] });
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
    await assert.rejects(
      new CliService(async () => assert.fail()).inspect({ id }),
    );
  }
  assert.throws(() => invocation({ kind: "spawn" } as unknown as Action));
  assert.throws(() => invocation({ kind: "configure", repository: "--help" }));
  assert.throws(() =>
    invocation({ kind: "removeSecret", scope: "demo", name: "gh;echo" }),
  );
});
test("secret pushes use local configuration with an explicit scope", () => {
  assert.deepEqual(invocation({ kind: "pushSecrets", scope: "global" }), {
    args: ["config", "refresh", "--all", "--json"],
  });
  assert.deepEqual(invocation({ kind: "pushSecrets", scope: "demo" }), {
    args: ["config", "refresh", "demo", "--json"],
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
        "--json",
      ],
    },
  );
  assert.deepEqual(
    invocation({ kind: "delete", id: "dev", forget: false, deleteDisk: false })
      .args,
    ["delete", "dev", "--json"],
  );
  assert.throws(() => invocation({ kind: "resize", id: "dev" }));
});
test("workspace sync only adds --force on an explicit retry", () => {
  const ws = { id: "box", workspace: "docs" };
  for (const kind of ["push", "pull"] as const) {
    const args = ["sync", kind, "box", "--workspace", "docs"];
    assert.deepEqual(invocation({ kind, ...ws }).args, [...args, "--json"]);
    assert.deepEqual(invocation({ kind, ...ws, force: true }).args, [
      ...args,
      "--force",
      "--json",
    ]);
  }
});
test("only a structured dirty destination refusal signals a sync retry", async () => {
  for (const kind of ["push", "pull"] as const) {
    const action = { kind, id: "box", workspace: "docs" };
    const refusal =
      "error: sync " +
      kind +
      " refused: destination has uncommitted changes (use --force to stash the destination, or --full)";
    const perform = (stdout: string, code = 1) =>
      new CliService(async ({ args }) => {
        throw cliFailure(args, code, stdout, refusal);
      }).perform(action, () => {});
    const dirty = JSON.stringify({
      code: "dirtyDestination",
      message: "Changes in destination",
    });
    assert.deepEqual(await perform(dirty), {
      code: "dirtyDestination",
      message: "Changes in destination",
    });
    for (const output of [
      refusal,
      "",
      dirty + "\n" + dirty,
      JSON.stringify({ code: "failed", message: refusal }),
    ])
      await assert.rejects(perform(output));
    await assert.rejects(perform(dirty, 2));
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
    "--json",
    "--",
    "sh",
    "-c",
    command,
  ]);
  const run = invocation({ kind: "run", ...ws, agent: "codex" });
  assert.deepEqual(run.args, [
    "run",
    "box",
    "--workspace",
    "docs",
    "--agent",
    "codex",
    "--json",
  ]);
});
test("config choices require the JSON protocol", async () => {
  const empty = {
    repository: null,
    profiles: [],
    agents: [],
    harnesses: [],
    profileDistros: {},
    builtDistros: [],
    defaultSizing: {
      cpus: 1,
      memoryBytes: 0,
      diskBytes: 0,
      workspaceDiskBytes: 0,
    },
  };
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
  await assert.rejects(legacy.catalog(), /unknown flag/);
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
      profileDistros: {},
      builtDistros: [],
      defaultSizing: {
        cpus: 1,
        memoryBytes: 0,
        diskBytes: 0,
        workspaceDiskBytes: 0,
      },
      repository: { url: "https://token@host/repo", lastCommit: "commit" },
      profiles: [],
      agents: [],
      harnesses: [],
    }),
  );
  assert.equal((await c.catalog()).repository?.url, "https://host/repo");
  assert.deepEqual(
    invocation({ kind: "removeSecret", scope: "demo", name: "gh" }),
    { args: ["secret", "remove", "--literal", "demo", "gh", "--json"] },
  );
});
test("interactive shells use terminals and updates require a reviewed plan", () => {
  assert.deepEqual(invocation({ kind: "gatewayShell", id: "demo" }).args, [
    "gateway",
    "shell",
    "demo",
    "--json",
  ]);
  assert.deepEqual(invocation({ kind: "gatewayLogs", id: "demo" }), {
    args: ["gateway", "logs", "demo", "--json"],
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
    ["build", "--distro", "ubuntu", "--nested", "--json"],
  );
  assert.deepEqual(
    invocation({ kind: "resize", id: "demo", workspaceDisk: "80G" }).args,
    ["resize", "demo", "--workspace-disk", "80G", "--json"],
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
    assert.deepEqual(command, {
      args: ["secret", "add", "demo", "gh:org", "--json"],
    });
    return JSON.stringify({ ok: true });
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
      "--json",
    ]);
    assert.equal(input, value);
    return JSON.stringify({ ok: true });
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
    assert.deepEqual(args, ["update-template", "api-server", "--json"]);
    return JSON.stringify({ ok: true });
  });
  assert.deepEqual(
    await cli.perform({ kind: "updateTemplate", id: "api-server" }, () => {}),
    { ok: true },
  );
  assert.throws(() => invocation({ kind: "updateTemplate", id: "--all" }));
});

test("reports use operation-specific response schemas and reject human output", async () => {
  const fixtures: [Action, object][] = [
    [{ kind: "version" }, { version: "v1" }],
    [
      { kind: "authStatus" },
      { providers: [{ provider: "claude", configured: false }] },
    ],
    [
      { kind: "status", id: "demo" },
      {
        vms: [],
        checks: [{ name: "gateway: ready", pass: false, detail: "[ok]" }],
        warnings: [],
      },
    ],
    [
      { kind: "ssh", id: "demo" },
      { configuration: "ssh config", command: "custom command" },
    ],
    [{ kind: "gatewayDiagnostics", id: "demo" }, { output: "multi\nline" }],
    [{ kind: "shell", id: "demo", workspace: "docs" }, { launched: true }],
    [
      {
        kind: "execute",
        id: "demo",
        workspace: "docs",
        command: "echo --json",
      },
      { stdout: "out", stderr: "err", exitCode: 0 },
    ],
    [{ kind: "stop", id: "demo" }, { ok: true }],
  ];
  for (const [action, result] of fixtures) {
    const cli = new CliService(async ({ args }) => {
      assert.equal(args.filter((v) => v === "--json").length, 1);
      return JSON.stringify(result);
    });
    assert.deepEqual(await cli.perform(action, () => {}), result);
    for (const invalid of [
      "configured",
      "{}",
      '{"ok":false}',
      "config repo updated: test\n" + JSON.stringify(result),
    ])
      await assert.rejects(
        new CliService(async () => invalid).perform(action, () => {}),
      );
  }
});

// Node runs the verb as a script in cwd, exercising the real pipe and exit handling.
function fixtureCLI(t: TestContext, verb: string, script: string) {
  const cwd = mkdtempSync(join(tmpdir(), "asb-cli-"));
  const previous = process.env.ASB_DESKTOP_CLI;
  t.after(() => {
    if (previous === undefined) delete process.env.ASB_DESKTOP_CLI;
    else process.env.ASB_DESKTOP_CLI = previous;
    rmSync(cwd, { recursive: true, force: true });
  });
  mkdirSync(join(cwd, ".git"));
  writeFileSync(join(cwd, verb), script);
  process.env.ASB_DESKTOP_CLI = process.execPath;
  return new CliService((command, ...rest) =>
    run({ ...command, cwd }, ...rest),
  );
}

test("partial stop failure keeps bounded diagnostics and the structured error", async (t) => {
  const cli = fixtureCLI(
    t,
    "stop",
    `
    console.error("stopped first");
    console.error(".".repeat(300000));
    console.error("warning: could not stop second");
    console.log(JSON.stringify({code: "failed", message: "asb exited with code 1"}));
    process.exitCode = 1;
  `,
  );
  await assert.rejects(
    cli.perform({ kind: "stopAll" }, () => {}),
    (error: Error) => {
      assert.ok(error.message.length <= 256 * 1024);
      assert.match(
        error.message,
        /warning: could not stop second\nasb exited with code 1$/,
      );
      return true;
    },
  );
});

for (const exitCode of [0, 1]) {
  test(`oversized exec response with exit ${exitCode} stays out of IPC`, async (t) => {
    const cli = fixtureCLI(
      t,
      "exec",
      `
      const output = "中".repeat(100000);
      const exitCode = ${exitCode};
      console.log(JSON.stringify({
        stdout: exitCode ? "" : output, stderr: exitCode ? output : "", exitCode
      }));
      process.exitCode = exitCode;
    `,
    );
    await assert.rejects(
      cli.perform(
        { kind: "execute", id: "box", workspace: "docs", command: "large" },
        () => {},
      ),
      (error: Error) => {
        assert.ok(
          error.message.length < 256,
          "large output leaked into the error",
        );
        assert.match(error.message, /256 KiB/);
        return true;
      },
    );
  });
}

test("live resources bind cancellation, sandbox ID and response to one CLI call", async () => {
  const signal = new AbortController().signal;
  const sample = {
    id: "demo",
    diskRoot: "/pool",
    allocated: { system: 0 },
    sandbox: { state: "Stopped" },
    gateway: { state: "Running", error: "SSH connection failed" },
  };
  const cli = new CliService(async ({ args }, _, actual) => {
    assert.deepEqual(args, ["resources", "demo", "--json"]);
    assert.equal(actual, signal);
    return JSON.stringify(sample);
  });
  assert.deepEqual(await cli.resources({ id: "demo" }, signal), sample);
  sample.id = "another";
  await assert.rejects(
    cli.resources({ id: "demo" }, signal),
    /identity changed/,
  );
  await assert.rejects(
    new CliService(async () => assert.fail()).resources(
      { id: "--all" },
      signal,
    ),
    /invalid/i,
  );
});
