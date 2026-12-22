import {
  ArrowDownToLine,
  ArrowUpFromLine,
  CodeXml,
  FolderGit2,
  Plus,
  Terminal,
} from "lucide-react";
import type { PageProps } from "./overview.tsx";
import type { Action, Sandbox } from "./service.ts";
import { Choice, Folder, Row, Section, api, type Prompt } from "./ui.tsx";

export function forceSyncPrompt(
  action: Action,
  message: string,
  box: Sandbox | undefined,
): Prompt | undefined {
  if ((action.kind !== "push" && action.kind !== "pull") || action.force)
    return;
  // Other sync refusals (divergence and origin mismatch) also mention --force.
  const refusal = `error: sync ${action.kind} refused: destination has uncommitted changes`;
  if (!message.split(/\r?\n/).some((line) => line.startsWith(refusal))) return;

  const push = action.kind === "push";
  const hostPath = box?.workspaces.find(
    (w) => w.name === action.workspace,
  )?.hostPath;
  const destination = push
    ? `The workspace in sandbox “${action.id}”`
    : `The host repository${hostPath ? " at " + hostPath : ""}`;
  const submit = "Force " + action.kind;
  return {
    title: push
      ? `Force push “${action.workspace}”?`
      : `Force pull “${action.workspace}” from ${action.id}?`,
    description:
      `${destination} has uncommitted changes. A forced sync tries to stash them first, but continues even if the stash fails. ` +
      "You could lose changes or commits that exist only there.",
    danger: true,
    submit,
    action: () => ({ ...action, force: true }),
  };
}

export function Workspaces({ box, catalog, prompt, run, busy }: PageProps) {
  const { id } = box;
  return (
    <>
      <div className="line">
        <h2>Workspaces · {box.workspaces.length}</h2>
        <button
          disabled={busy}
          onClick={() =>
            prompt({
              title: "New workspace",
              description:
                "Copy a local Git repository into " +
                id +
                " and seed the agent home.",
              submit: "Create workspace",
              content: (
                <>
                  <Choice name="workspace" label="Workspace name" />
                  <Folder />
                  <Choice
                    name="agent"
                    label="Default agent"
                    options={catalog.agents}
                    initial={box.agent || catalog.agents[0]}
                  />
                </>
              ),
              action: (get) => ({
                kind: "addWorkspace",
                id,
                directory: get("directory"),
                workspace: get("workspace"),
                agent: get("agent"),
              }),
            })
          }
        >
          <Plus />
          New workspace
        </button>
      </div>
      {box.workspaces.map((w) => {
        const target = { id, workspace: w.name };
        const agents = Array.from(
          new Set([...(w.agents || []), ...catalog.agents]),
        );
        return (
          <section className="panel workspace" key={w.name}>
            <Row
              title={
                <span className="identity">
                  <FolderGit2 />
                  {w.name}
                </span>
              }
              description={w.hostPath || "No linked repository"}
            >
              <button
                disabled={busy}
                onClick={() =>
                  run("Run " + w.agent + " · " + w.name, {
                    kind: "run",
                    ...target,
                  })
                }
              >
                <Terminal />
                Run {w.agent} ↗
              </button>
              <button
                disabled={busy}
                onClick={() =>
                  run("Workspace shell · " + w.name, {
                    kind: "shell",
                    ...target,
                  })
                }
              >
                Shell ↗
              </button>
              <button
                disabled={busy}
                onClick={() =>
                  run("VS Code · " + w.name, { kind: "code", ...target })
                }
              >
                <CodeXml />
                VS Code
              </button>
            </Row>
            <Row
              title={"Default agent · " + w.agent}
              description={
                w.agents?.length
                  ? "Provisioned here · " + w.agents.join(", ")
                  : undefined
              }
            >
              <button
                disabled={busy}
                onClick={() =>
                  prompt({
                    title: "Choose agent · " + w.name,
                    submit: "Continue",
                    content: (
                      <>
                        <Choice
                          name="agent"
                          label="Agent"
                          initial={w.agent}
                          options={agents}
                        />
                        <label>
                          <input type="checkbox" name="save" /> Set as default
                          instead of running once
                        </label>
                      </>
                    ),
                    action: (get) => ({
                      kind: get("save") ? "setAgent" : "run",
                      ...target,
                      agent: get("agent"),
                    }),
                  })
                }
              >
                Choose agent
              </button>
              <button
                disabled={busy}
                onClick={() =>
                  prompt({
                    title: "Execute in " + w.name,
                    description:
                      "Runs as the agent user inside " +
                      id +
                      ". Avoid credentials in commands and output.",
                    submit: "Execute",
                    content: (
                      <label>
                        Guest command
                        <textarea
                          rows={4}
                          name="command"
                          required
                          placeholder="git status --short"
                          spellCheck={false}
                        />
                      </label>
                    ),
                    action: (get) => ({
                      kind: "execute",
                      ...target,
                      command: get("command"),
                    }),
                  })
                }
              >
                Execute…
              </button>
            </Row>
            {w.hostPath && (
              <Row
                title="Git sync"
                description="Push commits to the sandbox or pull them back to the host."
              >
                {(["push", "pull"] as const).map((kind) => {
                  const push = kind === "push";
                  const label = push ? "Push" : "Pull";
                  return (
                    <button
                      key={kind}
                      disabled={busy}
                      onClick={() =>
                        prompt({
                          title: label + " · " + w.name,
                          description: push
                            ? "Copy commits from " +
                              w.hostPath +
                              " to " +
                              id +
                              "."
                            : "Copy commits from " +
                              id +
                              " to " +
                              w.hostPath +
                              ".",
                          submit: label,
                          action: () => ({ kind, ...target }),
                        })
                      }
                    >
                      {push ? <ArrowUpFromLine /> : <ArrowDownToLine />}
                      {label}
                    </button>
                  );
                })}
              </Row>
            )}
            {w.name !== "default" && (
              <Row
                title="Remove workspace"
                description="The host repository stays in place."
              >
                <button
                  className="danger"
                  disabled={busy}
                  onClick={() =>
                    prompt({
                      danger: true,
                      title: "Remove " + w.name + "?",
                      description:
                        "Delete this workspace from " +
                        id +
                        ", including any unsynced work. The host repository stays in place.",
                      submit: "Remove workspace",
                      action: () => ({ kind: "removeWorkspace", ...target }),
                    })
                  }
                >
                  Remove
                </button>
              </Row>
            )}
          </section>
        );
      })}
      {api.platform !== "linux" && (
        <Section title="Host integration">
          <Row
            title="Workspace storage"
            description="Map the sandbox data directory on this computer."
          >
            <button
              disabled={busy}
              onClick={() => run("Mount " + id, { kind: "mount", id })}
            >
              Mount
            </button>
            <button
              disabled={busy}
              onClick={() => run("Unmount " + id, { kind: "unmount", id })}
            >
              Unmount
            </button>
          </Row>
        </Section>
      )}
    </>
  );
}
