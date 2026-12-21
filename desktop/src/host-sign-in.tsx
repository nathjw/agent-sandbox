import { useEffect, useState } from "react";
import { api, errorMessage, Row, Section, type Controls } from "./ui.tsx";

const providers = [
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
  const renewal: string[] = [];
  let current: string[] | undefined;
  const lines = text.trim().split(/\r?\n/);
  for (const [index, line] of lines.entries()) {
    // The CLI prints joined worker errors as one final multiline field.
    if (line.startsWith("Renewal: ")) {
      renewal.push(...lines.slice(index));
      break;
    }
    const header = line.match(/^(Claude|Codex) OAuth: (.+)$/);
    if (header) {
      current = details[header[1]] = [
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
      current.push(
        isNaN(date.getTime()) ? line : expiry[1] + " " + dateTime.format(date),
      );
    } else if (/^(Gateway renewal|Worker build): /.test(line)) {
      renewal.push(line.replace(/^Gateway renewal: /, ""));
    }
  }
  if (!details.Claude || !details.Codex)
    throw Error("Unexpected sign-in status from asb.");
  return { details, renewal };
}

export function HostSignIn({
  busy,
  run,
  prompt,
}: Pick<Controls, "busy" | "run" | "prompt">) {
  const [status, setStatus] = useState<ReturnType<typeof parseStatus>>();
  const [error, setError] = useState("");
  const [revision, refresh] = useState(0);
  useEffect(() => {
    if (busy) return;
    let stale = false;
    setError("");
    api
      .perform({ kind: "authStatus" }, () => {})
      .then((result) => {
        if (stale) return;
        if (typeof result !== "string")
          throw Error("Unexpected sign-in status from asb.");
        setStatus(parseStatus(result));
      })
      .catch((e) => {
        if (stale) return;
        setStatus(undefined);
        setError(errorMessage(e));
      });
    // The terminal can return before browser authorization finishes.
    const onFocus = () => refresh((n) => n + 1);
    window.addEventListener("focus", onFocus);
    return () => {
      stale = true;
      window.removeEventListener("focus", onFocus);
    };
  }, [busy, revision]);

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
          <button disabled={busy} onClick={() => refresh((n) => n + 1)}>
            Retry
          </button>
        </div>
      )}
    </Section>
  );
}
