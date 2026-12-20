import { packager } from "@electron/packager";
const paths = await packager({
  dir: ".",
  out: "out",
  overwrite: true,
  asar: true,
  prune: false,
  ignore: /^\/(?!dist(?:\/|$)|package\.json$|LICENSE-AO$)/,
  appBundleId: "io.nathjw.agent-sandbox",
  executableName: "agent-sandbox",
});
console.log(paths.join("\n"));
