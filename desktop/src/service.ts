import { z } from "zod";

const name = z
  .string()
  .regex(
    /^(?!-|\.{1,2}$)[\w.-]+$/,
    "Use a name with letters, digits, dots, underscores or hyphens.",
  );
export const sandboxId = name.refine((value) => value !== "_global");
const id = sandboxId;
const text = z.string();
const names = text.array();
const identity = {
  templatesChanged: z.boolean().optional(),
  templateUpdatePending: z.boolean().optional(),
  id: text,
  status: text,
  profile: text,
  distro: text,
};
export const inventory = z.object({
  sandboxes: z.array(
    z.object({ ...identity, vms: z.object({ sandbox: text, gateway: text }) }),
  ),
});
const sizing = z.object({
  cpus: z.number(),
  memoryBytes: z.number(),
  diskBytes: z.number(),
  workspaceDiskBytes: z.number(),
});
const baseImage = z.object({
  role: z.enum(["sandbox", "gateway"]),
  distro: text,
  name: text,
  build: z
    .object({
      templateVmName: text,
      contentHash: text,
      builtAt: text,
      asbVersion: text,
      baseImageHash: text.optional(),
    })
    .optional(),
  upstream: z.object({ sha256: text, checkedAt: text }).optional(),
});
export type BaseImage = z.infer<typeof baseImage>;
export const catalog = z.object({
  repository: z.object({ url: text, lastCommit: text }).nullable(),
  defaultSizing: sizing.optional(),
  profiles: names,
  profileDistros: z.record(text, text).optional(),
  builtDistros: names.optional(),
  baseImages: baseImage.array().optional(),
  agents: names,
  harnesses: names,
});
const vm = z.object({ name: text, ip: text, state: text });
export const detail = z.object({
  ...identity,
  createdAt: text,
  updatedAt: text,
  nested: z.boolean(),
  agent: text,
  network: z.object({ subnet: text, switch: text, egress: text }),
  vms: z.object({ sandbox: vm, gateway: vm }),
  sizing,
  workspaceDisk: z.object({ path: text, sizeBytes: z.number() }).optional(),
  caFingerprint: text,
  secrets: names,
  harnesses: names,
  workspaces: z.array(
    z.object({
      name: text,
      hostPath: text.nullable(),
      agent: text,
      agents: names.nullable(),
    }),
  ),
  allowedHosts: z
    .object({ applied: names.nullable(), profile: names.nullable() })
    .optional(),
  hostServices: z.array(z.object({ name: text, port: z.number() })),
  directRules: z.array(z.object({ ip: text, port: z.number() })),
  webSocketGrants: z
    .array(
      z.object({
        host: text,
        port: z.number(),
        pathPrefix: text,
        subprotocols: names.optional(),
      }),
    )
    .default([]),
});
export type Summary = z.infer<typeof inventory>["sandboxes"][number];
export type Catalog = z.infer<typeof catalog>;
export type Sandbox = z.infer<typeof detail>;

