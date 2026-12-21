import { useEffect, useRef, useState } from "react";
import { api, errorMessage, Row, Section, type Controls } from "./ui.tsx";

export const providers = [
  ["claude", "Claude"],
  ["codex", "Codex"],
] as const;
const dateTime = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "short",
});

// Expiry lines belong to the preceding provider. Renewal is shared.
function parseStatus(text: string) {
  const details: Record<string, string[]> = {};
  const connected = new Set<string>();
  const renewal: string[] = [];
  const now = Date.now();
  let current: string | undefined;
  let accessExpired = false;
  let loginExpired = false;
  const lines = text.trim().split(/\r?\n/);
  for (const [index, line] of lines.entries()) {
    // The CLI prints joined worker errors as one final multiline field.
    if (line.startsWith("Renewal: ")) {
      renewal.push(...lines.slice(index));
      break;
    }
    const header = line.match(/^(Claude|Codex) OAuth: (.+)$/);
    if (header) {
      current = header[1];
      accessExpired = loginExpired = false;
      if (header[2] === "configured") connected.add(current);
      details[current] = [
        header[2] === "configured"
          ? "Configured"
          : header[2].startsWith("not configured")
            ? "Not configured"
            : header[2],
      ];
      continue;
    }
    const expiry = line.match(/^(Access expires|Login ends): (.+)$/);
    if (expiry && current) {
      const date = new Date(expiry[2]);
      // Expired access can renew unless the login has also ended.
      if (expiry[1] === "Access expires") accessExpired = date.getTime() <= now;
      else loginExpired = date.getTime() <= now;
      if (accessExpired && loginExpired) connected.delete(current);
      details[current].push(
        isNaN(date.getTime()) ? line : expiry[1] + " " + dateTime.format(date),
      );
    } else if (/^(Gateway renewal|Worker build): /.test(line)) {
      renewal.push(line.replace(/^Gateway renewal: /, ""));
    }
  }
  if (!details.Claude || !details.Codex)
    throw Error("Unexpected sign-in status from asb.");
  return { details, renewal, connected };
}

export function useHostSignIn(busy: boolean, deferReads = busy) {
  const pending = useRef(new Map<string, number>());
  const [status, setStatus] = useState<ReturnType<typeof parseStatus>>();
  const [error, setError] = useState("");
  const [revision, refresh] = useState(0);
  useEffect(() => {
    if (deferReads) return;
    let stale = false;
    let timer: number | undefined;
    const check = () => refresh((n) => n + 1);
    setError("");
    api
      .perform({ kind: "authStatus" }, () => {})
      .then((result) => {
        if (stale) return;
        if (typeof result !== "string")
          throw Error("Unexpected sign-in status from asb.");
        const next = parseStatus(result);
        setStatus(next);
        // The terminal can return before browser authorization finishes.
        for (const [name, until] of pending.current) {
          if (next.connected.has(name) || Date.now() >= until)
            pending.current.delete(name);
        }
        if (pending.current.size) timer = window.setTimeout(check, 2000);
      })
      .catch((e) => {
        if (stale) return;
        setStatus(undefined);
        setError(errorMessage(e));
      });
    return () => {
      stale = true;
      window.clearTimeout(timer);
    };
  }, [deferReads, revision]);
  // Ignore focus during a local push without triggering a status read when it ends.
  useEffect(() => {
    if (busy) return;
    const onFocus = () => refresh((n) => n + 1);
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [busy]);

  return {
    status,
    error,
    retry: () => refresh((n) => n + 1),
    watchLogin: (name: string) => {
      pending.current.set(name, Date.now() + 120_000);
      refresh((n) => n + 1);
    },
  };
}

export function HostSignIn({
  busy,
  deferReads,
  run,
  prompt,
}: Pick<Controls, "busy" | "run" | "prompt"> & { deferReads: boolean }) {
  const { status, error, retry } = useHostSignIn(busy, deferReads);

  return (
    <Section title="Host sign-in">
      {providers.map(([provider, name]) => (
        <Row
          key={provider}
          title={name}
          description={
            status?.details[name].join(" · ") ??
            (error ? undefined : "Checking…")
          }
        >
          <button
            disabled={busy}
            onClick={() =>
              run("Sign in · " + provider, { kind: "login", provider })
            }
          >
            Sign in ↗
          </button>
          <button
            disabled={busy}
            onClick={() =>
              prompt({
                title: "Sign out of " + provider + "?",
                description:
                  "Remove the host login and gateway access tokens for this provider.",
                danger: true,
                submit: "Sign out",
                action: () => ({ kind: "logout", provider }),
              })
            }
          >
            Sign out
          </button>
        </Row>
      ))}
      {status?.renewal.length ? (
        <Row title="Gateway renewal" description={status.renewal.join(" · ")} />
      ) : null}
      {error && (
        <div className="row" role="alert">
          <span className="grow">{error}</span>
          <button disabled={busy} onClick={retry}>
            Retry
          </button>
        </div>
      )}
    </Section>
  );
}
