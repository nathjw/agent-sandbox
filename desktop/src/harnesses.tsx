import { useEffect, useRef, useState } from "react";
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
              <button
                className="link"
                title="Open in browser"
                onClick={() => void command("open")}
              >
                {session.address}
                <ArrowUpRight />
              </button>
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

export function Harnesses({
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
    <Section title="Harnesses">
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
    </Section>
  );
}

export function HarnessList({
  items,
  busy,
}: {
  items: HarnessSession[];
  busy: boolean;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  if (!items.length) return null;
  const count = items.filter(
    (s) => !["Disconnected", "Failed"].includes(s.phase),
  ).length;
  return (
    <>
      <button className="ghost" onClick={() => dialog.current?.showModal()}>
        <Plug />
        Harnesses · {count}
      </button>
      <dialog
        ref={dialog}
        className="report wide"
        aria-label="Harness sessions"
      >
        <div className="line">
          <h2>Harness sessions</h2>
          <IconButton label="Close" onClick={() => dialog.current?.close()}>
            <X />
          </IconButton>
        </div>
        <div className="report-body">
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
          </div>
        </div>
      </dialog>
    </>
  );
}
