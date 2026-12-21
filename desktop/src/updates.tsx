import { useEffect, useRef, useState } from "react";
import type { Update } from "./update/controller.ts";
import { Row, Section } from "./ui.tsx";
export type { Update };
declare global {
  interface Window {
    updates?: {
      mounted(): Promise<Update>;
      subscribe(fn: (state: Update) => void): () => void;
      check(): Promise<void>;
      later(): Promise<void>;
      apply(tag: string): Promise<void>;
    };
  }
}
export function useUpdate() {
  const [state, setState] = useState<Update>();
  useEffect(() => {
    const bridge = window.updates;
    if (!bridge) return;
    const unsubscribe = bridge.subscribe(setState);
    void bridge
      .mounted()
      .then((initial) => setState((previous) => previous ?? initial));
    return unsubscribe;
  }, []);
  return state;
}
function description({ phase, tag, percent, error }: Update) {
  const messages = {
    unmanaged: "Automatic updates require a managed installation.",
    idle: "No pending updates. Checks run every 30 minutes.",
    checking: "Checking for a new release…",
    available:
      tag +
      " is ready to install. The desktop and its private CLI restart together.",
    downloading:
      "Downloading " +
      tag +
      (percent === undefined ? "…" : " · " + percent + "%"),
    verifying: "Verifying and unpacking " + tag + "…",
    restarting: "Restarting into " + tag + "…",
    failed: "Update failed.",
  };
  return error || messages[phase];
}

function UpdateActions({ tag, busy }: { tag: string; busy: boolean }) {
  return (
    <>
      <button type="button" onClick={() => window.updates?.later()}>
        Later
      </button>
      <button
        type="button"
        className="primary"
        disabled={busy}
        onClick={() => window.updates?.apply(tag)}
      >
        Update and restart
      </button>
    </>
  );
}

export function UpdateDialog({ state }: { state: Update }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const available = state.phase === "available";
  useEffect(() => {
    dialog.current!.showModal();
  }, []);
  return (
    <dialog
      ref={dialog}
      aria-labelledby="update-title"
      aria-describedby="update-description"
      closedby={available ? "any" : "none"}
      onCancel={(event) => {
        event.preventDefault();
        if (available) void window.updates?.later();
      }}
    >
      <form>
        <h2 id="update-title">
          {available ? "Desktop update available" : "Updating Agent Sandbox"}
        </h2>
        <p id="update-description">
          {available
            ? `Install Agent Sandbox ${state.tag} and restart the desktop. Restarting disconnects local sessions. Services in your sandboxes keep running.`
            : description(state)}
        </p>
        {available && state.tag ? (
          <footer>
            <UpdateActions tag={state.tag} busy={false} />
          </footer>
        ) : (
          <progress
            aria-label="Desktop update progress"
            max={100}
            value={state.percent}
          />
        )}
      </form>
    </dialog>
  );
}

export function UpdateControls({
  state,
  busy,
}: {
  state: Update;
  busy: boolean;
}) {
  const { phase, tag, current } = state;
  return (
    <Section title="Desktop updates">
      <Row title={"Agent Sandbox " + current} description={description(state)}>
        {phase === "available" && tag ? (
          <UpdateActions tag={tag} busy={busy} />
        ) : (
          phase !== "unmanaged" && (
            <button
              disabled={busy || phase === "checking"}
              onClick={() => window.updates?.check()}
            >
              Check for updates
            </button>
          )
        )}
      </Row>
    </Section>
  );
}
