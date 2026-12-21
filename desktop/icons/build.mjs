import { Resvg } from "@resvg/resvg-js";
import { Data, NtExecutable, NtExecutableResource, Resource } from "resedit";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

const sizes = [16, 20, 24, 32, 40, 48, 64, 128, 256];
const source = new URL("agent-sandbox.svg", import.meta.url);
const output = "out/icons";
const ico = join(output, "agent-sandbox.ico");

function chunk(type, bytes) {
  const header = Buffer.alloc(8);
  header.write(type);
  header.writeUInt32BE(bytes.length + 8, 4);
  return Buffer.concat([header, bytes]);
}

export async function buildIcons() {
  await mkdir(output, { recursive: true });
  const svg = await readFile(source, "utf8");
  function png(width) {
    return new Resvg(svg, { fitTo: { mode: "width", value: width } })
      .render()
      .asPng();
  }
  const windows = new Data.IconFile();
  windows.icons = sizes.map((size) => ({
    data: new Data.RawIconItem(png(size), size, size, 32),
  }));
  await writeFile(ico, Buffer.from(windows.generate()));
  const mac = [
    ["icp4", 16],
    ["icp5", 32],
    ["icp6", 64],
    ["ic07", 128],
    ["ic08", 256],
    ["ic09", 512],
    ["ic10", 1024],
    ["ic11", 32],
    ["ic12", 64],
    ["ic13", 256],
    ["ic14", 512],
  ];
  const images = mac.map(([id, size]) => chunk(id, png(size)));
  await writeFile(
    join(output, "agent-sandbox.icns"),
    chunk("icns", Buffer.concat(images)),
  );
  await writeFile("dist/icon.png", png(512));
}

export async function embedLauncherIcon(file) {
  const exe = NtExecutable.from(await readFile(file));
  const resources = NtExecutableResource.from(exe);
  const icon = Data.IconFile.from(await readFile(ico));
  Resource.IconGroupEntry.replaceIconsForResource(
    resources.entries,
    1,
    1033,
    icon.icons.map((i) => i.data),
  );
  resources.outputResource(exe);
  await writeFile(file, Buffer.from(exe.generate()));
}

// Verify the actual PE resource payload in both released executables.
export async function verifyIcon(file) {
  const exe = NtExecutable.from(await readFile(file));
  const { entries } = NtExecutableResource.from(exe);
  const [group] = Resource.IconGroupEntry.fromEntries(entries);
  const actual = group?.getIconItemsFromEntries(entries);
  const expected = Data.IconFile.from(await readFile(ico)).icons;
  if (
    actual?.length !== sizes.length ||
    expected.some(
      ({ data }, i) =>
        !Buffer.from(data.bin).equals(Buffer.from(actual[i].bin)),
    )
  )
    throw Error("Missing or incorrect Agent Sandbox icon in " + file);
}
