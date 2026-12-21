import { test } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { setTimeout as delay } from "node:timers/promises";
import { CliHarnesses } from "../src/harness.ts";
import { harnessCommand } from "../src/service.ts";

const dsh = { id: "demo", harness: "dsh" };
const ao = { id: "demo", harness: "orchestrator" };
async function until(ready: () => boolean) {
  for (let i = 0; i < 300; i++) {
    if (ready()) return;
    await delay(10);
  }
  assert.fail("Timed out waiting for harness state");
}
const cli = (source: string) =>
  spawn(process.execPath, ["-e", source], { stdio: "pipe" });

test("managed sessions separate progress, private connection details and independent lifetimes", async (t) => {
  const sessions = new CliHarnesses(
    () => process.execPath,
    (_, { harness }) =>
      cli(`
   process.stdin.resume();
   process.stderr.write("Starting network\\n[setup] installing\\nht");
   const reply=JSON.stringify({url:"http://127.0.0.1:3080/ui?token=private",guestPort:3080,credential:${harness === "orchestrator" ? '"abcDEF"' : '""'}});
   process.stdout.write(reply.slice(0,12));
   setTimeout(()=>{
    process.stderr.write("tp://localhost:3080/?token=private\\n");
    process.stdout.write(reply.slice(12)+"\\n");
   },30);
 `),
  );
  t.after(() => sessions.stopAll());
  const seen: string[] = [];
  sessions.subscribe(() => seen.push(JSON.stringify(sessions.list())));
  sessions.start(dsh);
  sessions.start(ao);
  assert.throws(() => sessions.start(dsh), /already/);
  assert.equal(sessions.list()[0].phase, "Starting");
  await until(() => sessions.list().every((s) => s.phase === "Running"));
  assert.equal(sessions.list()[1].pairing, true);
  assert.equal(sessions.details(ao).credential, "abcDEF");
  assert.equal(
    sessions.details(dsh).url,
    "http://127.0.0.1:3080/ui?token=private",
  );
  assert.equal(sessions.list()[0].address, "http://127.0.0.1:3080");
  assert.ok(seen.some((s) => s.includes("installing")));
  assert.ok(!seen.some((s) => /private|abcDEF/.test(s)));
  sessions.stop(dsh);
  assert.throws(() => sessions.details(dsh), /no longer/);
  await until(() => sessions.list()[0].phase === "Disconnected");
  assert.equal(sessions.list()[1].phase, "Running");
  sessions.dismiss(dsh);
  assert.equal(sessions.list().length, 1);
  sessions.stopAll();
  await until(() => !sessions.active);
  assert.throws(() => sessions.details(ao));
});

test("reject unsafe launch links and late connection responses after cancellation", async (t) => {
  for (const url of [
    "file:///local",
    "https://example.com:8080/",
    "http://127.0.0.1:80@host.invalid/",
    "javascript:alert(1)",
  ]) {
    const sessions = new CliHarnesses(
      () => "",
      () =>
        cli(
          `console.log(JSON.stringify({url:${JSON.stringify(url)},guestPort:3000,credential:"secret"}));process.stdin.resume()`,
        ),
    );
    t.after(() => sessions.stopAll());
    sessions.start(dsh);
    await until(() => !sessions.active);
    assert.equal(sessions.list()[0].phase, "Failed");
    assert.ok(!JSON.stringify(sessions.list()).includes("secret"));
  }
  const sessions = new CliHarnesses(
    () => "",
    () =>
      cli(
        `process.stdin.resume();process.stdin.on("end",()=>console.log(JSON.stringify({url:"http://127.0.0.1:1234",guestPort:1234,credential:""})))`,
      ),
  );
  sessions.start(ao);
  sessions.stop(ao);
  await until(() => !sessions.active);
  assert.equal(sessions.list()[0].phase, "Disconnected");
  assert.throws(() => sessions.details(ao));
  for (const harness of ["--all", "../a", ""]) {
    assert.equal(
      harnessCommand.safeParse({ kind: "start", id: "demo", harness }).success,
      false,
    );
  }
});
