import {
  InspectRequest,
  ResourcesRequest,
  CatalogRequest,
  ListRequest,
  DocumentsRequest,
} from "./contracts.generated.ts";
import {
  app,
  clipboard,
  BrowserWindow,
  dialog,
  ipcMain,
  Menu,
  shell,
} from "electron";
import {
  configureWindowsLaunch,
  configureStartMenu,
  windowsAppId,
} from "./update/windows.ts";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import {
  installOrchestrator,
  openOrchestrator,
  orchestratorLauncher,
} from "./orchestrator.ts";
import { CliService } from "./cli.ts";
import {
  type SandboxService,
  action as actionSchema,
  isReport,
  harnessCommand,
  configURL,
  configChange,
  configPull,
  configPublished,
  secretTarget,
} from "./service.ts";

import { Updater, type Update } from "./update/controller.ts";
import { installation, type Installation } from "./update/install.ts";
import { monitor } from "./update/activation.ts";
import { releaseFolder, cliName, root } from "./package.ts";
const folder = app.isPackaged ? releaseFolder(app.getVersion()) : undefined;
if (folder) {
  process.env.ASB_DESKTOP_CLI = join(folder, cliName);
  process.env.ASB_NO_UPDATE_CHECK = "1";
}
const current = "v" + app.getVersion();
const managed = folder === join(root, "releases", current);
const monitorId = managed && process.env.ASB_DESKTOP_MONITOR;
const windowsInstall = managed && process.platform === "win32" && !monitorId;
if (windowsInstall) app.setAppUserModelId(windowsAppId);
if (process.platform === "linux") app.setDesktopName("agent-sandbox.desktop");
const trial =
  managed &&
  process.env.ASB_DESKTOP_ATTEMPT &&
  process.env.ASB_DESKTOP_ATTEMPT !== "retry";
