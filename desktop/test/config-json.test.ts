import { test } from "node:test";
import assert from "node:assert/strict";
import { readJSON, replaceToken, changeChild } from "../src/config-json.ts";
test("edits preserve unknown nodes and exact number literals", () => {
  const src =
    '{"future":{"opaque":9007199254740993,"v":1e-45},"settings":{"enabled":true,"hosts":["one"]},"__proto__":{"extra":null}}';
  const settings = readJSON(src).node!.children![1].children![1];
  const edited = replaceToken(src, settings.children![0].children![1], "false");
  assert.equal(edited, src.replace("true", "false"));
  const hosts =
    readJSON(edited).node!.children![1].children![1].children![1].children![1];
  const added = changeChild(edited, hosts, 1, "two");
  assert.ok(added.includes("9007199254740993"));
  assert.ok(added.includes("1e-45"));
  assert.deepEqual(JSON.parse(added).settings.hosts, ["one", "two"]);
  assert.deepEqual(JSON.parse(added).__proto__, { extra: null });
  for (const bad of ['{"n":1,"n":2}', '{"bad":}', "[1,]", "{}//comment", ""])
    assert.ok(readJSON(bad).error);
});
