import {
  type Ref,
  useImperativeHandle,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { structuredPatch } from "diff";
import {
  ArrowUpRight,
  Braces,
  CircleAlert,
  FileDiff,
  FileJson,
  GitBranch,
  ListTree,
  LoaderCircle,
  RefreshCw,
  Search,
  Undo2,
  X,
} from "lucide-react";
import { ConfigOverview, groups } from "./config-overview.tsx";
import { errorMessage, IconButton, type Controls } from "./ui.tsx";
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

function FilePath({ path }: { path: string }) {
  const split = path.lastIndexOf("/") + 1;
  return (
    <>
      <span className="config-folder">{path.slice(0, split)}</span>
      <wbr />
      {path.slice(split)}
    </>
  );
}

type Drafts = Record<string, string>;
type Props = Controls & {
  ref: Ref<(path: string) => void>;
  active: boolean;
  editing: boolean;
  edit: () => void;
  reload: () => void;
  lock: (value: boolean) => void;
  setRepositoryGuard: (message?: string) => void;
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

export function Configuration({
  ref,
  active,
  editing,
  edit,
  catalog,
  prompt,
  busy,
  reload,
  lock,
  setRepositoryGuard,
}: Props) {
  const api = window.configuration;
  const base = catalog.repository?.lastCommit;
  const inEditor = active && editing && !!catalog.repository;
  const [docs, setDocs] = useState<Documents>();
  const [drafts, setDrafts] = useState<Drafts>({});
  const [selection, select] = useState("");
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
  function openEditor(path?: string) {
    if (!dirty) setDocs(undefined);
    setError("");
    if (path) {
      select(path);
      filter(path.includes("/") ? "" : path);
    }
    edit();
  }
  useImperativeHandle(ref, () => openEditor);

  // Setup can name a file before a compatible profile is known.
  const paths = Object.keys(docs?.files ?? {});
  const byName = !selection.includes("/");
  const candidates = byName
    ? paths.filter((path) => {
        const parts = path.split("/");
        return (
          parts.length === 3 &&
          parts[0] === "profiles" &&
          parts[2] === selection
        );
      })
    : paths.filter((path) => path === selection);
  const file = candidates.length === 1 ? candidates[0] : "";
  const currentFile = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    currentFile.current?.scrollIntoView({ block: "nearest" });
  }, [inEditor, file]);

  // Only the editor and apply confirmation need the CLI's repository
  // identity. Plain Pull stays available even with a missing snapshot.
  const needsDocuments = inEditor || (active && review === "pull");
  useEffect(() => {
    if (!needsDocuments) {
      setReview(undefined);
      return;
    }
    if (dirty || phase) return;
    let stale = false;
    api
      .documents({})
      .then((next) => {
        if (stale) return;
        setDocs(next);
        select(
          (prev) =>
            prev ||
            Object.keys(next.files).find((path) =>
              path.endsWith("/profile.json"),
            ) ||
            Object.keys(next.files)[0] ||
            "",
        );
      })
      .catch((err) => {
        if (!stale) {
          setReview(undefined);
          setDocs(undefined);
          setError(errorMessage(err));
        }
      });
    return () => {
      stale = true;
    };
  }, [needsDocuments, api, base, revision, dirty, phase]);
  const pending =
    published && !published.merged && published.url?.includes("/pull/")
      ? published
      : undefined;
  const repositoryGuard = dirty
    ? "Review or discard edits in Configuration before changing the repository."
    : pending
      ? "A merge is pending. Check the merge or stop checking in Configuration."
      : undefined;
  useLayoutEffect(() => {
    setRepositoryGuard(repositoryGuard);
    return () => setRepositoryGuard(undefined);
  }, [repositoryGuard, setRepositoryGuard]);
  // Only apply the verified merge while this editor is open and idle.
  useEffect(() => {
    if (
      !pending ||
      !docs ||
      !inEditor ||
      busy ||
      dirty ||
      review ||
      phase ||
      error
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
  }, [inEditor, api, docs, pending, check, busy, dirty, review, phase, error]);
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
  const stopChecking = pending && (
    <button
      className="ghost"
      onClick={() => {
        setError("");
        setPublished(undefined);
      }}
    >
      Stop checking
    </button>
  );
  const dialog = review && docs && (
    <ReviewDialog
      close={() => setReview(undefined)}
      docs={docs}
      changes={drafts}
      kind={review}
      submit={submit}
    />
  );
  const feedback = (
    <>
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
    </>
  );
  const report = applied && (
    <div className="config-note panel row" role="status">
      <strong>Pulled main · {applied.commit.slice(0, 8)}</strong>
      {!applied.sandboxes.length && "No sandboxes to refresh."}
      {applied.sandboxes.map((s) => (
        <span
          key={s.id}
          data-state={s.status}
          className="badge"
          role={s.error ? "alert" : undefined}
        >
          {s.id} · {s.status}
          {s.error ? " · " + s.error : ""}
        </span>
      ))}
      <IconButton
        label="Dismiss refresh results"
        onClick={() => setApplied(undefined)}
      >
        <X />
      </IconButton>
    </div>
  );
  if (!inEditor)
    return (
      <>
        <ConfigOverview
          catalog={catalog}
          prompt={prompt}
          busy={busy || !!review}
          repositoryGuard={repositoryGuard}
          stopChecking={stopChecking}
          edit={() => openEditor()}
          onPull={() => {
            setApplied(undefined);
            setError("");
          }}
          pullAndApply={() => {
            setError("");
            setDocs(undefined);
            setReview("pull");
          }}
        >
          {review && !docs && (
            <p role="status">
              <LoaderCircle className="spin" /> Reading configuration…
            </p>
          )}
          {feedback}
          {report}
        </ConfigOverview>
        {dialog}
      </>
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
  const value = drafts[file] ?? docs.files[file] ?? "";
  const parsed = readJSON(value);
  const invalid = changed.find((path) => readJSON(drafts[path]).error);
  const matching =
    byName && query && query === selection
      ? candidates
      : paths.filter((path) =>
          path.toLowerCase().includes(query.toLowerCase().trim()),
        );
  return (
    <>
      <div className="hero config-hero">
        <span className="glyph">
          <FileJson />
        </span>
        <div className="grow">
          <h1>Edit configuration</h1>
          <p>
            <GitBranch />
            {docs.repository} · main @ {docs.base.slice(0, 8)}
          </p>
        </div>
        <div className="actions">
          {dirty ? (
            <button disabled={busy} onClick={() => setReview("discard")}>
              <Undo2 /> Discard all
            </button>
          ) : (
            <button
              disabled={busy || !!pending}
              onClick={() => setReview("pull")}
            >
              <RefreshCw /> Pull &amp; apply
            </button>
          )}
          {docs.mode !== "readonly" && (
            <button
              className="primary"
              disabled={!dirty || !!invalid || readonly}
              onClick={() => setReview("publish")}
            >
              <FileDiff /> Review changes{dirty ? " · " + changed.length : ""}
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
      {feedback}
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
              {stopChecking}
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
      {report}
      {invalid && (
        <div role="alert" className="config-note actions">
          <CircleAlert /> {readJSON(drafts[invalid]).error}
          <button
            className="link config-fix"
            onClick={() => {
              filter("");
              select(invalid);
              setRaw(true);
            }}
          >
            Fix {invalid}
          </button>
        </div>
      )}
      <div className="config-layout">
        <div className="config-files">
          <div className="search">
            <Search />
            <input
              type="search"
              aria-label="Filter configuration files"
              placeholder="Find a file…"
              value={query}
              onChange={(e) => filter(e.target.value)}
            />
          </div>
          {groups.map(([group, title, Icon]) => {
            const paths = matching.filter((p) => p.startsWith(group + "/"));
            return (
              paths.length > 0 && (
                <div key={group}>
                  <div className="caption">
                    <Icon />
                    <strong className="grow">{title}</strong>
                    <span>{paths.length}</span>
                  </div>
                  {paths.map((path) => (
                    <button
                      key={path}
                      ref={file === path ? currentFile : undefined}
                      title={path}
                      aria-current={file === path}
                      onClick={() => select(path)}
                    >
                      <FileJson />
                      <span className="grow">
                        <FilePath path={path.slice(group.length + 1)} />
                      </span>
                      {Object.hasOwn(drafts, path) && (
                        <i aria-label="Edited" title="Edited" />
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
              <strong className="grow">
                <FilePath path={file} />
              </strong>
              <div className="actions policy-tabs">
                <button
                  disabled={!parsed.node}
                  aria-pressed={!raw && !!parsed.node}
                  onClick={() => setRaw(false)}
                >
                  <ListTree /> Fields
                </button>
                <button
                  aria-pressed={raw || !parsed.node}
                  onClick={() => setRaw(true)}
                >
                  <Braces /> Raw JSON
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
        ) : candidates.length > 1 ? (
          <p>
            Choose a profile’s <code>{selection}</code> from the file list.
          </p>
        ) : selection ? (
          <p role="alert">
            <code>{selection}</code> is unavailable on main.
          </p>
        ) : (
          <p>No JSON files on main.</p>
        )}
      </div>
      {dialog}
    </>
  );
}
