import { packager } from "@electron/packager";
const [, , platform = process.platform, arch = process.arch] = process.argv;
const paths = await packager({
  dir: ".",
  platform,
  arch,
  out: "out",
  overwrite: true,
  asar: true,
  prune: false,
  ignore: /^\/(?!dist(?:\/|$)|package\.json$|LICENSE-AO$)/,
  appBundleId: "io.nathjw.agent-sandbox",
  executableName: "agent-sandbox",
});
console.log(paths.join("\n"));
