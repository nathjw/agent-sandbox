import { isAbsolute } from "node:path";
import { action, type Action } from "./service.ts";

export interface Invocation {
  args: string[];
  cwd?: string;
}
function sizing(a: Extract<Action, { kind: "resize" | "create" }>) {
  const args: string[] = [];
  for (const [key, value] of Object.entries({
    cpus: a.cpus,
    memory: a.memory,
    disk: a.disk,
    "workspace-disk": a.workspaceDisk,
  })) {
    if (value) args.push("--" + key, value);
  }
  return args;
}
export function invocation(request: Action): Invocation {
  const command = argumentsFor(request);
  const dash = command.args.indexOf("--");
  command.args.splice(dash < 0 ? command.args.length : dash, 0, "--json");
  return command;
}

function argumentsFor(request: Action): Invocation {
  const result = action.safeParse(request);
  if (!result.success) {
    const issue = result.error.issues[0];
    throw Error("Invalid " + issue.path.join(".") + ". " + issue.message);
  }
  const a = result.data;
  if ("directory" in a && !isAbsolute(a.directory))
    throw Error("Choose an absolute project path.");
  const ws = "workspace" in a ? [a.id, "--workspace", a.workspace] : [];
  switch (a.kind) {
    case "updateTemplate":
      return { args: ["update-template", a.id] };
    case "start":
    case "stop":
    case "status":
    case "ssh":
    case "mount":
    case "unmount":
      return { args: [a.kind, a.id] };
    case "version":
      return { args: ["version"] };
    case "stopAll":
      return { args: ["stop", "--all"] };
    case "hostDiagnostics":
      return { args: ["host", "diag"] };
    case "gatewaySSH":
      return { args: ["gateway", "ssh", a.id] };
    case "gatewayDiagnostics":
      return { args: ["gateway", "diag", a.id] };
    case "gatewayLogs":
      return { args: ["gateway", "logs", a.id] };
    case "gatewayShell":
      return { args: ["gateway", "shell", a.id] };
    case "checkUpdates":
      return { args: ["update", a.id, "--check"] };
    case "applyUpdates":
      return {
        args: ["update", a.id, "--all", "--confirm-plan", a.plan],
      };
    case "configure":
      if (/^https?:\/\/[^/\s]+@/i.test(a.repository))
        throw Error("Remove embedded credentials from the repository URL.");
      if (/^[a-z][a-z0-9+.-]*::/i.test(a.repository))
        throw Error("Use a repository URL or absolute path.");
      return { args: ["config", "set", a.repository] };
    case "pullConfig":
      return { args: ["config", "pull"] };
    case "removeConfig":
      return { args: ["config", "remove"] };
    case "build":
      return {
        args: [
          "build",
          ...(a.distro ? ["--distro", a.distro] : []),
          ...(a.force ? ["--force"] : []),
          ...(a.nested ? ["--nested"] : []),
        ],
      };
    case "create":
      return {
        cwd: a.directory,
        args: [
          "new",
          "--name",
          a.id,
          "--profile",
          a.profile,
          "--agent",
          a.agent,
          ...sizing(a),
          ...(a.nested ? ["--nested"] : []),
          ...(a.diagnostics ? [] : ["--diag-capture=false"]),
        ],
      };
    case "resize": {
      const options = sizing(a);
      if (!options.length) throw Error("Enter at least one size.");
      return { args: ["resize", a.id, ...options] };
    }
    case "delete":
      return {
        args: [
          "delete",
          a.id,
          ...(a.forget ? ["--forget"] : []),
          ...(a.deleteDisk ? ["--delete-disk"] : []),
        ],
      };
    case "addWorkspace":
      return {
        cwd: a.directory,
        args: ["workspace", "new", ...ws, "--agent", a.agent],
      };
    case "setAgent":
      return { args: ["workspace", "set-agent", ...ws, "--agent", a.agent] };
    case "removeWorkspace":
      return { args: ["workspace", "delete", ...ws, "--force"] };
    case "push":
    case "pull":
      return { args: ["sync", a.kind, ...ws, ...(a.force ? ["--force"] : [])] };
    case "shell":
    case "code":
      return { args: [a.kind, ...ws] };
    case "run":
      return {
        args: ["run", ...ws, ...(a.agent ? ["--agent", a.agent] : [])],
      };
    case "execute":
      // asb exec already loads the guest login environment. A second login
      // runs the Bash profile hooks under sh and leaks Docker diagnostics.
      return { args: ["exec", ...ws, "--", "sh", "-c", a.command] };
    case "authStatus":
      return { args: ["auth", "status", ...(a.provider ? [a.provider] : [])] };
    case "login":
    case "logout":
      return {
        args: ["auth", a.kind, a.provider],
      };
    case "bindings":
      return { args: ["secret", "list", a.scope] };
    case "pushSecrets":
      return {
        args: ["config", "refresh", a.scope === "global" ? "--all" : a.scope],
      };
    case "removeSecret":
      return { args: ["secret", "remove", "--literal", a.scope, a.name] };
  }
}
