import { useState } from "react";
import type { Node } from "jsonc-parser";
import { ChevronRight, Plus, Trash2 } from "lucide-react";
import { changeChild, replaceToken } from "./config-json.ts";

type Props = {
  node: Node;
  text: string;
  update: (next: string) => void;
  readonly: boolean;
};
const initial: Record<string, unknown> = {
  Text: "",
  Number: 0,
  Boolean: false,
  List: [],
  Object: {},
};

function AddField({ node, text, update, parent }: Props & { parent?: string }) {
  const [adding, setAdding] = useState(false);
  const [kind, choose] = useState("Text");
  const [key, setKey] = useState("");
  const array = node.type === "array";
  const children = node.children || [];
  if (!adding)
    return (
      <button className="link" onClick={() => setAdding(true)}>
        <Plus />
        {array ? "Add item" : "Add field"}
        {parent && " to " + parent}
      </button>
    );
  const invalid =
    !array &&
    (!key.trim() || children.some((c) => c.children![0].value === key.trim()));
  return (
    <div className="actions add-field">
      {!array && (
        <input
          aria-label="Field name"
          placeholder="New field name"
          value={key}
          onChange={(e) => setKey(e.target.value)}
        />
      )}
      <select
        aria-label="Value type"
        value={kind}
        onChange={(e) => choose(e.target.value)}
      >
        {Object.keys(initial).map((k) => (
          <option key={k}>{k}</option>
        ))}
      </select>
      <button
        disabled={invalid}
        onClick={() => {
          update(
            changeChild(
              text,
              node,
              array ? children.length : key.trim(),
              initial[kind],
            ),
          );
          setAdding(false);
          setKey("");
        }}
      >
        Add
      </button>
      <button className="ghost" onClick={() => setAdding(false)}>
        Cancel
      </button>
    </div>
  );
}

function Value({
  node,
  text,
  update,
  readonly,
  label,
}: Props & { label: string }) {
  const replace = (token: string) => update(replaceToken(text, node, token));
  const attrs = { "aria-label": label, disabled: readonly };
  if (node.type === "boolean")
    return (
      <label className="config-bool">
        <input
          {...attrs}
          type="checkbox"
          checked={node.value}
          onChange={(e) => replace(String(e.target.checked))}
        />
        {node.value ? "Enabled" : "Disabled"}
      </label>
    );
  if (node.type === "number")
    return (
      <input
        {...attrs}
        inputMode="decimal"
        value={text.slice(node.offset, node.offset + node.length)}
        onFocus={(e) => e.target.select()}
        onChange={(e) => {
          if (/^-?(0|[1-9]\d*)(\.\d+)?([Ee][+-]?\d+)?$/.test(e.target.value))
            replace(e.target.value);
        }}
      />
    );
  if (node.type === "null") return <code>null</code>;
  const input = {
    ...attrs,
    value: String(node.value),
    onChange: (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) =>
      replace(JSON.stringify(e.target.value)),
  };
  if (label === "distro" && ["ubuntu", "kali"].includes(node.value))
    return (
      <select
        {...attrs}
        value={node.value}
        onChange={(e) => replace(JSON.stringify(e.target.value))}
      >
        <option>ubuntu</option>
        <option>kali</option>
      </select>
    );
  if (
    node.value.includes("\n") ||
    ["install", "health", "run", "serve", "postStart"].includes(label)
  )
    return <textarea {...input} rows={3} spellCheck={false} />;
  return <input {...input} spellCheck={false} />;
}

export function Fields(props: Props & { depth?: number; parent?: string }) {
  const { text, node, readonly, update, depth = 0 } = props;
  const [remove, confirm] = useState<number | string>();
  if (node.type !== "object" && node.type !== "array")
    return <Value {...props} label="Value" />;
  const list = node.type === "array";
  return (
    <div className="config-fields">
      {node.children?.map((item, index) => {
        const key: string | number = list ? index : item.children![0].value;
        const value = list ? item : item.children![1];
        const label = list ? "Item " + (index + 1) : String(key);
        const nested = value.type === "object" || value.type === "array";
        const count = value.children?.length ?? 0;
        const unit = value.type === "array" ? "item" : "field";
        const controls = readonly ? null : remove === key ? (
          <div className="actions">
            <button
              className="danger"
              onClick={() => {
                update(changeChild(text, node, key, undefined));
                confirm(undefined);
              }}
            >
              Remove {nested ? "group" : "value"}
            </button>
            <button onClick={() => confirm(undefined)}>Cancel</button>
          </div>
        ) : (
          <button
            className="icon"
            title={"Remove " + label}
            aria-label={"Remove " + label}
            onClick={() => confirm(key)}
          >
            <Trash2 />
          </button>
        );
        return (
          <div key={key} className={"config-field" + (nested ? " group" : "")}>
            {nested ? (
              <details open={depth === 0}>
                <summary>
                  <ChevronRight />
                  {label}
                  <span className="badge">
                    {count} {unit}
                    {count === 1 ? "" : "s"}
                  </span>
                </summary>
                <Fields
                  {...props}
                  parent={label}
                  node={value}
                  depth={depth + 1}
                />
              </details>
            ) : (
              <>
                {!list && <code>{label}</code>}
                <div className="grow">
                  <Value {...props} node={value} label={label} />
                </div>
              </>
            )}
            {controls}
          </div>
        );
      })}
      {!readonly && <AddField {...props} />}
    </div>
  );
}
