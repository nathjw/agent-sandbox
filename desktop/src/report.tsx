import { useEffect, useRef, useState } from "react";
import {
  ArrowDown,
  CheckCircle2,
  CircleAlert,
  LoaderCircle,
  X,
} from "lucide-react";
import type {
  Action,
  BindingReport,
  Result,
  SoftwareReport,
} from "./service.ts";
import { api, CopyButton, errorMessage, IconButton, Row } from "./ui.tsx";

function Bindings({ report }: { report: BindingReport }) {
  return (
    <>
      <p>
        {report.effective
          ? "Effective bindings, including inherited credentials."
          : "Global bindings shared across sandboxes."}{" "}
        Values are never displayed.
      </p>
      {!report.secrets.length && <p>No bindings in this scope.</p>}
      {report.secrets.map((secret) => (
        <section key={secret.logicalName}>
          <h2>{secret.logicalName}</h2>
          <div className="panel">
            {secret.bindings.map((b, i) => (
              <Row
                key={i}
                title={<code>{b.targetHostPattern}</code>}
                description={[
                  b.headerName,
                  b.scheme,
                  b.githubOwner && "Owner " + b.githubOwner,
                  b.basicUsername,
                ]
                  .filter(Boolean)
                  .join(" · ")}
              >
                <span className="badge">{b.source || report.scope}</span>
              </Row>
            ))}
          </div>
        </section>
      ))}
    </>
  );
}

function Software({
  report,
  applied,
}: {
  report: SoftwareReport;
  applied: boolean;
}) {
  const count = report.tools.filter((t) => t.ready).length;
  const failed = report.tools.filter((t) => t.error).length;
  return (
    <>
      <p>
        {applied
          ? "Update finished."
          : count
            ? count +
              (count === 1
                ? " change ready to apply."
                : " changes ready to apply.")
            : "No changes ready to apply."}{" "}
        {failed > 0 &&
          (failed === 1
            ? "One tool needs attention."
            : `${failed} tools need attention.`)}
      </p>
      <div className="panel">
        {report.tools.map((tool, i) => (
          <div key={i} className="tool">
            <div className="line">
              <strong>{tool.name}</strong>
              <span
                className="badge"
                data-state={
                  tool.error
                    ? "Failed"
                    : tool.result
                      ? "Done"
                      : tool.ready
                        ? "Paused"
                        : ""
                }
              >
                {tool.error ? "Failed" : tool.result || tool.action}
              </span>
            </div>
            <div className="versions">
              <span>
                {applied ? "Before" : "Installed"}{" "}
                <code>{tool.installed || "—"}</code>
              </span>
              <span>
                Available <code>{tool.available || "—"}</code>
              </span>
            </div>
            <p>
              {[
                tool.source,
                tool.pin && tool.pin !== "none" && "Pin " + tool.pin,
                tool.busy && tool.busy !== "none" && "Activity " + tool.busy,
                tool.restart &&
                  tool.restart !== "none" &&
                  "Restart " + tool.restart,
              ]
                .filter(Boolean)
                .join(" · ")}
            </p>
            {tool.error && <p role="alert">{tool.error}</p>}
          </div>
        ))}
      </div>
    </>
  );
}

function Logs({ text, live }: { text: string; live: boolean }) {
  const [query, filter] = useState("");
  const [paused, pause] = useState<string>();
  const [denied, onlyDenied] = useState(false);
  const log = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  // Match the verdict field of the ASB gateway's Squid access format.
  const blocked = /^\s*\S+\s+\S+\s+(TCP_DENIED\/|NONE_NONE\/[45])/;
  const lines = (paused ?? text)
    .split(/\r?\n/)
    .slice(-1500)
    .filter(
      (line) =>
        line &&
        (!denied || blocked.test(line)) &&
        line.toLowerCase().includes(query.toLowerCase()),
    );
  useEffect(() => {
    if (follow.current && paused === undefined)
      log.current!.scrollTop = log.current!.scrollHeight;
  }, [text, paused, query, denied]);
  return (
    <>
      <div className="actions">
        <input
          type="search"
          className="grow"
          aria-label="Filter logs"
          placeholder="Filter by host, method or status"
          value={query}
          onChange={(e) => filter(e.target.value)}
        />
        <button aria-pressed={denied} onClick={() => onlyDenied(!denied)}>
          Denied only
        </button>
        <button onClick={() => pause(paused === undefined ? text : undefined)}>
          {paused === undefined ? "Pause" : "Resume"}
        </button>
        <CopyButton value={lines.join("\n")} />
      </div>
      <div
        className="log-stream"
        ref={log}
        onScroll={(e) => {
          const el = e.currentTarget;
          follow.current =
            el.scrollHeight - el.scrollTop - el.clientHeight < 24;
        }}
      >
        <div className="traffic traffic-head">
          <span>Time</span>
          <span>Result</span>
          <span>Method</span>
          <span>Destination</span>
          <span>Size</span>
          <span>Client</span>
        </div>
        {lines.length
          ? lines.map((line, i) => {
              const [ts, ip, code, bytes, method, destination] = line
                .trim()
                .split(/\s+/);
              if (
                !destination ||
                !/^\d+(\.\d+)?$/.test(ts) ||
                !code.includes("/")
              )
                return (
                  <div className="log-note" key={i}>
                    {line}
                  </div>
                );
              return (
                <div className="traffic" key={i} title={line}>
                  <time>
                    {new Date(Number(ts) * 1000).toLocaleTimeString()}
                  </time>
                  <span
                    data-state={
                      blocked.test(line)
                        ? "Failed"
                        : /\/[23]\d\d$/.test(code)
                          ? "Done"
                          : ""
                    }
                  >
                    {code}
                  </span>
                  <span>{method}</span>
                  <strong>{destination}</strong>
                  <span>{bytes} B</span>
                  <span>{ip}</span>
                </div>
              );
            })
          : text
            ? "No matching entries."
            : "Waiting for gateway traffic…"}
      </div>
      <div className="line">
        <p>
          {paused !== undefined
            ? "Paused"
            : live
              ? "Streaming"
              : "Disconnected"}{" "}
          · {lines.length} visible lines
        </p>
        <button
          className="ghost"
          onClick={() => {
            pause(undefined);
            follow.current = true;
            log.current!.scrollTop = log.current!.scrollHeight;
          }}
        >
          <ArrowDown />
          Latest
        </button>
      </div>
    </>
  );
}

