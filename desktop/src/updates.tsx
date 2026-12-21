import { useEffect, useRef, useState } from "react";
import { X } from "lucide-react";
import type { Update } from "./update/controller.ts";
import { IconButton, Row, Section } from "./ui.tsx";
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
function installing(update?: Update) {
  return (
    !!update &&
    ["downloading", "verifying", "restarting"].includes(update.phase)
  );
}

export function useUpdate() {
  const [{ update, installFailed }, setState] = useState<{
    update?: Update;
    installFailed?: boolean;
  }>({});
  useEffect(() => {
    const bridge = window.updates;
    if (!bridge) return;
    const unsubscribe = bridge.subscribe((next) => {
      setState((previous) => ({
        update: next,
        installFailed: next.phase === "failed" && installing(previous.update),
      }));
    });
    void bridge
      .mounted()
      .then((initial) =>
        setState((previous) =>
          previous.update ? previous : { update: initial },
        ),
      );
    return unsubscribe;
  }, []);
  return {
    update,
    updating: installing(update),
    installFailed,
    dismissFailure: () => setState(({ update }) => ({ update })),
  };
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

function UpdateActions({ state, busy }: { state: Update; busy: boolean }) {
  const { tag } = state;
  if (!tag) return null;
  return (
    <>
      <button
        type="button"
        disabled={installing(state)}
        onClick={() => window.updates?.later()}
      >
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

export function UpdateDialog({
  state,
  dismissFailure,
}: {
  state: Update;
  dismissFailure: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const available = state.phase === "available";
  const failed = state.phase === "failed";
  const busy = installing(state);
  function close() {
    if (available) void window.updates?.later();
    if (failed) dismissFailure();
  }
  useEffect(() => {
    const element = dialog.current!;
    // Child dialogs can close by unmounting without firing a close event.
    const observer = new MutationObserver(showWhenReady);
    function showWhenReady() {
      if (!element.isConnected || document.querySelector("dialog[open]"))
        return;
      observer.disconnect();
      element.showModal();
    }
    observer.observe(document.body, {
      subtree: true,
      childList: true,
      attributeFilter: ["open"],
    });
    showWhenReady();
    return () => observer.disconnect();
  }, []);
  return (
    <dialog
      ref={dialog}
      className="update-dialog"
      aria-busy={busy}
      aria-labelledby="update-title"
      aria-describedby="update-description"
      closedby={busy ? "none" : "any"}
      onCancel={(event) => {
        event.preventDefault();
        close();
      }}
    >
      <div className="update-copy">
        <h2 id="update-title">
          {failed
            ? "Desktop update failed"
            : available
              ? "Desktop update available"
              : "Updating Agent Sandbox"}
        </h2>
        <p id="update-description">
          {available
            ? `Install Agent Sandbox ${state.tag} and restart the desktop. Restarting disconnects local sessions. Services in your sandboxes keep running.`
            : description(state)}
        </p>
      </div>
      {busy && (
        <progress
          aria-label="Desktop update progress"
          max={100}
          value={state.percent}
        />
      )}
      <footer>
        {failed ? (
          <button type="button" onClick={close}>
            Dismiss
          </button>
        ) : (
          <UpdateActions state={state} busy={busy} />
        )}
      </footer>
      <IconButton label="Close dialog" disabled={busy} onClick={close}>
        <X />
      </IconButton>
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
          <UpdateActions state={state} busy={busy} />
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
