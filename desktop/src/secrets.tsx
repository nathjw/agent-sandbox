import { useEffect, useRef, useState } from "react";
import { KeyRound, Plus, Upload, X } from "lucide-react";
import { HostSignIn } from "./host-sign-in.tsx";
import { api, errorMessage, IconButton, type Controls } from "./ui.tsx";
import type { BindingReport, SecretBridge, SecretTarget } from "./service.ts";

declare global {
  interface Window {
    secrets: SecretBridge;
  }
}
type Secret = BindingReport["secrets"][number];
type Binding = Secret["bindings"][number];
function destination(binding: Binding) {
  return (
    binding.targetHostPattern +
    (binding.targetPort ? ":" + binding.targetPort : "")
  );
}
function local(secret: Secret) {
  return secret.bindings.some((b) => b.source === "sandbox");
}
function Editor({
  scope,
  existing,
  selected,
  close,
  saved,
}: {
  scope: string;
  existing: Secret[];
  selected?: Secret;
  close: () => void;
  saved: () => void;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const current =
    selected?.bindings.find((b) => b.source === "sandbox") ??
    selected?.bindings[0];
  const logical = selected?.logicalName;
  const [kind, setKind] = useState(
    !selected ||
      current?.githubOwner ||
      (logical === "github-token" &&
        selected.bindings.filter((b) => b.source === current?.source).length >
          1)
      ? "gh"
      : logical === "anthropic-auth-token" &&
          current?.targetHostPattern === "api.anthropic.com" &&
          !current.targetPort &&
          current.headerName === "Authorization" &&
          current.scheme === "bearer"
        ? "claude"
        : "custom",
  );
  const [scheme, setScheme] = useState(current?.scheme || "bearer");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    ref.current!.showModal();
  }, []);
  const title = !selected
    ? "Add secret"
    : scope !== "global" && !local(selected)
      ? "Override secret"
      : "Replace secret";
  return (
    <dialog
      ref={ref}
      aria-label={title}
      onCancel={(e) => {
        e.preventDefault();
        if (!pending) close();
      }}
    >
      <form
        autoComplete="off"
        onSubmit={async (e) => {
          e.preventDefault();
          if (pending) return;
          const form = e.currentTarget;
          const fields = new FormData(form);
          const get = (name: string) => String(fields.get(name) || "").trim();
          const owner = get("owner").toLowerCase();
          const name =
            kind === "gh"
              ? "github-token" + (owner ? "-" + owner : "")
              : kind === "claude"
                ? "anthropic-auth-token"
                : get("name");
          if (
            !selected &&
            existing.some(
              (s) => s.logicalName.toLowerCase() === name.toLowerCase(),
            )
          )
            return setError(
              "This name already exists. Use Replace or Override on its row.",
            );
          if (selected && logical !== name)
            return setError("The name must match the selected secret.");
          if (
            kind === "custom" &&
            !selected &&
            /^(?:__|github-token(?:-|$)|anthropic-auth-token$)/i.test(name)
          )
            return setError(
              "Choose a name outside the reserved and preset names.",
            );
          if (kind === "custom") {
            if (!/^(?!-|\.{1,2}$)[\w.-]+$/.test(name))
              return setError(
                "Use letters, numbers, underscores, dots or hyphens for the name.",
              );
            const host = get("host");
            if (
              !/^[a-zA-Z0-9][a-zA-Z0-9.-]*(:[0-9]{1,5})?$/.test(host) ||
              (host.includes(":") &&
                !(+host.split(":")[1] >= 1 && +host.split(":")[1] <= 65535))
            )
              return setError(
                "Enter an exact hostname with an optional port from 1 to 65535.",
              );
            if (!/^[A-Za-z0-9._-]+$/.test(get("header")))
              return setError("Enter a valid HTTP header name.");
          }
          const binding: SecretTarget["binding"] =
            kind === "custom"
              ? {
                  name,
                  host: get("host"),
                  header: get("header"),
                  scheme: scheme as "basic" | "bearer" | "raw" | "token",
                  username: get("username") || undefined,
                }
              : { preset: owner ? "gh:" + owner : kind };
          const input = form.elements.namedItem(
            "secret-value",
          ) as HTMLInputElement;
          const value = input.value;
          input.value = "";
          setPending(true);
          setError("");
          try {
            await window.secrets.store({ scope, binding }, value);
            saved();
          } catch (err) {
            setError(errorMessage(err));
            setPending(false);
          }
        }}
      >
        <div className="line">
          <h2>
            {title} · {scope}
          </h2>
          <IconButton label="Close" disabled={pending} onClick={close}>
            <X />
          </IconButton>
        </div>
        <p>
          {scope === "global"
            ? "Shared across sandboxes unless overridden."
            : "Only affects " + scope + ". Global secrets stay unchanged."}{" "}
          Push after saving or wait for the next agent run.
        </p>
        <label>
          Type
          <select
            disabled={!!selected || pending}
            value={kind}
            onChange={(e) => setKind(e.target.value)}
          >
            <option value="gh">GitHub token</option>
            <option value="claude">Claude token</option>
            <option value="custom">Custom HTTP header</option>
          </select>
        </label>
        {kind === "gh" && (
          <label>
            GitHub owner (optional)
            <input
              name="owner"
              defaultValue={current?.githubOwner}
              readOnly={!!selected}
              maxLength={39}
              pattern="[a-zA-Z0-9]([a-zA-Z0-9\\-]*[a-zA-Z0-9])?"
              placeholder="Account or organisation"
            />
          </label>
        )}
        {kind === "custom" && (
          <>
            <label>
              Secret name
              <input
                name="name"
                defaultValue={logical}
                required
                readOnly={!!selected}
                placeholder="registry-token"
              />
            </label>
            <label>
              Exact host and optional port
              <input
                name="host"
                defaultValue={current && destination(current)}
                required
                placeholder="registry.example.com:443"
              />
            </label>
            <div className="grid">
              <label>
                Header
                <input
                  name="header"
                  defaultValue={current?.headerName || "Authorization"}
                  required
                />
              </label>
              <label>
                Scheme
                <select
                  value={scheme}
                  onChange={(e) => setScheme(e.target.value)}
                >
                  <option value="bearer">Bearer</option>
                  <option value="basic">Basic</option>
                  <option value="token">Token</option>
                  <option value="raw">Raw value</option>
                </select>
              </label>
            </div>
            {scheme === "basic" && (
              <label>
                Username
                <input
                  name="username"
                  required
                  defaultValue={current?.basicUsername}
                />
              </label>
            )}
          </>
        )}
        <label>
          Secret value
          <input
            id="secret-value"
            type="password"
            required
            autoComplete="new-password"
            disabled={pending}
          />
        </label>
        {error && <p role="alert">{error}</p>}
        <footer>
          <button type="button" disabled={pending} onClick={close}>
            Cancel
          </button>
          <button className="primary" disabled={pending}>
            {pending ? "Saving…" : selected ? title : "Save secret"}
          </button>
        </footer>
      </form>
    </dialog>
  );
}