if (monitorId) {
  app.setPath("userData", join(root, "monitor"));
  app.setPath("sessionData", join(root, "monitor"));
}
const page = pathToFileURL(join(__dirname, "index.html")).href;
function openDesktop(service: SandboxService, install?: Installation) {
  const win = new BrowserWindow({
    width: 1240,
    height: 830,
    minWidth: 820,
    minHeight: 600,
    backgroundColor: "#18191a",
    icon: join(__dirname, "icon.png"),
    show: false,
    webPreferences: {
      preload: join(__dirname, "preload.cjs"),
      sandbox: true,
      contextIsolation: true,
      nodeIntegration: false,
    },
  });
  win.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
  win.webContents.on("will-navigate", (e) => e.preventDefault());
  win.webContents.session.setPermissionRequestHandler(
    (_contents, _permission, respond) => respond(false),
  );
  const handle = (name: string, fn: (value: unknown) => unknown) =>
    ipcMain.handle(name, (event, value) => {
      if (
        event.sender !== win.webContents ||
        event.senderFrame !== win.webContents.mainFrame ||
        event.senderFrame.url !== page
      )
        throw Error("Invalid sender");
      return fn(value);
    });
  handle("catalog", (input) => service.catalog(CatalogRequest.parse(input)));
  handle("list", (input) => service.list(ListRequest.parse(input)));
  handle("inspect", (request) =>
    service.inspect(InspectRequest.parse(request)),
  );
  let sampling: AbortController | undefined;
  const cancelSample = () => sampling?.abort();
  handle("cancelResources", cancelSample);
  win.on("closed", cancelSample);
  handle("resources", async (input) => {
    const request = ResourcesRequest.parse(input);
    cancelSample();
    const controller = new AbortController();
    sampling = controller;
    try {
      return await service.resources(request, controller.signal);
    } finally {
      if (sampling === controller) sampling = undefined;
    }
  });
  handle("copyText", (text) => {
    if (typeof text !== "string") throw Error("Expected text to copy.");
    clipboard.writeText(text);
  });
  handle(
    "chooseDirectory",
    async () =>
      (await dialog.showOpenDialog(win, { properties: ["openDirectory"] }))
        .filePaths[0],
  );
  let busy = false;
  let report: AbortController | undefined;
  handle("cancelReport", () => report?.abort());
  win.on("closed", () => report?.abort());
  const updater = install
    ? new Updater(
        install,
        (state) => {
          if (!win.isDestroyed()) win.webContents.send("update", state);
        },
        () => {
          service.harnesses.stopAll();
          app.exit();
        },
      )
    : undefined;
  let ready = false;
  const timeout = trial ? setTimeout(() => app.exit(1), 45000) : undefined;
  const sessions = service.harnesses;
  sessions.subscribe(() => {
    if (!win.isDestroyed())
      win.webContents.send("harnessChange", sessions.list());
  });
  win.on("closed", () => {
    sessions.subscribe(() => {});
    sessions.stopAll();
  });
  let installing = false;
  handle("orchestratorInstalled", async () => !!(await orchestratorLauncher()));
  handle("harnessList", () => sessions.list());
  handle("harnessCommand", async (value) => {
    const { kind, ...target } = harnessCommand.parse(value);
    switch (kind) {
      case "start":
        if (busy || updater?.busy)
          throw Error("Wait for the current operation to finish.");
        return sessions.start(target);
      case "disconnect":
        return sessions.stop(target);
      case "dismiss":
        return sessions.dismiss(target);
      case "openOrchestrator":
        return openOrchestrator(target, sessions);
      case "installOrchestrator":
        if (target.harness !== "orchestrator")
          throw Error("Choose the Orchestrator harness.");
        if (installing) throw Error("Installation is already in progress.");
        installing = true;
        try {
          if (await orchestratorLauncher()) return;
          const { response } = await dialog.showMessageBox(win, {
            type: "question",
            message: "Install Agent Orchestrator Desktop?",
            detail:
              "Download and run the official public desktop installer from github.com/nathjw/agent-orchestrator for your account. The daemon stays in your sandbox.",
            buttons: ["Install", "Cancel"],
            cancelId: 1,
            defaultId: 1,
          });
          if (response === 0) await installOrchestrator();
        } finally {
          installing = false;
        }
        return;
      case "open":
        return shell.openExternal(sessions.details(target).url).catch(() => {
          throw Error("Could not open the harness in your browser.");
        });
      case "copyURL":
        clipboard.writeText(sessions.details(target).url);
        return;
      case "copyCode": {
        const code = sessions.details(target).credential;
        if (!code) throw Error("No pairing code for this harness.");
        clipboard.writeText(code);
        return;
      }
    }
  });
  function confirmDisconnect() {
    return (
      !sessions.active ||
      dialog.showMessageBoxSync(win, {
        message: "Disconnect active harnesses?",
        detail:
          "Closing Agent Sandbox ends local tunnels and cancels setup. Running services stay in the sandbox.",
        buttons: ["Keep open", "Disconnect and close"],
        cancelId: 0,
        defaultId: 0,
      }) === 1
    );
  }
  handle("mounted", async (): Promise<Update> => {
    if (!ready) {
      try {
        await updater?.start();
        if (install && windowsInstall) {
          const report = () =>
            dialog.showErrorBox(
              "Windows shortcut unavailable",
              "Run the desktop installer again to repair the shortcut.",
            );
          try {
            const source = configureWindowsLaunch(win, install);
            void configureStartMenu(shell, install.root, source).catch(report);
          } catch {
            report();
          }
        }
      } catch {
        if (trial) return app.exit(1) as never;
        dialog.showErrorBox(
          "Desktop updates unavailable",
          "Check the installation before updating.",
        );
      }
      ready = true;
      clearTimeout(timeout);
      win.show();
      // Only the mounted desktop starts renewal, after update activation.
      // Worker handoff can take minutes and must not block the window.
      void service
        .ensureGatewayRenewal({})
        .catch(() =>
          console.warn(
            "Could not start gateway renewal. Run asb auth ensure-renewal for details.",
          ),
        );
    }
    return (
      updater?.state || {
        current,
        phase: "unmanaged",
        error: managed ? "Installation could not be verified." : undefined,
      }
    );
  });
  handle("checkUpdate", () => updater?.check(true));
  handle("later", () => updater?.later());
  handle("applyUpdate", (tag) => {
    if (!busy && confirmDisconnect()) return updater?.apply(tag);
  });
  handle("configDocuments", (input) =>
    service.documents(DocumentsRequest.parse(input)),
  );
  handle("configOpen", (url) => shell.openExternal(configURL.parse(url)));
  async function changeConfig<T>(fn: () => Promise<T>) {
    if (
      busy ||
      updater?.busy ||
      sessions.list().some((s) => s.phase === "Starting")
    )
      throw Error("Wait for the current operation to finish.");
    busy = true;
    try {
      return await fn();
    } finally {
      busy = false;
    }
  }
  handle("configPublish", (data) =>
    changeConfig(() => service.publish(configChange.parse(data))),
  );
  handle("configMergeStatus", (data) =>
    service.mergeStatus(configPublished.parse(data)),
  );
  handle("configApply", (data) =>
    changeConfig(() => service.apply(configPull.parse(data))),
  );
  handle("storeSecret", async (data) => {
    if (busy || updater?.busy)
      throw Error("Wait for the current operation to finish.");
    const request = data as { target: unknown; value: unknown };
    const parsed = secretTarget.safeParse(request?.target);
    if (!parsed.success || typeof request.value !== "string")
      throw Error("Invalid secret details.");
    busy = true;
    try {
      await service.storeSecret(parsed.data, request.value);
    } finally {
      busy = false;
    }
  });
  handle("perform", async (action) => {
    if (updater?.busy) throw Error("The desktop is updating.");
    const request = actionSchema.parse(action);
    // Metadata reads are independent of the foreground command and its log.
    if (request.kind === "bindings" || request.kind === "authStatus")
      return service.perform(request, () => {});
    if (busy) throw Error("An operation is already running.");
    if (isReport(request)) report = new AbortController();
    busy = true;
    try {
      return await service.perform(
        request,
        (text) => {
          if (!win.isDestroyed()) win.webContents.send("progress", text);
        },
        report?.signal,
      );
    } finally {
      report = undefined;
      busy = false;
    }
  });
  win.on("close", (e) => {
    if (updater?.busy || !confirmDisconnect()) {
      e.preventDefault();
      return;
    }
    if (
      busy &&
      !report &&
      dialog.showMessageBoxSync(win, {
        message: "An operation is running",
        detail:
          "Closing the window loses progress output and may interrupt the operation.",
        buttons: ["Keep open", "Close"],
        cancelId: 0,
      }) === 0
    )
      e.preventDefault();
  });
  if (!trial && !windowsInstall) win.once("ready-to-show", () => win.show());
  app.on("second-instance", () => {
    if (ready) {
      if (win.isMinimized()) win.restore();
      win.focus();
    }
  });
  void win.loadURL(page);
}
async function start() {
  if (managed && !monitorId && !app.requestSingleInstanceLock())
    return app.quit();
  await app.whenReady();
  const install = managed
    ? await installation(app.getVersion()).catch(() => undefined)
    : undefined;
  if (monitorId) {
    if (install) await monitor(install, monitorId).catch(() => {});
    return app.exit();
  }
  if (trial && !install) return app.exit(1);
  if (process.platform !== "darwin") Menu.setApplicationMenu(null);
  else
    Menu.setApplicationMenu(
      Menu.buildFromTemplate([
        { role: "appMenu" },
        { role: "editMenu" },
        { role: "windowMenu" },
      ]),
    );
  openDesktop(new CliService(), install);
}
void start();
app.on("window-all-closed", () => app.quit());
