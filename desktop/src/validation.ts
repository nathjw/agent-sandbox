import { z } from "zod";

// Desktop trust boundaries for fields in the generated service contracts.
const text = z.string();
export const name = text.regex(
  /^(?!-|\.{1,2}$)[\w.-]+$/,
  "Use a name with letters, digits, dots, underscores or hyphens.",
);
export const sandboxId = name.refine((value) => value !== "_global");
export const visibleId = sandboxId.refine(
  (id) => !id.startsWith("."),
  "Choose a visible sandbox name.",
);
export const directory = text.min(1);
export const cpus = text.regex(/^[1-9]\d*$/);
export const size = text.regex(/^[1-9]\d*[KMGT]?$/i);
export const plan = text.regex(/^[a-f0-9]{64}$/);
export const distro = z.enum(["ubuntu", "kali"]);
export const role = z.enum(["sandbox", "gateway"]);
export const provider = z.enum(["claude", "codex"]);
export const shellCommand = text.trim().min(1);
export const repository = text
  .trim()
  .min(1)
  .regex(/^(?!-)[^\r\n\0]+$/);
export const secretName = name.refine((n) => !n.startsWith("__"));
export const preset = text.regex(
  /^(gh(:[a-zA-Z0-9][a-zA-Z0-9-]{0,38})?|claude)$/,
);
export const host = text.regex(/^[a-zA-Z0-9][a-zA-Z0-9.-]*(:[0-9]{1,5})?$/);
export const header = text.regex(/^[A-Za-z0-9._-]+$/);
export const scheme = z.enum(["bearer", "basic", "token", "raw"]);
export const username = text.regex(/^[^\x00-\x1f\x7f:]+$/);
export const port = z.int().min(1).max(65535);
export const shortText = text.max(8192);
export const revision = text.regex(/^[0-9a-f]{40}([0-9a-f]{24})?$/);
export const optionalRevision = z.union([revision, z.literal("")]);
export const message = text.trim().min(1).max(240);
export const mode = z.enum(["local", "github", "readonly"]);
export const configURL = text.regex(
  /^https:\/\/github\.com\/[\w-]+\/[\w.-]+\/(pull\/\d+|compare\/main\.\.\.asb-config-[a-zA-Z0-9]+)$/,
);
export const refreshStatus = z.enum(["Applied", "Failed", "Skipped"]);
export const vmStates = z.object({ sandbox: text, gateway: text });
export const timestamp = z.iso.datetime();
export const success = z.literal(true);
