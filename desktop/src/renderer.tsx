import { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  Box,
  Boxes,
  ChevronUp,
  ChevronDown,
  ChevronRight,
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
} from "lucide-react";
import "@fontsource-variable/geist";
import "@fontsource-variable/geist-mono";
import "./tokens.css";
import "./style.css";
import type { Catalog, Sandbox, Summary } from "./service.ts";
import {
  api,
  CopyButton,
  IconButton,
  Modal,
  Row,
  Section,
  Status,
  errorMessage,
  type Controls,
  type Prompt,
} from "./ui.tsx";
import { configure, create, destroy, resize } from "./forms.tsx";
import { Network, Overview, type PageProps } from "./overview.tsx";

import { Workspaces } from "./workspaces.tsx";
import { useUpdate, UpdateControls, type Update } from "./updates.tsx";
import { HostTools, Secrets } from "./settings.tsx";
import { usePaneSize } from "./panes.tsx";
const tabs = ["Overview", "Workspaces", "Network", "Manage"] as const;
type Task = {
  label: string;
  state: "Running" | "Failed" | "Done";
  text: string;
};
function Output({ task }: { task?: Task }) {
  const log = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  const { size, handle } = usePaneSize("output");
  const [open, setOpen] = useState<boolean>();
  const expanded = open ?? !!task;
  useEffect(() => {
    if (task?.state === "Running") follow.current = true;
  }, [task?.label, task?.state]);
  useEffect(() => {
    const el = log.current!;
    if (expanded && follow.current) el.scrollTop = el.scrollHeight;
  }, [expanded, task?.text, size]);
  return (
    <div className="output" style={{ height: expanded ? size : undefined }}>
      {expanded && handle}
      <div className="line">
        <strong>
          <Terminal /> Output
          {task && (
            <>
              <Status state={task.state} />
              <span className="operation">{task.label}</span>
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
function Inspector(props: PageProps) {
  const { box, run, prompt, busy } = props;
  const { id, vms } = box;
  const [tab, setTab] = useState<(typeof tabs)[number]>("Overview");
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
        {box.workspaces.some((w) => w.name === "default") && (
          <button
            disabled={busy}
            className="primary"
            onClick={() =>
              run("Run " + box.agent, { kind: "run", id, workspace: "default" })
            }
          >
            <Terminal />
            Run agent ↗
          </button>
        )}
      </div>
      <nav>
        {tabs.map((t) => (
          <button key={t} aria-current={tab === t} onClick={() => setTab(t)}>
            {t}
          </button>
        ))}
      </nav>
      {tab === "Overview" && <Overview {...props} />}
      {tab === "Workspaces" && <Workspaces {...props} />}
      {tab === "Network" && <Network {...props} />}
      {tab === "Manage" && (
        <>
          <Secrets
            run={run}
            prompt={prompt}
            busy={busy}
            id={id}
            labels={box.secrets}
          />
          <Section title="Sandbox settings">
            <Row
              title="Software updates"
              description="Review installed tools and approve updates in a terminal."
            >
              <button
                disabled={busy}
                onClick={() =>
                  run("Check updates · " + id, { kind: "checkUpdates", id })
                }
              >
                Check
              </button>
              <button
                disabled={busy}
                onClick={() =>
                  run("Update · " + id, { kind: "applyUpdates", id })
                }
              >
                Update ↗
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
  const repo = catalog.repository;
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
      <Section title="Configuration">
        <Row
          title={repo?.url || "Connect a configuration repository"}
          description={
            repo
              ? "main · " + repo.lastCommit.slice(0, 12)
              : "Choose a trusted repository to load your profiles, agents and harnesses."
          }
        >
          {repo && (
            <button
              disabled={busy}
              onClick={() =>
                prompt({
                  title: "Pull configuration?",
                  description:
                    "Reapply main from the repository, overwriting local edits to managed files.",
                  submit: "Pull",
                  action: () => ({ kind: "pullConfig" }),
                })
              }
            >
              Pull
            </button>
          )}
          <button
            disabled={busy}
            className="primary"
            onClick={() => prompt(configure)}
          >
            {repo ? "Change" : "Connect"}
          </button>
        </Row>
        {repo &&
          (["profiles", "agents", "harnesses"] as const).map((key) => (
            <Row
              key={key}
              title={key[0].toUpperCase() + key.slice(1)}
              description={catalog[key].join(", ") || "—"}
            />
          ))}
      </Section>
      {repo && <HostTools run={run} prompt={prompt} busy={busy} />}
    </>
  );
}
function App() {
  const [theme, setTheme] = useState(localStorage.theme || "dark");
  const [catalog, setCatalog] = useState<Catalog>();
  const [items, setItems] = useState<Summary[]>([]);
  const [selected, select] = useState<string>(localStorage.selected || "");
  const [host, setHost] = useState(false);
  const [box, setBox] = useState<Sandbox>();
  const [query, search] = useState("");
  const [error, setError] = useState("");
  const [revision, refresh] = useState(0);
  const [loading, setLoading] = useState(true);
  const [modal, prompt] = useState<Prompt>();
  const [task, setTask] = useState<Task>();
  const navigation = usePaneSize("navigation");
  const filter = useRef<HTMLInputElement>(null);
  const update = useUpdate();
  const busy =
    task?.state === "Running" ||
    !!(
      update &&
      ["downloading", "verifying", "restarting"].includes(update.phase)
    );
  const setup = catalog && !catalog.repository;
  const showingHost = host || setup;
  const reload = () => {
    setLoading(true);
    refresh((n) => n + 1);
  };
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
      const c = await api.catalog();
      if (stale) return;
      setCatalog(c);
      const list = c.repository ? await api.list() : [];
      if (stale) return;
      setItems(list);
      select((old) =>
        list.some((s) => s.id === old) ? old : list[0]?.id || "",
      );
      if (c.repository) {
        const updated = await api.catalog();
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
      .inspect(selected)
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
    if (busy) return;
    setTask({ label, state: "Running", text: "" });
    try {
      const result = await api.perform(action, (chunk) =>
        setTask(
          (old) => old && { ...old, text: (old.text + chunk).slice(-262144) },
        ),
      );
      setTask({ label, state: "Done", text: result || "Completed." });
      if (action.kind === "create") {
        select(action.id);
        setHost(false);
        search("");
      }
      if (action.kind === "configure") setHost(false);
    } catch (e) {
      setTask({ label, state: "Failed", text: errorMessage(e) });
    }
    if (
      [
        "create",
        "start",
        "stop",
        "stopAll",
        "delete",
        "resize",
        "addWorkspace",
        "removeWorkspace",
        "setAgent",
        "configure",
        "removeConfig",
        "pullConfig",
        "removeSecret",
      ].includes(action.kind)
    )
      reload();
  };
  const controls = catalog && { catalog, prompt, run, busy: busy || loading };
  const filtered = items.filter((s) =>
    [s.id, s.profile, s.distro, s.vms.sandbox]
      .join(" ")
      .toLowerCase()
      .includes(query.trim().toLowerCase()),
  );
  const add = () => catalog && prompt(create(catalog));
  const choose = (id: string) => {
    select(id);
    setHost(false);
    if (id !== selected) setBox(undefined);
  };
  return (
    <>
      <aside style={{ width: navigation.size }}>
        {navigation.handle}
        <div className="brand">
          <Boxes />
          Agent Sandbox
        </div>
        <button
          className="new"
          disabled={busy || loading || !catalog || setup}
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
              <Box />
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
        <button
          className="host"
          aria-current={!!showingHost}
          onClick={() => setHost(true)}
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
          <strong className="grow">
            {showingHost ? "Settings" : selected || "Sandboxes"}
          </strong>
          {update && update.phase === "available" && !showingHost && (
            <button onClick={() => setHost(true)}>Update {update.tag}</button>
          )}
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
        <div className="scroll" key={showingHost ? "host" : selected}>
          <article>
            {error && (
              <div className="error" role="alert">
                {error}
                <div className="actions">
                  <button disabled={loading} onClick={reload}>
                    Retry
                  </button>
                  <button onClick={() => prompt(configure)}>
                    Connect configuration
                  </button>
                </div>
              </div>
            )}
            {controls && showingHost ? (
              <Host {...controls} update={update} />
            ) : error ? null : controls && box?.id === selected ? (
              <Inspector {...controls} box={box} />
            ) : !loading && inspectionError ? (
              <p role="alert">{inspectionError}</p>
            ) : loading || selected ? (
              <div className="empty">
                <LoaderCircle className="spin" />
                Reading local state…
              </div>
            ) : (
              <div className="empty">
                <Boxes />
                <h1>Create your first sandbox</h1>
                <p>
                  Choose a Git project, a profile and an agent to get started.
                </p>
                <button className="primary" disabled={busy} onClick={add}>
                  <Plus />
                  New sandbox
                </button>
              </div>
            )}
          </article>
        </div>
        <Output task={task} />
      </main>
      {modal && (
        <Modal spec={modal} close={() => prompt(undefined)} run={run} />
      )}
    </>
  );
}
createRoot(document.getElementById("root")!).render(<App />);
