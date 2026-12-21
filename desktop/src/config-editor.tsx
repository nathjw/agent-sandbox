import { useEffect, useRef, useState } from "react";
import { structuredPatch } from "diff";
import {
  ArrowUpRight,
  FileJson,
  GitBranch,
  LoaderCircle,
  Search,
  X,
} from "lucide-react";
import { errorMessage, IconButton } from "./ui.tsx";
import { readJSON } from "./config-json.ts";
import { Fields } from "./config-fields.tsx";
import type {
  Applied,
  ConfigurationBridge,
  Documents,
  Published,
} from "./service.ts";
declare global {
  interface Window {
    configuration: ConfigurationBridge;
  }
}

type Drafts = Record<string, string>;
type Props = {
  active: boolean;
  repository?: string;
  base?: string;
  busy: boolean;
  reload: () => void;
  lock: (value: boolean) => void;
};
type Review = "pull" | "publish" | "discard";
function ReviewDialog({
  close,
  docs,
  changes,
  kind,
  submit,
}: {
  close: () => void;
  docs: Documents;
  changes: Drafts;
  kind: Review;
  submit: (message: string, merge: boolean) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [message, setMessage] = useState("Update sandbox configuration");
  const github = docs.mode === "github";
  useEffect(() => {
    dialog.current!.showModal();
  }, []);
  return (
    <dialog
      ref={dialog}
      className="report wide"
      onCancel={close}
      aria-label="Configuration review"
    >
      <div className="line">
        <h2>
          {kind === "pull"
            ? "Pull and apply main?"
            : kind === "discard"
              ? "Discard all edits?"
              : "Review changes"}
        </h2>
        <IconButton label="Close" onClick={close}>
          <X />
        </IconButton>
      </div>
      <div className="report-body">
        <p>
          {docs.repository} · main @ {docs.base.slice(0, 9)}
        </p>
        {kind === "pull" ? (
          <p>
            Replace managed local files with the latest version of main and
            refresh each running sandbox. Stopped sandboxes stay stopped.
          </p>
        ) : kind === "discard" ? (
          <p>Your edits to {Object.keys(changes).length} files will be lost.</p>
        ) : (
          <>
            <label>
              Commit message
              <input
                value={message}
                maxLength={180}
                onChange={(e) => setMessage(e.target.value)}
              />
            </label>
            <p>
              {github
                ? "Open a pull request from a new branch, or also request an immediate merge. A successful merge pulls main and refreshes running sandboxes."
                : "Commit to local main, pull the updated configuration and refresh running sandboxes."}{" "}
              This replaces managed local copies.
            </p>
            {Object.entries(changes).map(([path, text]) => (
              <section key={path}>
                <h2>{path}</h2>
                <pre className="config-diff">
                  {structuredPatch(path, path, docs.files[path], text, "", "", {
                    context: 2,
                  }).hunks.map((h) => (
                    <div key={h.oldStart}>
                      <span>
                        @@ {h.oldStart} → {h.newStart} @@
                      </span>
                      {h.lines.map((line, i) => (
                        <div key={i} data-mark={line[0]}>
                          {line}
                        </div>
                      ))}
                    </div>
                  ))}
                </pre>
              </section>
            ))}
          </>
        )}
      </div>
      <footer>
        <button onClick={close}>Cancel</button>
        {kind === "publish" && github && (
          <button
            disabled={!message.trim()}
            onClick={() => submit(message, false)}
          >
            Open PR
          </button>
        )}
        <button
          className={kind === "discard" ? "danger" : "primary"}
          disabled={!message.trim()}
          onClick={() => submit(message, true)}
        >
          {kind === "pull"
            ? "Pull and apply"
            : kind === "discard"
              ? "Discard edits"
              : github
                ? "Commit and merge"
                : "Commit and apply"}
        </button>
      </footer>
    </dialog>
  );
}

export function ConfigEditor({
  active,
  repository,
  base,
  busy,
  reload,
  lock,
}: Props) {
  const api = window.configuration;
  const [docs, setDocs] = useState<Documents>();
  const [drafts, setDrafts] = useState<Drafts>({});
  const [file, select] = useState("");
  const [query, filter] = useState("");
  const [raw, setRaw] = useState(false);
  const [review, setReview] = useState<Review>();
  const [phase, setPhase] = useState("");
  const [error, setError] = useState("");
  const [published, setPublished] = useState<Published>();
  const [check, setCheck] = useState(0);
  const [checking, setChecking] = useState(false);
  const [applied, setApplied] = useState<Applied>();
  const [revision, refresh] = useState(0);
  const changed = Object.keys(drafts);
  const dirty = changed.length > 0;
  useEffect(() => {
    if (!active || !repository || dirty || phase) return;
    let stale = false;
    api
      .documents()
      .then((next) => {
        if (stale) return;
        setDocs(next);
        select((prev) =>
          Object.hasOwn(next.files, prev)
            ? prev
            : Object.keys(next.files).find((path) =>
                path.endsWith("/profile.json"),
              ) ||
              Object.keys(next.files)[0] ||
              "",
        );
      })
      .catch((err) => {
        if (!stale) {
          setDocs(undefined);
          setError(errorMessage(err));
        }
      });
    return () => {
      stale = true;
    };
  }, [active, api, repository, base, revision, dirty, phase]);
  const pending =
    published && !published.merged && published.url?.includes("/pull/")
      ? published
      : undefined;
  // Only apply the verified merge while this editor is open and idle.
  useEffect(() => {
    if (
      !pending ||
      !docs ||
      !active ||
      busy ||
      dirty ||
      review ||
      phase ||
      error ||
      !repository
    )
      return;
    let stale = false;
    let timer: ReturnType<typeof setTimeout>;
    async function follow(request: Published, source: string) {
      if (stale) return;
      setChecking(true);
      try {
        const status = await api.mergeStatus(request);
        if (stale) return;
        if (!status.merged) {
          timer = setTimeout(() => follow(request, source), 30000);
          return;
        }
        setPublished(status);
        lock(true);
        setPhase(
          "Pulling the verified merge and refreshing running sandboxes…",
        );
        try {
          const report = await api.apply({
            repository: source,
            base: status.commit,
          });
          setApplied(report);
          reload();
        } catch (err) {
          setError(errorMessage(err));
        } finally {
          lock(false);
          setPhase("");
        }
      } catch (err) {
        if (!stale) setError(errorMessage(err));
      } finally {
        if (!stale) setChecking(false);
      }
    }
    if (check) void follow(pending, docs.repository);
    else timer = setTimeout(() => follow(pending, docs.repository), 30000);
    return () => {
      stale = true;
      clearTimeout(timer);
      setChecking(false);
    };
  }, [
    active,
    api,
    repository,
    docs,
    pending,
    check,
    busy,
    dirty,
    review,
    phase,
    error,
  ]);
  const value = drafts[file] ?? docs?.files[file] ?? "";
  const parsed = readJSON(value);
  const invalid = changed.find((path) => readJSON(drafts[path]).error);
  const readonly = docs?.mode === "readonly" || !!phase || busy;
  function update(text: string) {
    if (readonly || !docs) return;
    const next = { ...drafts };
    if (text === docs.files[file]) delete next[file];
    else next[file] = text;
    setDrafts(next);
    setError("");
  }
  async function submit(message: string, merge: boolean) {
    setReview(undefined);
    if (!docs) return;
    if (review === "discard") {
      setDrafts({});
      return;
    }
    lock(true);
    setError("");
    setApplied(undefined);
    try {
      let commit = "";
      if (review === "publish") {
        setPhase(
          docs.mode === "github"
            ? "Creating branch and pull request…"
            : "Committing changes…",
        );
        const result = await api.publish({
          repository: docs.repository,
          base: docs.base,
          files: drafts,
          message,
          merge,
        });
        setCheck(0);
        setPublished(result);
        setDrafts({});
        if (!result.merged) return;
        commit = result.commit;
      }
      setPhase("Pulling main and refreshing running sandboxes…");
      const report = await api.apply({
        repository: docs.repository,
        base: commit,
      });
      setApplied(report);
      if (review === "pull") setPublished(undefined);
      reload();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setPhase("");
      lock(false);
    }
  }
  if (!active) return null;
  if (!repository)
    return (
      <div className="empty">
        <FileJson />
        <h1>Configuration</h1>
        <p>
          Connect a configuration repository in Host settings to view its files.
        </p>
      </div>
    );
  if (!docs)
    return error ? (
      <div className="error" role="alert">
        {error}
        <button
          onClick={() => {
            setError("");
            refresh((n) => n + 1);
          }}
        >
          Retry
        </button>
      </div>
    ) : (
      <div className="empty">
        <LoaderCircle className="spin" />
        Reading configuration and checking permissions…
      </div>
    );
  const matching = Object.keys(docs.files).filter((path) =>
    path.toLowerCase().includes(query.toLowerCase().trim()),
  );
  return (
    <>
      <div className="hero config-hero">
        <span className="glyph">
          <FileJson />
        </span>
        <div className="grow">
          <h1>Configuration</h1>
          <p>
            <GitBranch />
            {docs.repository} · main @ {docs.base.slice(0, 8)}
          </p>
        </div>
        <div className="actions">
          {dirty ? (
            <button disabled={busy} onClick={() => setReview("discard")}>
              Discard all
            </button>
          ) : (
            <button
              disabled={busy || !!pending}
              onClick={() => setReview("pull")}
            >
              Pull &amp; apply
            </button>
          )}
          {docs.mode !== "readonly" && (
            <button
              className="primary"
              disabled={!dirty || !!invalid || readonly}
              onClick={() => setReview("publish")}
            >
              Review changes{dirty ? " · " + changed.length : ""}
            </button>
          )}
        </div>
      </div>
      {docs.mode === "readonly" && (
        <div className="panel row config-note">
          <strong>Read only</strong>
          {docs.reason ||
            "A writable repository is required to edit configuration."}
        </div>
      )}
      {phase && (
        <p role="status" className="config-note">
          <LoaderCircle className="spin" /> {phase}
        </p>
      )}
      {error && (
        <div className="error config-note" role="alert">
          {error}
        </div>
      )}
      {published && !phase && (
        <div className="config-note panel row">
          <strong>
            {published.merged
              ? published.url
                ? "Merged"
                : "Committed"
              : "Branch pushed"}{" "}
            · {published.commit.slice(0, 8)}
          </strong>
          {pending ? (
            <>
              Merge manually on GitHub. While this page is open without edits,
              the desktop checks every 30 seconds and applies the verified
              merge.
              <button
                disabled={busy || dirty || checking}
                onClick={() => {
                  setError("");
                  setCheck((n) => n + 1);
                }}
              >
                {checking ? "Checking…" : "Check merge now"}
              </button>
              <button
                className="ghost"
                onClick={() => {
                  setError("");
                  setPublished(undefined);
                }}
              >
                Stop checking
              </button>
            </>
          ) : (
            published.note
          )}
          {published.url && (
            <button
              className="link"
              onClick={() =>
                api.open(published.url!).catch((e) => setError(errorMessage(e)))
              }
            >
              View on GitHub
              <ArrowUpRight />
            </button>
          )}
        </div>
      )}
      {applied && (
        <div className="config-note panel row">
          <strong>Pulled main · {applied.commit.slice(0, 8)}</strong>
          {!applied.sandboxes.length && "No sandboxes to refresh."}
          {applied.sandboxes.map((s) => (
            <span
              key={s.id}
              className="badge"
              role={s.error ? "alert" : undefined}
            >
              {s.id} · {s.status}
              {s.error ? " · " + s.error : ""}
            </span>
          ))}
        </div>
      )}
      {invalid && (
        <p role="alert" className="config-note">
          Fix {invalid} before committing. {readJSON(drafts[invalid]).error}
        </p>
      )}
      <div className="config-layout">
        <div className="config-files">
          <div className="search">
            <Search />
            <input
              type="search"
              aria-label="Filter configuration files"
              placeholder="Find file"
              value={query}
              onChange={(e) => filter(e.target.value)}
            />
          </div>
          {["profiles", "agents", "harnesses"].map((group) => {
            const paths = matching.filter((p) => p.startsWith(group + "/"));
            return (
              paths.length > 0 && (
                <div key={group}>
                  <div className="caption">
                    {group}
                    <span>{paths.length}</span>
                  </div>
                  {paths.map((path) => (
                    <button
                      key={path}
                      title={path}
                      aria-current={file === path}
                      onClick={() => select(path)}
                    >
                      {path.slice(group.length + 1)}
                      {Object.hasOwn(drafts, path) && (
                        <span aria-label="Edited">●</span>
                      )}
                    </button>
                  ))}
                </div>
              )
            );
          })}
          {!matching.length && <p>No matching JSON files</p>}
        </div>
        {file ? (
          <div className="panel config-document" key={file}>
            <div className="line config-toolbar">
              <strong>{file}</strong>
              <div className="actions policy-tabs">
                <button
                  disabled={!parsed.node}
                  aria-pressed={!raw && !!parsed.node}
                  onClick={() => setRaw(false)}
                >
                  Fields
                </button>
                <button
                  aria-pressed={raw || !parsed.node}
                  onClick={() => setRaw(true)}
                >
                  Raw JSON
                </button>
              </div>
            </div>
            {raw || !parsed.node ? (
              <textarea
                aria-label="Raw JSON"
                className="config-raw"
                spellCheck={false}
                readOnly={readonly}
                value={value}
                onChange={(e) => update(e.target.value)}
              />
            ) : (
              <Fields
                node={parsed.node}
                update={update}
                text={value}
                readonly={readonly}
              />
            )}
            {parsed.error && !invalid && <p role="alert">{parsed.error}</p>}
          </div>
        ) : (
          <p>No JSON files on main.</p>
        )}
      </div>
      {review && (
        <ReviewDialog
          close={() => setReview(undefined)}
          docs={docs}
          changes={drafts}
          kind={review}
          submit={submit}
        />
      )}
    </>
  );
}