const size = text.regex(/^[1-9]\d*[KMGT]?$/i).optional();
const resources = {
  cpus: text.regex(/^[1-9]\d*$/).optional(),
  memory: size,
  disk: size,
  workspaceDisk: size,
};
const directory = text.min(1);
const workspace = { id, workspace: name };
const secretName = name.refine((n) => !n.startsWith("__"));
export const secretTarget = z.object({
  scope: sandboxId,
  binding: z.union([
    z.object({
      preset: text.regex(/^(gh(:[a-zA-Z0-9][a-zA-Z0-9-]{0,38})?|claude)$/),
    }),
    z.object({
      name: secretName,
      host: text.regex(/^[a-zA-Z0-9][a-zA-Z0-9.-]*(:[0-9]{1,5})?$/),
      header: text.regex(/^[A-Za-z0-9._-]+$/),
      scheme: z.enum(["bearer", "basic", "token", "raw"]),
      username: text.regex(/^[^\x00-\x1f\x7f:]+$/).optional(),
    }),
  ]),
});
export type SecretTarget = z.infer<typeof secretTarget>;
export interface SecretBridge {
  store(target: SecretTarget, value: string): Promise<void>;
}
const provider = z.enum(["claude", "codex"]);
export const action = z.discriminatedUnion("kind", [
  z.object({
    kind: z.enum([
      "updateTemplate",
      "start",
      "stop",
      "status",
      "ssh",
      "gatewaySSH",
      "gatewayDiagnostics",
      "gatewayShell",
      "gatewayLogs",
      "mount",
      "unmount",
      "checkUpdates",
    ]),
    id,
  }),
  z.object({
    kind: z.enum([
      "version",
      "pullConfig",
      "removeConfig",
      "authStatus",
      "hostDiagnostics",
      "stopAll",
    ]),
  }),
  z.object({
    kind: z.literal("configure"),
    repository: text
      .trim()
      .min(1)
      .regex(/^(?!-)[^\r\n\0]+$/),
  }),
  z.object({
    kind: z.literal("build"),
    distro: z.enum(["ubuntu", "kali"]).optional(),
    force: z.boolean(),
    nested: z.boolean(),
  }),
  z.object({
    kind: z.literal("create"),
    id: id.refine(
      (value) => !value.startsWith("."),
      "Choose a visible sandbox name.",
    ),
    profile: name,
    agent: name,
    directory,
    nested: z.boolean(),
    diagnostics: z.boolean(),
    ...resources,
  }),
  z.object({ kind: z.literal("resize"), id, ...resources }),
  z.object({
    kind: z.literal("delete"),
    id,
    forget: z.boolean(),
    deleteDisk: z.boolean(),
  }),
  z.object({
    kind: z.literal("addWorkspace"),
    ...workspace,
    directory,
    agent: name,
  }),
  z.object({ kind: z.literal("setAgent"), ...workspace, agent: name }),
  z.object({
    kind: z.enum(["removeWorkspace", "code", "shell"]),
    ...workspace,
  }),
  z.object({
    kind: z.enum(["push", "pull"]),
    ...workspace,
    force: z.boolean().optional(),
  }),
  z.object({ kind: z.literal("run"), ...workspace, agent: name.optional() }),
  z.object({
    kind: z.literal("execute"),
    ...workspace,
    command: text.trim().min(1),
  }),
  z.object({ kind: z.enum(["login", "logout"]), provider }),
  z.object({
    kind: z.literal("applyUpdates"),
    id,
    plan: text.regex(/^[a-f0-9]{64}$/),
  }),
  z.object({ kind: z.literal("bindings"), scope: sandboxId }),
  z.object({ kind: z.literal("pushSecrets"), scope: sandboxId }),
  z.object({
    kind: z.literal("removeSecret"),
    scope: sandboxId,
    name: secretName,
  }),
]);
export type Action = z.infer<typeof action>;
export const bindingReport = z.object({
  scope: text,
  effective: z.boolean(),
  secrets: z.array(
    z.object({
      logicalName: text,
      bindings: z.array(
        z.object({
          targetHostPattern: text,
          targetPort: z.number().int().optional(),
          headerName: text,
          scheme: text,
          basicUsername: text.optional(),
          githubOwner: text.optional(),
          source: text.optional(),
        }),
      ),
    }),
  ),
});
export const softwareReport = z.object({
  plan: text.regex(/^[a-f0-9]{64}$/),
  tools: z.array(
    z.object({
      name: text,
      installed: text,
      available: text,
      source: text,
      pin: text,
      busy: text,
      restart: text,
      action: text,
      ready: z.boolean(),
      error: text.optional(),
      result: text.optional(),
    }),
  ),
});
export type BindingReport = z.infer<typeof bindingReport>;
export type SoftwareReport = z.infer<typeof softwareReport>;
export type Result =
  string | BindingReport | SoftwareReport | { dirtyDestination: string };
