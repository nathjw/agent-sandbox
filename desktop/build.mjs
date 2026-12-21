import { build } from "esbuild";
import { copyFile, readFile, writeFile, rm } from "node:fs/promises";
await rm("dist", { recursive: true, force: true });
await build({
  entryPoints: ["src/main.ts", "src/preload.ts"],
  bundle: true,
  platform: "node",
  external: ["electron", "original-fs"],
  outdir: "dist",
  outExtension: { ".js": ".cjs" },
});
await build({
  entryPoints: ["src/renderer.tsx"],
  bundle: true,
  minify: true,
  loader: { ".woff2": "file" },
  outdir: "dist",
});
await copyFile("src/index.html", "dist/index.html");
const notices = [
  "Agent Orchestrator frontend design tokens and update activation (src/tokens.css, src/update), Apache-2.0. See LICENSE-AO.",
];
for (const pkg of [
  "react",
  "react-dom",
  "scheduler",
  "lucide-react",
  "@fontsource-variable/geist",
  "@fontsource-variable/geist-mono",
  "zod",
  "diff",
]) {
  notices.push(
    pkg + "\n" + (await readFile("node_modules/" + pkg + "/LICENSE", "utf8")),
  );
}
notices.push(
  "jsonc-parser\n" +
    (await readFile("node_modules/jsonc-parser/LICENSE.md", "utf8")),
);
await writeFile("dist/NOTICES.txt", notices.join("\n\n"));
import { buildIcons } from "./icons/build.mjs";
await buildIcons();
