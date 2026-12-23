import {
  useId,
  useLayoutEffect,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  Check,
  ChevronDown,
  CircleAlert,
  Copy,
  FolderOpen,
  X,
} from "lucide-react";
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
export type ConfigLinks = {
  configLink: (path: string) => ReactNode;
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
export function CopyButton({
  value,
  label = "Copy",
}: {
  value: string;
  label?: string;
}) {
  const [status, setStatus] = useState<"Copied" | "Copy failed">();
  useEffect(() => {
    if (!status) return;
    const timeout = setTimeout(() => setStatus(undefined), 1400);
    return () => clearTimeout(timeout);
  }, [status]);
  return (
    <IconButton
      label={status ?? label}
      onClick={async () => {
        try {
          await api.copyText(value);
          setStatus("Copied");
        } catch {
          setStatus("Copy failed");
        }
      }}
    >
      {status === "Copied" ? <Check /> : status ? <CircleAlert /> : <Copy />}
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
  const id = useId();
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const [value, setValue] = useState(initial);
  // Only edits made while open filter this pass through the options.
  const [query, setQuery] = useState<string>();
  const previous = useRef(initial);
  const [index, highlight] = useState(-1);
  const open = query !== undefined && options.length > 0;
  const matches = options.filter((item) =>
    item.toLowerCase().includes((query ?? "").toLowerCase()),
  );
  function expand() {
    if (!options.length || open) return;
    previous.current = value;
    setQuery("");
    highlight(-1);
    input.current?.select();
  }
  function choose(item: string) {
    setValue(item);
    setQuery(undefined);
  }
  useLayoutEffect(() => {
    if (!open) return;
    const desired = Math.min(255, list.current!.scrollHeight + 2);
    const place = () => {
      const rect = input.current!.getBoundingClientRect();
      const below = window.innerHeight - rect.bottom;
      const above = below < desired + 12 && rect.top > below;
      Object.assign(list.current!.style, {
        left: rect.left + "px",
        width: rect.width + "px",
        maxHeight: Math.min(255, (above ? rect.top : below) - 12) + "px",
        top: above ? "auto" : rect.bottom + 4 + "px",
        bottom: above ? window.innerHeight - rect.top + 4 + "px" : "auto",
      });
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [open]);
  useLayoutEffect(() => {
    if (open && index >= 0)
      list.current?.children[index]?.scrollIntoView({ block: "nearest" });
  }, [index, open]);
  return (
    <div className="choice">
      <label htmlFor={id}>{label}</label>
      <div className="choice-input">
        <input
          id={id}
          ref={input}
          name={name}
          required
          pattern="[a-zA-Z0-9._\-]+"
          autoComplete="off"
          title="Letters, digits, dots, underscores and hyphens"
          value={value}
          placeholder={placeholder}
          role={options.length ? "combobox" : undefined}
          aria-expanded={options.length ? open : undefined}
          aria-controls={open ? id + "-list" : undefined}
          aria-autocomplete={options.length ? "list" : undefined}
          aria-activedescendant={
            open && index >= 0 ? id + "-" + index : undefined
          }
          onFocus={expand}
          onClick={expand}
          onBlur={() => setQuery(undefined)}
          onChange={(e) => {
            setValue(e.target.value);
            setQuery(e.target.value);
            highlight(-1);
          }}
          onKeyDown={(e) => {
            if (!options.length) return;
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              e.preventDefault();
              expand();
              if (matches.length)
                highlight(
                  e.key === "ArrowDown"
                    ? (index + 1) % matches.length
                    : index <= 0
                      ? matches.length - 1
                      : index - 1,
                );
            } else if (
              open &&
              e.key === "Enter" &&
              matches[index] !== undefined
            ) {
              e.preventDefault();
              choose(matches[index]);
            } else if (open && e.key === "Escape") {
              e.preventDefault();
              e.stopPropagation();
              choose(previous.current);
            }
          }}
        />
        {options.length > 0 && <ChevronDown aria-hidden />}
      </div>
      {open && (
        <div
          id={id + "-list"}
          className="choice-list"
          role="listbox"
          aria-label={label}
          ref={list}
          onMouseDown={(e) => e.preventDefault()}
        >
          {matches.map((item, i) => (
            <div
              key={item}
              id={id + "-" + i}
              role="option"
              aria-selected={item === value}
              data-highlight={index === i}
              onClick={() => choose(item)}
            >
              {item}
              {item === value && <Check />}
            </div>
          ))}
          {!matches.length && <p>No matching suggestions</p>}
        </div>
      )}
    </div>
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
