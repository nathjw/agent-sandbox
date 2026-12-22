import type { AuthStatus } from "./service.ts";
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

function signInView(status: AuthStatus) {
  const details: Record<string, string[]> = {};
  const connected = new Set<string>();
  const renewal: string[] = [];
  const now = Date.now();
  for (const [id, name] of providers) {
    const provider = status.providers.find((p) => p.provider === id);
    if (!provider) throw Error("Unexpected sign-in status from asb.");
    details[name] = [provider.configured ? "Configured" : "Not configured"];
    const access = provider.accessExpires && new Date(provider.accessExpires);
    const login = provider.loginEnds && new Date(provider.loginEnds);
    if (access) details[name].push("Access expires " + dateTime.format(access));
    if (login) details[name].push("Login ends " + dateTime.format(login));
    if (
      provider.configured &&
      !(access && login && access.getTime() <= now && login.getTime() <= now)
    )
      connected.add(name);
  }
  const worker = status.renewal;
  if (worker) {
    renewal.push(
      worker.running
        ? (worker.stopping
            ? "finishing its current cycle before an upgrade"
            : "running") +
            " (PID " +
            worker.pid +
            ")"
        : "stopped (run asb auth ensure-renewal)",
    );
    if (worker.running && worker.build)
      renewal.push("Worker build: " + worker.build);
    if (worker.error) renewal.push("Renewal: " + worker.error);
  }
  return { details, connected, renewal };
}

export function useHostSignIn(busy: boolean, deferReads = busy) {
  const pending = useRef(new Map<string, number>());
  const [status, setStatus] = useState<ReturnType<typeof signInView>>();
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
        if (!("providers" in result))
          throw Error("Unexpected sign-in status from asb.");
        const next = signInView(result);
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
