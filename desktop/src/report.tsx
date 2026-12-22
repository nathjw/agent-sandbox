import { useEffect, useRef, useState } from "react";
import {
  ArrowDown,
  CheckCircle2,
  CircleAlert,
  LoaderCircle,
  X,
} from "lucide-react";
import type { Action, Result, SoftwareReport, LogEntry } from "./service.ts";
import {
  api,
  CopyButton,
  errorMessage,
  IconButton,
  Row,
  type Controls,
} from "./ui.tsx";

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

function Logs({ text, live }: { text: LogEntry[]; live: boolean }) {
  const [query, filter] = useState("");
  const [paused, pause] = useState<LogEntry[]>();
  const [denied, onlyDenied] = useState(false);
  const log = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  const lines = (paused ?? text).filter(
    ({ line, traffic }) =>
      (!denied || traffic?.denied) &&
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
        <CopyButton value={lines.map((entry) => entry.line).join("\n")} />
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
          ? lines.map(({ line, traffic }, i) => {
              if (!traffic)
                return (
                  <div className="log-note" key={i}>
                    {line}
                  </div>
                );
              const {
                timestamp: ts,
                client: ip,
                result: code,
                bytes,
                method,
                destination,
              } = traffic;
              return (
                <div className="traffic" key={i} title={line}>
                  <time>
                    {new Date(Number(ts) * 1000).toLocaleTimeString()}
                  </time>
                  <span
                    data-state={
                      traffic.denied ? "Failed" : traffic.success ? "Done" : ""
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
          : text.length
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

function reportText(result: Result) {
  if ("version" in result) return result.version;
  if ("output" in result) return result.output;
  if ("checks" in result)
    return [
      ...result.vms.map((vm) => [vm.role, vm.name, vm.state].join(" ")),
      ...result.checks.map(
        (c) =>
          (c.pass ? "[ok] " : "[FAIL] ") +
          c.name +
          (c.detail ? " (" + c.detail + ")" : ""),
      ),
      ...result.warnings,
    ].join("\n");
}
function Details({ result }: { result: Result }) {
  if ("command" in result)
    return [
      ["SSH configuration", result.configuration],
      ["SSH command", result.command],
    ].map(
      ([title, part]) =>
        part && (
          <div key={title}>
            <div className="line">
              <h2>{title}</h2>
              <CopyButton label={"Copy " + title} value={part} />
            </div>
            <pre>{part}</pre>
          </div>
        ),
    );
  if ("checks" in result)
    return (
      <div className="panel">
        {result.vms.map((vm) => (
          <Row
            key={vm.role}
            title={vm.role + " " + vm.name}
            description={vm.state}
          />
        ))}
        {!!result.checks.length && <h2>Gateway readiness</h2>}
        {result.checks.map((check) => (
          <Row key={check.name} title={check.name} description={check.detail}>
            {check.pass ? (
              <CheckCircle2 data-state="Done" aria-label="Passed" />
            ) : (
              <CircleAlert data-state="Failed" aria-label="Failed" />
            )}
          </Row>
        ))}
        {result.warnings.map((w, i) => (
          <p key={i}>{w}</p>
        ))}
      </div>
    );
  return <pre>{reportText(result) || "No results."}</pre>;
}

export function Report({
  label,
  action,
  close,
  run,
  busy,
}: {
  label: string;
  action: Action;
  close: () => void;
  run: Controls["run"];
  busy: boolean;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [result, setResult] = useState<Result>();
  const [error, setError] = useState("");
  const [stream, setStream] = useState<LogEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [applied, setApplied] = useState(false);
  const logs = action.kind === "gatewayLogs";
  const ssh = action.kind === "ssh" || action.kind === "gatewaySSH";
  const applying = loading && applied;
  async function load(request: Action) {
    setLoading(true);
    setError("");
    setStream([]);
    setApplied(request.kind === "applyUpdates");
    if (request.kind !== "applyUpdates") setResult(undefined);
    try {
      setResult(
        await api.perform(
          request,
          (chunk) =>
            typeof chunk !== "string" &&
            setStream((previous) => [...previous, chunk].slice(-1500)),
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
  const sshResult = result && "command" in result ? result : undefined;
  function connect() {
    if (busy || !sshResult) return;
    if (action.kind === "ssh")
      run("Connect · " + action.id, {
        kind: "shell",
        id: action.id,
        workspace: "default",
      });
    else if (action.kind === "gatewaySSH")
      run("Connect · " + action.id, { kind: "gatewayShell", id: action.id });
    close();
  }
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
          {result && reportText(result) && (
            <CopyButton value={reportText(result)!} />
          )}
          <IconButton label="Close" disabled={applying} onClick={dismiss}>
            <X />
          </IconButton>
        </div>
      </div>
      <div className="report-body">
        {logs ? (
          <Logs text={stream} live={loading} />
        ) : loading ? (
          <div className="actions">
            <LoaderCircle className="spin" />
            {applying ? "Applying reviewed updates…" : "Checking…"}
          </div>
        ) : (
          !error &&
          result !== undefined &&
          ("tools" in result ? (
            <Software report={result} applied={applied} />
          ) : (
            <Details result={result} />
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
          {ssh && sshResult && (
            <button className="primary" disabled={busy} onClick={connect}>
              Connect ↗
            </button>
          )}
          <button onClick={dismiss}>Done</button>
        </footer>
      )}
    </dialog>
  );
}
