import { useEffect, useState } from "react";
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
export function UpdateControls({
  state,
  busy,
}: {
  state: Update;
  busy: boolean;
}) {
  const { phase, tag, current, percent, error } = state;
  const description = {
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
  return (
    <Section title="Desktop updates">
      <Row
        title={"Agent Sandbox " + current}
        description={error || description[phase]}
      >
        {phase === "available" && tag ? (
          <>
            <button onClick={() => window.updates?.later()}>Later</button>
            <button
              className="primary"
              disabled={busy}
              onClick={() => window.updates?.apply(tag)}
            >
              Update and restart
            </button>
          </>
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
