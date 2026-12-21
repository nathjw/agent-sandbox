import { packager } from "@electron/packager";
const [, , platform = process.platform, arch = process.arch] = process.argv;
import { readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
const version = process.env.ASB_PACKAGE_VERSION;
const paths = await packager({
  dir: ".",
  appVersion: version,
  afterCopy: version
    ? [
        async ({ buildPath: folder }) => {
          const file = join(folder, "package.json");
          const pkg = JSON.parse(await readFile(file, "utf8"));
          await writeFile(file, JSON.stringify({ ...pkg, version }));
        },
      ]
    : [],
  platform,
  arch,
  out: "out",
  overwrite: true,
  asar: true,
  prune: false,
  ignore: /^\/(?!dist(?:\/|$)|package\.json$|LICENSE-AO$)/,
  icon: platform === "linux" ? undefined : resolve("out/icons/agent-sandbox"),
  appBundleId: "io.nathjw.agent-sandbox",
  executableName: "agent-sandbox",
});
console.log(paths.join("\n"));
