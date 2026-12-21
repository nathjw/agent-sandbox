import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  ArrowUpRight,
  Check,
  Copy,
  LoaderCircle,
  Plug,
  Unplug,
  X,
} from "lucide-react";
import { errorMessage, IconButton, Section, Status } from "./ui.tsx";
import type {
  HarnessBridge,
  HarnessCommand,
  HarnessSession,
  HarnessTarget,
} from "./service.ts";

declare global {
  interface Window {
    harnesses?: HarnessBridge;
  }
}

export function useHarnesses(reload: () => void) {
  const [items, setItems] = useState<HarnessSession[]>([]);
  useEffect(() => {
    const bridge = window.harnesses;
    if (!bridge) return;
    let previous: HarnessSession[] = [];
    let changed = false,
      disposed = false;
    const unsubscribe = bridge.subscribe((next) => {
      changed = true;
      if (
        next.some(
          (s) =>
            s.phase === "Running" &&
            previous.some(
              (p) =>
                p.id === s.id &&
                p.harness === s.harness &&
                p.phase === "Starting",
            ),
        )
      )
        reload();
      previous = next;
      setItems(next);
    });
    void bridge.list().then((current) => {
      if (!changed && !disposed) {
        previous = current;
        setItems(current);
      }
    });
    return () => {
      disposed = true;
      unsubscribe();
    };
  }, []);
  return items;
}

function SessionRow({
  target,
  session,
  installed,
  busy,
  global = false,
}: {
  target: HarnessTarget;
  session?: HarnessSession;
  installed?: boolean;
  busy: boolean;
  global?: boolean;
}) {
  const [error, setError] = useState("");
  const [copied, setCopied] = useState("");
  const [pending, setPending] = useState(false);
  const [desktop, setDesktop] = useState<boolean>();
  const orchestrator = target.harness === "orchestrator";
  useEffect(() => {
    if (!orchestrator || !window.harnesses) return;
    let current = true;
    const check = () =>
      void window.harnesses
        ?.orchestratorInstalled()
        .then((installed) => {
          if (current) setDesktop(installed);
        })
        .catch(() => {
          if (current) setError("Could not check the desktop installation.");
        });
    check();
    window.addEventListener("focus", check);
    window.addEventListener("orchestrator-install", check);
    return () => {
      current = false;
      window.removeEventListener("focus", check);
      window.removeEventListener("orchestrator-install", check);
    };
  }, [orchestrator, session?.phase]);
  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(""), 1600);
    return () => clearTimeout(timer);
  }, [copied]);
  async function command(kind: HarnessCommand["kind"]) {
    setError("");
    setPending(true);
    try {
      if (!window.harnesses) throw Error("Harness service unavailable.");
      await window.harnesses.command({
        kind,
        id: target.id,
        harness: target.harness,
      });
      if (kind === "copyCode" || kind === "copyURL") setCopied(kind);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      if (kind === "installOrchestrator" || kind === "openOrchestrator")
        window.dispatchEvent(new Event("orchestrator-install"));
      setPending(false);
    }
  }
  const phase = session?.phase;
  const starting = phase === "Starting";
  const running = phase === "Running";
  const stopping = phase === "Disconnecting";
  const progress = session?.progress || [];
  return (
    <div className="harness">
      <div className="row">
        <div className="grow">
          <div className="identity">
            {starting || stopping ? (
              <LoaderCircle className="spin" />
            ) : (
              <Plug />
            )}
            <strong>
              {global ? target.id + " · " : ""}
              {target.harness}
            </strong>
            {phase && <Status state={phase} />}
          </div>
          {running && session ? (
            <div className="connection">
              {orchestrator ? (
                <code>{session.address}</code>
              ) : (
                <button
                  className="link"
                  title="Open in browser"
                  onClick={() => void command("open")}
                >
                  {session.address}
                  <ArrowUpRight />
                </button>
              )}
              <span>Guest port {session.guestPort}</span>
            </div>
          ) : (
            <p>
              {session?.error ||
                (starting
                  ? progress.at(-1) || "Preparing the sandbox…"
                  : stopping
                    ? "Closing the local tunnel…"
                    : phase === "Disconnected"
                      ? "Local tunnel closed."
                      : installed
                        ? "Installed in this sandbox"
                        : orchestrator
                          ? "Launch installs the daemon in this sandbox."
                          : "Available to install")}
            </p>
          )}
        </div>
        <div className="actions">
          {running && (
            <>
              <button onClick={() => void command("copyURL")}>
                {copied === "copyURL" ? <Check /> : <Copy />}
                {session?.pairing ? "Copy address" : "Copy link"}
              </button>
              {session?.pairing && (
                <button onClick={() => void command("copyCode")}>
                  {copied === "copyCode" ? <Check /> : <Copy />}Copy pairing
                  code
                </button>
              )}
            </>
          )}
          {starting || running || stopping ? (
            <button
              disabled={stopping || pending}
              onClick={() => void command("disconnect")}
            >
              <Unplug />
              {starting ? "Cancel setup" : "Disconnect"}
            </button>
          ) : (
            <>
              <button
                disabled={busy || pending}
                onClick={() => void command("start")}
              >
                {phase === "Failed"
                  ? "Retry"
                  : phase === "Disconnected"
                    ? "Reconnect"
                    : "Launch"}
              </button>
              {session && (
                <IconButton
                  label="Dismiss session"
                  onClick={() => void command("dismiss")}
                >
                  <X />
                </IconButton>
              )}
            </>
          )}
        </div>
      </div>
      {orchestrator && desktop !== undefined && (
        <div className="orchestrator-action">
          {desktop === false ? (
            <button
              disabled={pending}
              onClick={() => void command("installOrchestrator")}
            >
              {pending ? <LoaderCircle className="spin" /> : <ArrowUpRight />}
              Install Agent Orchestrator Desktop
            </button>
          ) : running ? (
            <button
              className="primary"
              disabled={pending}
              onClick={() => void command("openOrchestrator")}
            >
              {pending ? <LoaderCircle className="spin" /> : <ArrowUpRight />}
              Open in Agent Orchestrator Desktop
            </button>
          ) : null}
          <p>
            {!desktop
              ? "Install the desktop on this computer to pair automatically."
              : running
                ? "Opens this sandbox as a remote host and pairs it if needed."
                : "Desktop installed. Launch the harness to open this sandbox in Orchestrator."}
          </p>
        </div>
      )}
      {!!progress.length && (
        <details>
          <summary>Setup progress</summary>
          <pre>{progress.join("\n")}</pre>
        </details>
      )}
      {error && <p role="alert">{error}</p>}
    </div>
  );
}

