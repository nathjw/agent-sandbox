import { z } from "zod";
import * as schema from "./contracts.generated.ts";
export { action } from "./contracts.generated.ts";
export { configURL, sandboxId } from "./validation.ts";

export type Action = z.infer<typeof schema.action>;
export type InspectRequest = z.infer<typeof schema.InspectRequest>;
export type Summary = z.infer<typeof schema.ListResponse>["sandboxes"][number];
export type ResourcesRequest = z.infer<typeof schema.ResourcesRequest>;
export type ResourceSample = z.infer<typeof schema.ResourcesResponse>;
export interface ResourceBridge {
  sample(request: ResourcesRequest): Promise<ResourceSample>;
  cancel(): Promise<void>;
}
export type Sandbox = z.infer<typeof schema.InspectResponse>;
export type Catalog = z.infer<typeof schema.CatalogResponse>;
export type BaseImage = NonNullable<Catalog["baseImages"]>[number];
export type BindingReport = z.infer<typeof schema.BindingsResponse>;
export type SoftwareReport = z.infer<typeof schema.SoftwareResponse>;
export type AuthStatus = z.infer<typeof schema.AuthStatusResponse>;
export type LogEntry = z.infer<typeof schema.GatewayLogResponse>;
export type Progress = string | LogEntry;
export type Result =
  | z.infer<(typeof schema.responses)[Action["kind"]]>
  | z.infer<typeof schema.FailureResponse>;

const binding = schema.StoreSecretCommand.shape.binding;
export const secretTarget = schema.StoreSecretCommand.extend({
  binding: z.union([
    binding.pick({ preset: true }).required().strict(),
    binding
      .omit({ preset: true })
      .required({ name: true, host: true, header: true, scheme: true })
      .strict(),
  ]),
});
export type SecretTarget = z.infer<typeof secretTarget>;
export interface SecretBridge {
  store(target: SecretTarget, value: string): Promise<void>;
}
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
export const harnessTarget = schema.HarnessCommand;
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
  ensureGatewayRenewal(
    request: z.infer<typeof schema.EnsureRenewalCommand>,
  ): Promise<z.infer<typeof schema.RenewalResponse>>;
  storeSecret: SecretBridge["store"];
  catalog(request: z.infer<typeof schema.CatalogRequest>): Promise<Catalog>;
  list(
    request: z.infer<typeof schema.ListRequest>,
  ): Promise<z.infer<typeof schema.ListResponse>>;
  resources(
    request: ResourcesRequest,
    signal: AbortSignal,
  ): Promise<ResourceSample>;
  inspect(request: InspectRequest): Promise<Sandbox>;
  perform(
    action: Action,
    progress: (text: Progress) => void,
    signal?: AbortSignal,
  ): Promise<Result>;
}
export interface Desktop extends Omit<
  SandboxService,
  | "resources"
  | "perform"
  | "ensureGatewayRenewal"
  | "harnesses"
  | "storeSecret"
  | keyof ConfigurationService
> {
  perform(action: Action, progress: (text: Progress) => void): Promise<Result>;
  cancelReport(): Promise<void>;
  copyText(text: string): Promise<void>;
  platform: string;
  chooseDirectory(): Promise<string | undefined>;
}

export const configDocuments = schema.DocumentsResponse;
export const configChange = schema.PublishCommand;
export const configPublished = schema.PublishedResponse;
export const configPull = schema.ApplyCommand;
export const configApplied = schema.ApplyResponse;
export type Documents = z.infer<typeof configDocuments>;
export type ConfigChange = z.infer<typeof configChange>;
export type ConfigPull = z.infer<typeof configPull>;
export type Published = z.infer<typeof configPublished>;
export type Applied = z.infer<typeof configApplied>;
export interface ConfigurationService {
  documents(
    request: z.infer<typeof schema.DocumentsRequest>,
  ): Promise<Documents>;
  mergeStatus(
    request: z.infer<typeof schema.MergeStatusRequest>,
  ): Promise<Published>;
  publish(change: ConfigChange): Promise<Published>;
  apply(request: ConfigPull): Promise<Applied>;
}
export interface ConfigurationBridge extends ConfigurationService {
  open(url: string): Promise<void>;
}
