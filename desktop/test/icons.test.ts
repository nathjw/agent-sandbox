import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Data } from "resedit";

test("desktop and launchers have multiresolution native icons", () => {
  const png = readFileSync("dist/icon.png");
  assert.equal(png.readUInt32BE(16), 512);
  assert.equal(png.readUInt32BE(20), 512);
  const icons = Data.IconFile.from(
    readFileSync("out/icons/agent-sandbox.ico"),
  ).icons;
  assert.deepEqual(
    icons.map((i) => i.data.width),
    [16, 20, 24, 32, 40, 48, 64, 128, 256],
  );
  const bundle = readFileSync("out/icons/agent-sandbox.icns");
  assert.equal(bundle.toString("ascii", 0, 4), "icns");
  assert.equal(bundle.readUInt32BE(4), bundle.length);
  const sizes = [];
  for (let i = 8; i < bundle.length;) {
    const length = bundle.readUInt32BE(i + 4);
    assert.ok(length > 24 && i + length <= bundle.length);
    sizes.push(bundle.readUInt32BE(i + 24));
    i += length;
  }
  assert.ok(sizes.includes(1024) && sizes.includes(16));
});