function HarnessRows({
  id,
  installed,
  available,
  items,
  busy,
}: {
  id: string;
  installed: string[];
  available: string[];
  items: HarnessSession[];
  busy: boolean;
}) {
  const sessions = items.filter((s) => s.id === id);
  const all = [
    ...new Set([...sessions.map((s) => s.harness), ...installed, ...available]),
  ];
  return (
    <>
      {all.map((harness) => (
        <SessionRow
          key={harness}
          target={{ id, harness }}
          session={sessions.find((s) => s.harness === harness)}
          installed={installed.includes(harness)}
          busy={busy}
        />
      ))}
      {!all.length && <div className="row">No harnesses configured</div>}
      {!!all.length && (
        <p className="tunnel-note">
          Launch starts the sandbox if needed. Disconnect closes the local
          tunnel and leaves the guest service running.
        </p>
      )}
    </>
  );
}

type HarnessProps = Parameters<typeof HarnessRows>[0];

function SessionDialog({
  title,
  close,
  children,
}: {
  title: string;
  close: () => void;
  children: ReactNode;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    dialog.current!.showModal();
  }, []);
  return (
    <dialog
      ref={dialog}
      className="report wide"
      aria-label={title}
      onCancel={close}
    >
      <div className="line">
        <h2>{title}</h2>
        <IconButton label="Close" onClick={close}>
          <X />
        </IconButton>
      </div>
      <div className="report-body">{children}</div>
    </dialog>
  );
}

export function Harnesses(props: HarnessProps) {
  return (
    <Section title="Harnesses">
      <HarnessRows {...props} />
    </Section>
  );
}

export function LaunchHarness(props: HarnessProps) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button aria-haspopup="dialog" onClick={() => setOpen(true)}>
        <Plug />
        Launch harness
      </button>
      {open && (
        <SessionDialog
          title={"Launch harness · " + props.id}
          close={() => setOpen(false)}
        >
          <div className="panel">
            <HarnessRows {...props} />
          </div>
        </SessionDialog>
      )}
    </>
  );
}

export function HarnessList({
  items,
  busy,
}: {
  items: HarnessSession[];
  busy: boolean;
}) {
  const [open, setOpen] = useState(false);
  const count = items.filter(
    (s) => !["Disconnected", "Failed"].includes(s.phase),
  ).length;
  return (
    <>
      {items.length > 0 && (
        <button
          className="ghost"
          aria-haspopup="dialog"
          onClick={() => setOpen(true)}
        >
          <Plug />
          Harnesses · {count}
        </button>
      )}
      {open && (
        <SessionDialog title="Harness sessions" close={() => setOpen(false)}>
          <p>
            Disconnect closes a local tunnel. The service keeps running in its
            sandbox.
          </p>
          <div className="panel">
            {items.map((s) => (
              <SessionRow
                key={s.id + "/" + s.harness}
                target={s}
                session={s}
                global
                busy={busy}
              />
            ))}
            {!items.length && <div className="row">No sessions</div>}
          </div>
        </SessionDialog>
      )}
    </>
  );
}