export async function readBindings(scope: string, effective: boolean) {
  const result = await api.perform({ kind: "bindings", scope }, () => {});
  if (
    typeof result !== "object" ||
    !("secrets" in result) ||
    result.scope !== scope ||
    result.effective !== effective
  )
    throw Error("Unexpected binding scope.");
  return result;
}

export function Secrets({
  id,
  busy,
  pushingSecrets,
  prompt,
  run,
}: { id?: string; pushingSecrets: boolean } & Pick<
  Controls,
  "busy" | "prompt" | "run"
>) {
  const scope = id ?? "global";
  const [report, setReport] = useState<BindingReport>();
  const [error, setError] = useState("");
  const [revision, refresh] = useState(0);
  const [editor, edit] = useState<{ selected?: Secret }>();
  const [notice, setNotice] = useState("");
  const reserved = id === "global";
  // A push only changes the guests. Re-reading host metadata afterwards
  // can sync the config repository and overwrite the files just pushed.
  const deferReads = busy && !pushingSecrets;
  useEffect(() => {
    if (deferReads || reserved) return;
    let stale = false;
    setError("");
    setReport(undefined);
    readBindings(scope, !!id)
      .then((result) => {
        if (!stale) setReport(result);
      })
      .catch((e) => {
        if (!stale) setError(errorMessage(e));
      });
    return () => {
      stale = true;
    };
  }, [scope, revision, deferReads, reserved, id]);
  if (reserved) return <p>The CLI reserves global for shared credentials.</p>;
  return (
    <>
      {!id && (
        <>
          <div className="hero">
            <span className="glyph">
              <KeyRound />
            </span>
            <h1>Global secrets</h1>
          </div>
          <HostSignIn
            deferReads={deferReads}
            busy={busy}
            prompt={prompt}
            run={run}
          />
        </>
      )}
      <div className={id ? "line" : "line shared-secrets"}>
        <div className="grow">
          <h2>{id ? "Sandbox secrets" : "Shared secrets"}</h2>
          <p>
            {id
              ? "A local value overrides the global value for every binding with the same name."
              : "Shared by all sandboxes unless a sandbox overrides them."}
          </p>
        </div>
        <button
          className="primary"
          disabled={busy || !report}
          onClick={() => edit({})}
        >
          <Plus />
          Add secret
        </button>
      </div>
      <div className="line secret-hint">
        <p className="grow">
          Values stay hidden. Push saved secrets and local configuration now or
          wait for the next agent run. Profile restrictions apply.
        </p>
        <button
          disabled={busy}
          onClick={() => {
            setNotice("");
            run(id ? "Push secrets" : "Push secrets to all running sandboxes", {
              kind: "pushSecrets",
              scope,
            });
          }}
        >
          <Upload />
          {id ? "Push to sandbox" : "Push to all running sandboxes"}
        </button>
      </div>
      {notice && <p role="status">{notice}</p>}
      {error ? (
        <p role="alert">
          {error} <button onClick={() => refresh((x) => x + 1)}>Retry</button>
        </p>
      ) : !report ? (
        <p>Reading secrets…</p>
      ) : !report.secrets.length ? (
        <div className="panel row">No secrets in this scope.</div>
      ) : (
        report.secrets.map((secret) => {
          const own = !id || local(secret);
          const name = secret.logicalName;
          return (
            <section key={name} aria-label={name}>
              <div className="line">
                <div className="identity">
                  <h2>{name}</h2>
                  {id && (
                    <span className="badge">
                      {own ? "Sandbox" : "Inherited"}
                    </span>
                  )}
                </div>
                <div className="actions">
                  <button
                    disabled={busy}
                    onClick={() => edit({ selected: secret })}
                  >
                    {own ? "Replace" : "Override"}
                  </button>
                  {own && (
                    <button
                      className="danger"
                      disabled={busy}
                      onClick={() => {
                        setNotice("");
                        prompt({
                          title: "Remove " + name + " from " + scope + "?",
                          description: id
                            ? "Remove the local value and its bindings. Any matching global secret will apply again."
                            : "Remove this shared credential for every sandbox that inherits it.",
                          danger: true,
                          submit: "Remove secret",
                          action: () => ({ kind: "removeSecret", scope, name }),
                        });
                      }}
                    >
                      Remove
                    </button>
                  )}
                </div>
              </div>
              <div className="panel">
                {secret.bindings.map((b, i) => (
                  <div key={i} className="row secret-binding">
                    <code className="grow">{destination(b)}</code>
                    <span>
                      {[
                        b.headerName,
                        b.scheme,
                        b.basicUsername,
                        b.githubOwner && "Owner " + b.githubOwner,
                      ]
                        .filter(Boolean)
                        .join(" · ")}
                    </span>
                    {id && own && b.source === "global" && (
                      <span className="badge">Global binding</span>
                    )}
                  </div>
                ))}
              </div>
            </section>
          );
        })
      )}
      {editor && (
        <Editor
          scope={scope}
          existing={report?.secrets ?? []}
          selected={editor.selected}
          close={() => edit(undefined)}
          saved={() => {
            edit(undefined);
            setNotice("Secret saved in " + scope + ".");
            refresh((x) => x + 1);
          }}
        />
      )}
    </>
  );
}