export function isReport(action: Action) {
  return [
    "status",
    "gatewayLogs",
    "gatewayDiagnostics",
    "hostDiagnostics",
    "ssh",
    "gatewaySSH",
    "version",
    "bindings",
    "checkUpdates",
  ].includes(action.kind);
}
export const harnessTarget = z.object({ id, harness: name });
export type HarnessTarget = z.infer<typeof harnessTarget>;
export const harnessCommand = harnessTarget.extend({
  kind: z.enum([
    "start",
    "disconnect",
    "dismiss",
    "open",
    "copyURL",
    "copyCode",
    "openOrchestrator",
    "installOrchestrator",
  ]),
});
export type HarnessCommand = z.infer<typeof harnessCommand>;
export type HarnessSession = HarnessTarget & {
  phase: "Starting" | "Running" | "Disconnecting" | "Disconnected" | "Failed";
  progress: string[];
  address?: string;
  guestPort?: number;
  pairing?: boolean;
  error?: string;
};
export interface HarnessService {
  readonly active: boolean;
  subscribe(listener: () => void): void;
  list(): HarnessSession[];
  start(target: HarnessTarget): void;
  stop(target: HarnessTarget): void;
  stopAll(): void;
  dismiss(target: HarnessTarget): void;
  details(target: HarnessTarget): { url: string; credential: string };
}
export interface HarnessBridge {
  orchestratorInstalled(): Promise<boolean>;
  list(): Promise<HarnessSession[]>;
  subscribe(listener: (sessions: HarnessSession[]) => void): () => void;
  command(request: HarnessCommand): Promise<void>;
}
export interface SandboxService extends ConfigurationService {
  readonly harnesses: HarnessService;
  storeSecret: SecretBridge["store"];
  catalog(): Promise<Catalog>;
  list(): Promise<Summary[]>;
  inspect(id: string): Promise<Sandbox>;
  perform(
    action: Action,
    progress: (text: string) => void,
    signal?: AbortSignal,
  ): Promise<Result>;
}
export interface Desktop extends Omit<
  SandboxService,
  "perform" | "harnesses" | "storeSecret" | keyof ConfigurationService
> {
  perform(action: Action, progress: (text: string) => void): Promise<Result>;
  cancelReport(): Promise<void>;
  copyText(text: string): Promise<void>;
  platform: string;
  chooseDirectory(): Promise<string | undefined>;
}

const configFiles = z.record(text, text);
const revision = text.regex(/^[0-9a-f]{40}([0-9a-f]{24})?$/);
export const configDocuments = z.object({
  repository: text,
  base: revision,
  mode: z.enum(["local", "github", "readonly"]),
  reason: text.optional(),
  files: configFiles,
});
export const configChange = z.object({
  repository: text,
  base: revision,
  files: configFiles,
  message: text.trim().min(1).max(240),
  merge: z.boolean(),
});
export const configURL = text.regex(
  /^https:\/\/github\.com\/[\w-]+\/[\w.-]+\/(pull\/\d+|compare\/main\.\.\.asb-config-[a-zA-Z0-9]+)$/,
);
export const configPublished = z.object({
  commit: revision,
  merged: z.boolean(),
  url: configURL.optional(),
  note: text.optional(),
});
export const configPull = z.object({
  repository: text,
  base: z.union([revision, z.literal("")]),
});
export const configApplied = z.object({
  commit: revision,
  sandboxes: z.array(
    z.object({
      id: text,
      status: z.enum(["Applied", "Failed", "Skipped"]),
      error: text.optional(),
    }),
  ),
});
export type Documents = z.infer<typeof configDocuments>;
export type ConfigChange = z.infer<typeof configChange>;
export type ConfigPull = z.infer<typeof configPull>;
export type Published = z.infer<typeof configPublished>;
export type Applied = z.infer<typeof configApplied>;
export interface ConfigurationService {
  documents(): Promise<Documents>;
  mergeStatus(request: Published): Promise<Published>;
  publish(change: ConfigChange): Promise<Published>;
  apply(request: ConfigPull): Promise<Applied>;
}
export interface ConfigurationBridge extends ConfigurationService {
  open(url: string): Promise<void>;
}
