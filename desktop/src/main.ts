import { app, BrowserWindow, dialog, ipcMain, Menu } from "electron";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { CliService } from "./cli.ts";
import {
  action as actionSchema,
  sandboxId,
  type SandboxService,
} from "./service.ts";

import { releaseFolder, cliName } from "./package.ts";
const folder = app.isPackaged ? releaseFolder(app.getVersion()) : undefined;
if (folder) {
  process.env.ASB_DESKTOP_CLI = join(folder, cliName);
  process.env.ASB_NO_UPDATE_CHECK = "1";
}
const page = pathToFileURL(join(__dirname, "index.html")).href;
function openDesktop(service: SandboxService) {
  const win = new BrowserWindow({
    width: 1240,
    height: 830,
    minWidth: 820,
    minHeight: 600,
    backgroundColor: "#18191a",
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
  handle("catalog", () => service.catalog());
  handle("list", () => service.list());
  handle("inspect", (id) => service.inspect(sandboxId.parse(id)));
  handle(
    "chooseDirectory",
    async () =>
      (await dialog.showOpenDialog(win, { properties: ["openDirectory"] }))
        .filePaths[0],
  );
  let busy = false;
  handle("perform", async (action) => {
    if (busy) throw Error("An operation is already running.");
    busy = true;
    try {
      return await service.perform(actionSchema.parse(action), (text) => {
        if (!win.isDestroyed()) win.webContents.send("progress", text);
      });
    } finally {
      busy = false;
    }
  });
  win.on("close", (e) => {
    if (
      busy &&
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
  win.once("ready-to-show", () => win.show());
  void win.loadURL(page);
}
app.whenReady().then(() => {
  if (process.platform !== "darwin") Menu.setApplicationMenu(null);
  else
    Menu.setApplicationMenu(
      Menu.buildFromTemplate([
        { role: "appMenu" },
        { role: "editMenu" },
        { role: "windowMenu" },
      ]),
    );
  openDesktop(new CliService());
});
app.on("window-all-closed", () => app.quit());
