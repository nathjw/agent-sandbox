import { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  Box,
  ListChecks,
  ChevronUp,
  X,
  ChevronDown,
  ChevronRight,
  KeyRound,
  FileJson,
  LoaderCircle,
  Monitor,
  Moon,
  Play,
  Plus,
  RefreshCw,
  Search,
  Settings2,
  Square,
  Sun,
  Terminal,
  TriangleAlert,
} from "lucide-react";
import "@fontsource-variable/geist";
import "@fontsource-variable/geist-mono";
import "./tokens.css";
import "./style.css";
import { isReport } from "./service.ts";
import { Report } from "./report.tsx";
import type { Action, Catalog, Sandbox, Summary } from "./service.ts";
import {
  api,
  CopyButton,
  IconButton,
  Modal,
  Row,
  Section,
  Status,
  errorMessage,
  type ConfigLinks,
  type Controls,
  type Prompt,
} from "./ui.tsx";
import { configure, create, destroy, resize } from "./forms.tsx";
import { Resources } from "./resources.tsx";
import { Network, Overview, type PageProps } from "./overview.tsx";

import {
  Harnesses,
  HarnessList,
  LaunchHarness,
  useHarnesses,
} from "./harnesses.tsx";
import { Workspaces, forceSyncPrompt } from "./workspaces.tsx";
import {
  useUpdate,
  UpdateControls,
  UpdateDialog,
  type Update,
} from "./updates.tsx";
import { Configuration } from "./config-editor.tsx";
import { Secrets } from "./secrets.tsx";
import { Setup, setupProfiles } from "./setup.tsx";
import { HostTools } from "./settings.tsx";
import { usePaneSize } from "./panes.tsx";
const tabs = [
  "Overview",
  "Resources",
  "Workspaces",
  "Harnesses",
  "Network",
  "Secrets",
  "Manage",
] as const;
function operationScope(action: Action) {
  if ("id" in action) return action.id;
  if ("scope" in action && action.scope !== "global") return action.scope;
  return "";
}
type Task = {
  kind: Action["kind"];
  distro?: string;
  key: number;
  scope: string;
  label: string;
  state: "Running" | "Failed" | "Done";
  text: string;
};
function Output({
  tasks,
  task,
  focus,
  dismiss,
}: {
  tasks: Task[];
  task?: Task;
  focus: (key: number) => void;
  dismiss: (key: number) => void;
}) {
  const log = useRef<HTMLPreElement>(null);
  const selectedTab = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  const { size, handle } = usePaneSize("output");
  const [open, setOpen] = useState<boolean>();
  const expanded = open ?? tasks.length > 0;
  useEffect(() => {
    follow.current = true;
  }, [task?.key]);
  useEffect(() => {
    if (expanded)
      selectedTab.current?.scrollIntoView({
        block: "nearest",
        inline: "nearest",
      });
  }, [expanded, task?.key]);
  useEffect(() => {
    const el = log.current!;
    if (expanded && follow.current) el.scrollTop = el.scrollHeight;
  }, [expanded, task?.text, task?.key, size]);
  return (
    <div className="output" style={{ height: expanded ? size : undefined }}>
      {expanded && handle}
      <div className="line">
        <strong>
          <Terminal /> Output
          {task && (
            <>
              <Status state={task.state} />
              {!expanded && (
                <span className="operation">
                  {task.scope || "Local host"} · {task.label}
                </span>
              )}
            </>
          )}
        </strong>
        <div className="actions">
          {task?.text && <CopyButton value={task.text} />}
          <button
            className="icon"
            title={expanded ? "Collapse output" : "Expand output"}
            aria-expanded={expanded}
            aria-controls="operation-log"
            onClick={() => setOpen(!expanded)}
          >
            {expanded ? <ChevronDown /> : <ChevronUp />}
          </button>
        </div>
      </div>
      {expanded && tasks.length > 0 && (
        <div className="output-tabs" role="group" aria-label="Output tabs">
          {tasks.map((item) => (
            <div
              className="output-tab"
              key={item.key}
              ref={item === task ? selectedTab : undefined}
            >
              <button
                aria-pressed={item === task}
                onClick={() => focus(item.key)}
                title={item.label + " · " + item.state}
              >
                <i data-state={item.state} />
                <span>
                  #{item.key} {item.scope || "Local host"} · {item.label}
                </span>
              </button>
              {item.state !== "Running" && (
                <IconButton
                  label={`Close output tab #${item.key}`}
                  onClick={() => dismiss(item.key)}
                >
                  <X />
                </IconButton>
              )}
            </div>
          ))}
        </div>
      )}
      <pre
        id="operation-log"
        hidden={!expanded}
        ref={log}
        onScroll={(e) => {
          const el = e.currentTarget;
          follow.current =
            el.scrollHeight - el.scrollTop - el.clientHeight < 20;
        }}
      >
        {task ? task.text || "Waiting for output…" : "No output yet."}
      </pre>
    </div>
  );
}
function pair(a: string, b: string) {
  return a === b ? a : "Mixed";
}
function Inspector(props: PageProps & { pushingSecrets: boolean }) {
  const { box, run, prompt, busy } = props;
  const { id, vms } = box;
  const harnessProps = {
    id,
    installed: box.harnesses,
    available: props.catalog.harnesses,
    items: props.sessions,
    busy,
  };
  const [tab, setTab] = useState<(typeof tabs)[number]>("Overview");
  const [allocated, setAllocated] = useState(box.allocated);
  useEffect(() => setAllocated(box.allocated), [box]);
  const state = pair(vms.sandbox.state, vms.gateway.state);
  return (
    <>
      <div className="hero">
        <span className="glyph">
          <Box />
        </span>
        <div className="grow">
          <h1>{id}</h1>
          <p>
            <Status state={state} />
            {box.profile} · {box.distro}
          </p>
        </div>
        {state !== "Stopped" && (
          <button
            disabled={busy}
            onClick={() =>
              prompt({
                title: "Stop " + id + "?",
                description:
                  "This stops both virtual machines and interrupts active sessions.",
                submit: "Stop",
                action: () => ({ kind: "stop", id }),
              })
            }
          >
            <Square />
            Stop
          </button>
        )}
        {state !== "Running" && (
          <button
            disabled={busy}
            onClick={() => run("Start " + id, { kind: "start", id })}
          >
            <Play />
            Start
          </button>
        )}
        <div className="actions">
          <LaunchHarness {...harnessProps} />
          {box.workspaces.some((w) => w.name === "default") && (
            <button
              disabled={busy}
              className="primary"
              onClick={() =>
                run("Run " + box.agent, {
                  kind: "run",
                  id,
                  workspace: "default",
                })
              }
            >
              <Terminal />
              Run agent ↗
            </button>
          )}
        </div>
      </div>
      {(box.templatesChanged || box.templateUpdatePending) && (
        <div className="panel row template-update" role="status">
          <TriangleAlert aria-hidden="true" />
          <div className="grow">
            <strong>
              {box.templateUpdatePending
                ? "Template update incomplete"
                : "Template images have changed"}
            </strong>
            <p>
              Updating ends active sessions and recreates both VMs. Your
              workspace disk and settings stay in place. Changes on the system
              disks are lost.
            </p>
          </div>
          <button
            className="primary"
            disabled={
              busy || (!box.templateUpdatePending && box.status !== "Ready")
            }
            onClick={() =>
              run("Update sandbox · " + id, { kind: "updateTemplate", id })
            }
          >
            <RefreshCw />
            {box.templateUpdatePending ? "Retry update" : "Update sandbox"}
          </button>
        </div>
      )}
      <nav>
        {tabs.map((t) => (
          <button key={t} aria-current={tab === t} onClick={() => setTab(t)}>
            {t}
          </button>
        ))}
      </nav>
      {tab === "Overview" && (
        <Overview {...props} box={{ ...box, allocated }} />
      )}
      {tab === "Resources" && <Resources id={id} onAllocation={setAllocated} />}
      {tab === "Workspaces" && <Workspaces {...props} />}
      {tab === "Harnesses" && <Harnesses {...harnessProps} />}
      {tab === "Network" && <Network {...props} />}
      {tab === "Secrets" && <Secrets key={id} id={id} {...props} />}
      {tab === "Manage" && (
        <>
          <Section title="Sandbox settings">
            <Row
              title="Software updates"
              description="Review installed versions and approve changes to managed tools."
            >
              <button
                disabled={busy}
                onClick={() =>
                  run("Software updates · " + id, { kind: "checkUpdates", id })
                }
              >
                Check for updates
              </button>
            </Row>
            <Row
              title="Resources"
              description={
                state === "Stopped"
                  ? "Adjust CPUs, memory and disk capacity."
                  : "Stop the sandbox before resizing. Both virtual machines must be stopped."
              }
            >
              <button
                disabled={busy || state !== "Stopped"}
                onClick={() => prompt(resize(id))}
              >
                Resize
              </button>
            </Row>
            <Row
              title="Delete sandbox"
              description="Remove the VM pair and choose which data to keep."
            >
              <button
                disabled={busy}
                className="danger"
                onClick={() => prompt(destroy(id))}
              >
                Delete
              </button>
            </Row>
          </Section>
        </>
      )}
    </>
  );
}
function Host({
  catalog,
  prompt,
  run,
  busy,
  update,
}: Controls & { update?: Update }) {
  return (
    <>
      <div className="hero">
        <span className="glyph">
          <Monitor />
        </span>
        <div className="grow">
          <h1>Local host</h1>
          <p>
            {api.platform === "win32"
              ? "Windows"
              : api.platform === "darwin"
                ? "macOS"
                : "Linux"}
          </p>
        </div>
        <button
          disabled={busy}
          onClick={() => run("CLI version", { kind: "version" })}
        >
          CLI version
        </button>
      </div>
      {update && <UpdateControls state={update} busy={busy} />}
      {catalog.repository && (
        <HostTools catalog={catalog} run={run} prompt={prompt} busy={busy} />
      )}
    </>
  );
}
function App() {
  const [theme, setTheme] = useState(localStorage.theme || "dark");
  const [catalog, setCatalog] = useState<Catalog>();
  const [items, setItems] = useState<Summary[]>([]);
  const [selected, select] = useState<string>(localStorage.selected || "");
  const [host, setHost] = useState<
    "settings" | "secrets" | "config" | "edit" | undefined
  >();
  const [setupProfile, selectProfile] = useState("");
  const openConfig = useRef<(path: string) => void>(null);
  const [configBusy, lockConfig] = useState(false);
  const [repositoryGuard, setRepositoryGuard] = useState<string>();
  const [box, setBox] = useState<Sandbox>();
  const [query, search] = useState("");
  const [error, setError] = useState("");
  const [revision, refresh] = useState(0);
  const [loading, setLoading] = useState(true);
  const [modal, prompt] = useState<Prompt>();
  const [report, setReport] = useState<{ label: string; action: Action }>();
  const [tasks, setTasks] = useState<Task[]>([]);
  const sequence = useRef(0);
  const [active, focus] = useState<number>();
  const navigation = usePaneSize("navigation");
  const filter = useRef<HTMLInputElement>(null);
  const { update, updating, installFailed, dismissFailure } = useUpdate();
  const running = tasks.find((task) => task.state === "Running");
  const busy = configBusy || !!running || updating;
  const offerUpdate =
    update?.phase === "available" &&
    update.tag &&
    !busy &&
    !loading &&
    !modal &&
    !report;
  const setup = !!catalog && (!catalog.repository || !items.length);
  const configuring = host === "config" || host === "edit";
  const showingHost = !!host || setup;
  const scope = showingHost ? "" : selected;
  const task =
    tasks.find((t) => t.key === active) ?? tasks.find((t) => t.scope === scope);
  const reload = () => {
    setLoading(true);
    refresh((n) => n + 1);
  };
  const sessions = useHarnesses(reload);
  useEffect(() => {
    document.documentElement.dataset.theme = theme;
    localStorage.theme = theme;
  }, [theme]);
  useEffect(() => {
    function shortcut(e: KeyboardEvent) {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        filter.current?.select();
      }
    }
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, []);
  useEffect(() => {
    let stale = false;
    setLoading(true);
    setError("");
    async function load() {
      const c = await api.catalog({});
      if (stale) return;
      const list = c.repository
        ? await api
            .list({})
            .then((r) => r.sandboxes)
            .catch((error) => {
              if (!stale) setCatalog(c);
              throw error;
            })
        : [];
      if (stale) return;
      setCatalog(c);
      setItems(list);
      select((old) =>
        list.some((s) => s.id === old) ? old : list[0]?.id || "",
      );
      if (c.repository) {
        const updated = await api.catalog({});
        if (!stale) setCatalog(updated);
      }
    }
    load()
      .catch((e) => {
        if (!stale) setError(errorMessage(e));
      })
      .finally(() => {
        if (!stale) setLoading(false);
      });
    return () => {
      stale = true;
    };
  }, [revision]);
  const [inspectionError, inspectFailed] = useState("");
  useEffect(() => {
    if (!selected || loading || showingHost || error) {
      inspectFailed("");
      return;
    }
    let stale = false;
    localStorage.selected = selected;
    inspectFailed("");
    api
      .inspect({ id: selected })
      .then((s) => {
        if (!stale) setBox(s);
      })
      .catch((e) => {
        if (!stale) {
          setBox(undefined);
          inspectFailed(errorMessage(e));
        }
      });
    return () => {
      stale = true;
    };
  }, [selected, loading, showingHost, error]);
  const run: Controls["run"] = async (label, action) => {
    if (busy || (action.kind === "configure" && repositoryGuard)) return;
    if (isReport(action)) return setReport({ label, action });
    const key = ++sequence.current;
    const scope = operationScope(action);
    const name = label.replace(/\?$/, "");
    const suffix = scope
      ? [" · " + scope, " " + scope].find((end) => name.endsWith(end))
      : undefined;
    const next: Task = {
      kind: action.kind,
      distro: action.kind === "build" ? action.distro : undefined,
      key,
      scope,
      label: suffix ? name.slice(0, -suffix.length) : name,
      state: "Running",
      text: "",
    };
    setTasks((old) => [next, ...old].slice(0, 24));
    focus(key);
    const change = (edit: (t: Task) => Task) =>
      setTasks((old) => old.map((t) => (t.key === key ? edit(t) : t)));
    try {
      const result = await api.perform(
        action,
        (chunk) =>
          typeof chunk === "string" &&
          change((t) => ({ ...t, text: (t.text + chunk).slice(-262144) })),
      );
      if ("code" in result) {
        if (
          result.code === "dirtyDestination" &&
          (action.kind === "push" || action.kind === "pull") &&
          !action.force
        )
          prompt(forceSyncPrompt(action, box));
        throw Error(result.message);
      }
      if (!("ok" in result || "launched" in result || "stdout" in result))
        throw Error("Unexpected operation result.");
      change((t) => ({
        ...t,
        state: "Done",
        text: ("launched" in result
          ? "Terminal launched. Follow the command there and refresh when finished."
          : "stdout" in result
            ? result.stdout + result.stderr
            : t.text || "Completed."
        ).slice(-262144),
      }));
      if (action.kind === "create") {
        select(action.id);
        setHost(undefined);
        search("");
      }
      if (action.kind === "configure" && !configuring) setHost(undefined);
    } catch (e) {
      change((t) => ({
        ...t,
        state: "Failed",
        text: errorMessage(e).slice(-262144),
      }));
    }
    if (
      [
        "create",
        "start",
        "stop",
        "stopAll",
        "delete",
        "updateTemplate",
        "resize",
        "addWorkspace",
        "removeWorkspace",
        "setAgent",
        "configure",
        "build",
        "removeConfig",
        "pullConfig",
        "removeSecret",
      ].includes(action.kind)
    )
      reload();
  };
  const configLink: ConfigLinks["configLink"] = (path) =>
    catalog?.repository ? (
      <button
        className="link config-link"
        disabled={busy || loading}
        onClick={() => {
          focus(undefined);
          openConfig.current?.(path);
        }}
      >
        <code>{path}</code>
      </button>
    ) : (
      <code>{path}</code>
    );
  const controls = catalog && {
    configLink,
    catalog,
    prompt,
    run,
    busy: busy || loading,
    pushingSecrets: running?.kind === "pushSecrets",
  };
  const filtered = items.filter((s) =>
    [s.id, s.profile, s.distro, s.vms.sandbox]
      .join(" ")
      .toLowerCase()
      .includes(query.trim().toLowerCase()),
  );
  const add = () =>
    catalog &&
    prompt(
      create(
        catalog,
        setup ? setupProfiles(catalog, setupProfile).profile : undefined,
      ),
    );
  const choose = (id: string) => {
    focus(undefined);
    select(id);
    setHost(undefined);
    if (id !== selected) setBox(undefined);
  };
  return (
    <>
      <aside style={{ width: navigation.size }}>
        {navigation.handle}
        <div className="brand">
          <img src="icon.png" width="26" height="26" alt="" />
          Agent Sandbox
        </div>
        <button
          className="new"
          disabled={busy || loading || !catalog?.repository}
          onClick={add}
        >
          <Plus />
          New sandbox
        </button>
        <div className="search">
          <Search />
          <input
            type="search"
            ref={filter}
            placeholder="Find sandbox"
            aria-label="Find sandbox"
            value={query}
            onChange={(e) => search(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && filtered[0]) choose(filtered[0].id);
              if (e.key === "Escape") search("");
            }}
          />
          {!query && <kbd>{api.platform === "darwin" ? "⌘" : "Ctrl "}K</kbd>}
        </div>
        <div className="caption">
          Sandboxes <span>{filtered.length}</span>
        </div>
        <div className="list">
          {filtered.map((s) => (
            <button
              key={s.id}
              aria-current={!showingHost && s.id === selected}
              onClick={() => choose(s.id)}
            >
              {s.templatesChanged || s.templateUpdatePending ? (
                <TriangleAlert
                  className="template-warning"
                  aria-label={
                    s.templateUpdatePending
                      ? "Template update incomplete"
                      : "Template images have changed"
                  }
                />
              ) : (
                <Box />
              )}
              <div className="grow">
                <strong>{s.id}</strong>
                <p>
                  {s.profile} · {s.distro}
                </p>
              </div>
              <i
                data-state={pair(s.vms.sandbox, s.vms.gateway)}
                title={
                  "Sandbox " + s.vms.sandbox + " · Gateway " + s.vms.gateway
                }
              />
            </button>
          ))}
          {!filtered.length && !loading && (
            <p>{query ? "No matches" : "No sandboxes"}</p>
          )}
        </div>
        {setup && (
          <button
            className="host"
            aria-current={!host}
            onClick={() => {
              focus(undefined);
              setHost(undefined);
            }}
          >
            <ListChecks />
            Get started
          </button>
        )}
        <button
          className="host"
          aria-current={host === "secrets"}
          onClick={() => {
            focus(undefined);
            setHost("secrets");
          }}
        >
          <KeyRound />
          Global secrets
        </button>
        <button
          className="host"
          aria-current={configuring}
          onClick={() => {
            focus(undefined);
            setHost("config");
          }}
        >
          <FileJson />
          Configuration
        </button>
        <button
          className="host"
          aria-current={host === "settings"}
          onClick={() => {
            focus(undefined);
            setHost("settings");
          }}
        >
          <Settings2 />
          Host settings
        </button>
      </aside>
      <main>
        <header>
          <Monitor />
          Local host
          <ChevronRight />
          {host === "edit" && (
            <>
              <button
                className="link"
                aria-label="Back to configuration"
                onClick={() => setHost("config")}
              >
                Configuration
              </button>
              <ChevronRight />
            </>
          )}
          <strong className="grow">
            {host === "edit"
              ? "Edit"
              : host === "config"
                ? "Configuration"
                : host === "secrets"
                  ? "Global secrets"
                  : host === "settings"
                    ? "Settings"
                    : setup
                      ? "Get started"
                      : selected || "Sandboxes"}
          </strong>
          {update && update.phase === "available" && !showingHost && (
            <button
              onClick={() => {
                focus(undefined);
                setHost("settings");
              }}
            >
              Update {update.tag}
            </button>
          )}
          <HarnessList items={sessions} busy={busy} />
          <IconButton
            label="Refresh"
            disabled={loading || busy}
            onClick={reload}
          >
            <RefreshCw className={loading ? "spin" : ""} />
          </IconButton>
          <IconButton
            label={"Use " + (theme === "dark" ? "light" : "dark") + " theme"}
            onClick={() => setTheme(theme === "dark" ? "light" : "dark")}
          >
            {theme === "dark" ? <Sun /> : <Moon />}
          </IconButton>
        </header>
        <div className="scroll" hidden={!configuring}>
          <article className={host === "edit" ? "config-page" : undefined}>
            {error && configuring && (
              <div className="error" role="alert">
                {error}
                <button disabled={loading} onClick={reload}>
                  Retry
                </button>
              </div>
            )}
            {controls && (
              <Configuration
                key={controls.catalog.repository?.url}
                ref={openConfig}
                {...controls}
                active={configuring}
                editing={host === "edit"}
                edit={() => setHost("edit")}
                lock={lockConfig}
                setRepositoryGuard={setRepositoryGuard}
                reload={reload}
              />
            )}
          </article>
        </div>
        {!configuring && (
          <div className="scroll" key={showingHost ? "host:" + host : selected}>
            <article>
              {error && (
                <div className="error" role="alert">
                  {error}
                  <div className="actions">
                    <button disabled={loading} onClick={reload}>
                      Retry
                    </button>
                    <button
                      disabled={busy || loading || !!repositoryGuard}
                      title={repositoryGuard}
                      onClick={() => prompt(configure)}
                    >
                      Connect configuration
                    </button>
                  </div>
                </div>
              )}
              {controls && host === "secrets" ? (
                <Secrets {...controls} />
              ) : controls && host === "settings" ? (
                <Host {...controls} update={update} />
              ) : error ? null : controls && box?.id === selected ? (
                <Inspector {...controls} box={box} sessions={sessions} />
              ) : !loading && inspectionError ? (
                <p role="alert">{inspectionError}</p>
              ) : (loading && !catalog) || selected ? (
                <div className="empty">
                  <LoaderCircle className="spin" />
                  Reading local state…
                </div>
              ) : controls ? (
                <Setup
                  {...controls}
                  creating={running?.kind === "create"}
                  repositoryGuard={repositoryGuard}
                  choice={setupProfile}
                  selectProfile={selectProfile}
                  operation={tasks.find(
                    (t) => t.kind === "configure" || t.kind === "build",
                  )}
                />
              ) : null}
            </article>
          </div>
        )}
        <Output
          task={task}
          tasks={tasks}
          focus={focus}
          dismiss={(key) => {
            setTasks((old) => old.filter((t) => t.key !== key));
            if (key === active) focus(undefined);
          }}
        />
      </main>
      {update && (offerUpdate || updating || installFailed) && (
        <UpdateDialog
          key={update.tag}
          state={update}
          dismissFailure={dismissFailure}
        />
      )}
      {report && (
        <Report
          {...report}
          close={() => setReport(undefined)}
          run={run}
          busy={busy}
        />
      )}
      {modal && (
        <Modal spec={modal} close={() => prompt(undefined)} run={run} />
      )}
    </>
  );
}
createRoot(document.getElementById("root")!).render(<App />);
