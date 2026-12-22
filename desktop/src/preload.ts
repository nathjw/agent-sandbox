import { contextBridge, ipcRenderer } from "electron";
import type {
  ResourceBridge,
  SecretBridge,
  Desktop,
  HarnessBridge,
  HarnessSession,
  Progress,
} from "./service.ts";

const api: Desktop = {
  platform: process.platform,
  chooseDirectory: () => ipcRenderer.invoke("chooseDirectory"),
  catalog: (request) => ipcRenderer.invoke("catalog", request),
  list: (request) => ipcRenderer.invoke("list", request),
  inspect: (request) => ipcRenderer.invoke("inspect", request),
  copyText: (text) => ipcRenderer.invoke("copyText", text),
  cancelReport: () => ipcRenderer.invoke("cancelReport"),
  async perform(action, progress) {
    const listener = (_: unknown, text: Progress) => progress(text);
    ipcRenderer.on("progress", listener);
    try {
      return await ipcRenderer.invoke("perform", action);
    } finally {
      ipcRenderer.removeListener("progress", listener);
    }
  },
};
contextBridge.exposeInMainWorld("sandbox", api);
const resources: ResourceBridge = {
  sample: (request) => ipcRenderer.invoke("resources", request),
  cancel: () => ipcRenderer.invoke("cancelResources"),
};
contextBridge.exposeInMainWorld("resources", resources);
const secrets: SecretBridge = {
  store: (target, value) =>
    ipcRenderer.invoke("storeSecret", { target, value }),
};
contextBridge.exposeInMainWorld("secrets", secrets);

import type { Update } from "./update/controller.ts";
contextBridge.exposeInMainWorld("updates", {
  mounted: () => ipcRenderer.invoke("mounted"),
  check: () => ipcRenderer.invoke("checkUpdate"),
  later: () => ipcRenderer.invoke("later"),
  apply: (tag: string) => ipcRenderer.invoke("applyUpdate", tag),
  subscribe: (fn: (state: Update) => void) => {
    const listener = (_: unknown, state: Update) => fn(state);
    ipcRenderer.on("update", listener);
    return () => ipcRenderer.removeListener("update", listener);
  },
});

const harnesses: HarnessBridge = {
  orchestratorInstalled: () => ipcRenderer.invoke("orchestratorInstalled"),
  list: () => ipcRenderer.invoke("harnessList"),
  command: (request) => ipcRenderer.invoke("harnessCommand", request),
  subscribe: (fn) => {
    const listener = (_: unknown, sessions: HarnessSession[]) => fn(sessions);
    ipcRenderer.on("harnessChange", listener);
    return () => ipcRenderer.removeListener("harnessChange", listener);
  },
};
contextBridge.exposeInMainWorld("harnesses", harnesses);

import type { ConfigurationBridge } from "./service.ts";
const configuration: ConfigurationBridge = {
  documents: (request) => ipcRenderer.invoke("configDocuments", request),
  publish: (change) => ipcRenderer.invoke("configPublish", change),
  mergeStatus: (request) => ipcRenderer.invoke("configMergeStatus", request),
  apply: (request) => ipcRenderer.invoke("configApply", request),
  open: (url) => ipcRenderer.invoke("configOpen", url),
};
contextBridge.exposeInMainWorld("configuration", configuration);
