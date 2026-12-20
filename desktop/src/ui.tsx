import { useEffect, useRef, useState, type ReactNode } from "react";
import { Check, Copy, FolderOpen, X } from "lucide-react";
import type { Action, Catalog, Desktop } from "./service.ts";

declare global {
  interface Window {
    sandbox: Desktop;
  }
}
export const api = window.sandbox;
export type Prompt = {
  title: string;
  description?: string;
  content?: ReactNode;
  submit: string;
  danger?: boolean;
  action: (get: (key: string) => string) => Action;
};
export type Controls = {
  catalog: Catalog;
  run: (label: string, action: Action) => void;
  prompt: (options: Prompt) => void;
  busy: boolean;
};
export function errorMessage(error: unknown) {
  return String(error)
    .replace(/^.*Error invoking remote method '[^']+': /, "")
    .replace(/^Error: /, "");
}
export function IconButton({
  label,
  children,
  onClick,
  disabled = false,
}: {
  label: string;
  children: ReactNode;
  onClick: () => void;
  disabled?: boolean;
}) {
  return (
    <button
      className="icon"
      title={label}
      aria-label={label}
      onClick={onClick}
      type="button"
      disabled={disabled}
    >
      {children}
    </button>
  );
}
export function CopyButton({ value }: { value: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <IconButton
      label={copied ? "Copied" : "Copy"}
      onClick={async () => {
        await navigator.clipboard.writeText(value);
        setCopied(true);
        setTimeout(() => setCopied(false), 1400);
      }}
    >
      {copied ? <Check /> : <Copy />}
    </IconButton>
  );
}
export function Status({ state }: { state: string }) {
  return (
    <span className="status" data-state={state}>
      <i />
      {state}
    </span>
  );
}
export function Info({ rows }: { rows: [string, ReactNode][] }) {
  return (
    <dl>
      {rows.map(([key, value]) => (
        <div key={key}>
          <dt>{key}</dt>
          <dd>{value || "—"}</dd>
        </div>
      ))}
    </dl>
  );
}
export function Section({
  title,
  action,
  children,
}: {
  title: string;
  action?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section>
      <div className="line">
        <h2>{title}</h2>
        {action}
      </div>
      <div className="panel">{children}</div>
    </section>
  );
}
export function Row({
  title,
  description,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="row">
      <div className="grow">
        <strong>{title}</strong>
        {description && <p>{description}</p>}
      </div>
      <div className="actions">{children}</div>
    </div>
  );
}
export function Choice({
  label,
  name,
  options = [],
  initial = "",
  placeholder,
}: {
  label: string;
  name: string;
  options?: string[];
  initial?: string;
  placeholder?: string;
}) {
  return (
    <label>
      {label}
      <input
        name={name}
        required
        pattern="[a-zA-Z0-9._\-]+"
        title="Letters, digits, dots, underscores and hyphens"
        list={name + "-choices"}
        defaultValue={initial}
        placeholder={placeholder}
      />
      <datalist id={name + "-choices"}>
        {options.map((o) => (
          <option key={o} value={o} />
        ))}
      </datalist>
    </label>
  );
}
export function Folder({ repository = false }: { repository?: boolean }) {
  const [path, setPath] = useState("");
  return (
    <div>
      <label htmlFor="folder">
        {repository ? "Configuration repository" : "Project folder"}
      </label>
      <div className="actions">
        <input
          className="grow"
          id="folder"
          required
          name={repository ? "repository" : "directory"}
          value={path}
          onChange={(e) => setPath(e.target.value)}
          placeholder={
            repository
              ? "owner/repo, Git URL or local folder"
              : "Absolute path to your Git project"
          }
        />
        <IconButton
          label="Choose folder"
          onClick={async () => {
            const selected = await api.chooseDirectory();
            if (selected) setPath(selected);
          }}
        >
          <FolderOpen />
        </IconButton>
      </div>
      {repository && (
        <button
          type="button"
          className="link"
          onClick={() => setPath("nathjw/agent-sandbox-config-example")}
        >
          Use example repository
        </button>
      )}
    </div>
  );
}
export function Modal({
  spec,
  close,
  run,
}: {
  spec: Prompt;
  close: () => void;
  run: Controls["run"];
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    dialog.current!.showModal();
  }, []);
  return (
    <dialog ref={dialog} onCancel={close} aria-labelledby="modal-title">
      <form
        onSubmit={(event) => {
          event.preventDefault();
          const fields = new FormData(event.currentTarget);
          try {
            const action = spec.action((key) =>
              String(fields.get(key) ?? "").trim(),
            );
            run(spec.title, action);
            close();
          } catch (e) {
            setError(errorMessage(e));
          }
        }}
      >
        <div className="line">
          <h2 id="modal-title">{spec.title}</h2>
          <IconButton label="Close" onClick={close}>
            <X />
          </IconButton>
        </div>
        {spec.description && <p>{spec.description}</p>}
        {spec.content}
        {error && <p role="alert">{error}</p>}
        <footer>
          <button type="button" onClick={close}>
            Cancel
          </button>
          <button className={spec.danger ? "danger" : "primary"}>
            {spec.submit}
          </button>
        </footer>
      </form>
    </dialog>
  );
}