function Details({ text, kind }: { text: string; kind: Action["kind"] }) {
  if (kind === "ssh" || kind === "gatewaySSH") {
    const lines = text.split(/\r?\n/);
    const command = lines.findIndex((line) => line.startsWith("ssh "));
    const parts =
      command > 0
        ? [
            lines.slice(0, command).join("\n").trim(),
            lines.slice(command).join("\n"),
          ]
        : [text];
    return parts.map((part, i) => (
      <div key={i}>
        <div className="line">
          <h2>
            {i === parts.length - 1 ? "SSH command" : "SSH configuration"}
          </h2>
          <CopyButton value={part} />
        </div>
        <pre>{part}</pre>
      </div>
    ));
  }
  if (kind === "status" || kind === "authStatus")
    return (
      <div className="panel">
        {text
          .split(/\r?\n/)
          .filter(Boolean)
          .map((line, i) => {
            const mark = line.match(/^\s*\[(ok|FAIL)\]\s*/);
            const fields = line.match(/^([^:]+): (.+)$/);
            return (
              <Row
                key={i}
                title={fields ? fields[1] : line.slice(mark?.[0].length ?? 0)}
                description={fields?.[2]}
              >
                {mark &&
                  (mark[1] === "ok" ? (
                    <CheckCircle2 data-state="Done" aria-label="Passed" />
                  ) : (
                    <CircleAlert data-state="Failed" aria-label="Failed" />
                  ))}
              </Row>
            );
          })}
      </div>
    );
  return <pre>{text}</pre>;
}

export function Report({
  label,
  action,
  close,
}: {
  label: string;
  action: Action;
  close: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [result, setResult] = useState<Result>();
  const [error, setError] = useState("");
  const [stream, setStream] = useState("");
  const [loading, setLoading] = useState(true);
  const [applied, setApplied] = useState(false);
  const logs = action.kind === "gatewayLogs";
  const applying = loading && applied;
  async function load(request: Action) {
    setLoading(true);
    setError("");
    setStream("");
    setApplied(request.kind === "applyUpdates");
    if (request.kind !== "applyUpdates") setResult(undefined);
    try {
      setResult(
        await api.perform(request, (chunk) =>
          setStream((previous) => (previous + chunk).slice(-262144)),
        ),
      );
    } catch (error) {
      setError(errorMessage(error));
    } finally {
      setLoading(false);
    }
  }
  useEffect(() => {
    dialog.current!.showModal();
    void load(action);
  }, []);
  function dismiss() {
    if (applying) return;
    if (loading) void api.cancelReport();
    close();
  }
  const plan =
    typeof result === "object" && "tools" in result ? result : undefined;
  const count = plan?.tools.filter((t) => t.ready).length ?? 0;
  const title =
    "id" in action && !label.endsWith(" · " + action.id)
      ? label + " · " + action.id
      : label;
  return (
    <dialog
      className={logs ? "report wide" : "report"}
      ref={dialog}
      onCancel={(e) => {
        e.preventDefault();
        dismiss();
      }}
      aria-labelledby="report-title"
    >
      <div className="line">
        <h2 id="report-title">{title}</h2>
        <div className="actions">
          {typeof result === "string" && !logs && <CopyButton value={result} />}
          <IconButton label="Close" disabled={applying} onClick={dismiss}>
            <X />
          </IconButton>
        </div>
      </div>
      <div className="report-body">
        {logs ? (
          <Logs
            text={stream || (typeof result === "string" ? result : "")}
            live={loading}
          />
        ) : loading ? (
          <div className="actions">
            <LoaderCircle className="spin" />
            {applying ? "Applying reviewed updates…" : "Checking…"}
          </div>
        ) : (
          !error &&
          result !== undefined &&
          (typeof result === "string" ? (
            <Details text={result || "No results."} kind={action.kind} />
          ) : "tools" in result ? (
            <Software report={result} applied={applied} />
          ) : (
            <Bindings report={result} />
          ))
        )}
        {error && <p role="alert">{error}</p>}
      </div>
      {!loading && (
        <footer>
          <button onClick={() => void load(action)}>
            {logs
              ? "Reconnect"
              : action.kind === "checkUpdates"
                ? "Check again"
                : "Refresh"}
          </button>
          {action.kind === "checkUpdates" && plan && !applied && count > 0 && (
            <button
              className="primary"
              onClick={() =>
                void load({
                  kind: "applyUpdates",
                  id: action.id,
                  plan: plan.plan,
                })
              }
            >
              Apply {count} {count === 1 ? "change" : "changes"}
            </button>
          )}
          <button onClick={dismiss}>Done</button>
        </footer>
      )}
    </dialog>
  );
}
