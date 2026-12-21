import { api, Row, Section, type Controls } from "./ui.tsx";

type Tools = Pick<Controls, "run" | "busy" | "prompt">;
export function HostTools(props: Tools) {
  const { run, prompt, busy } = props;
  return (
    <>
      <Section
        title="Host sign-in"
        action={
          <button
            disabled={busy}
            onClick={() => run("Sign-in status", { kind: "authStatus" })}
          >
            Check status
          </button>
        }
      >
        {(["claude", "codex"] as const).map((provider) => (
          <Row
            key={provider}
            title={provider === "claude" ? "Claude" : "Codex"}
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
      </Section>
      <Section title="Maintenance">
        <Row
          title="Base images"
          description="Prepare templates for the sandbox and gateway."
        >
          <button
            disabled={busy}
            onClick={() =>
              prompt({
                title: "Build base images",
                submit: "Build",
                content: (
                  <>
                    <label>
                      Guest distribution
                      <select name="distro">
                        <option value="">All distributions</option>
                        <option value="ubuntu">Ubuntu</option>
                        <option value="kali">Kali</option>
                      </select>
                    </label>
                    <label>
                      <input type="checkbox" name="nested" /> Include nested
                      virtualization tools
                    </label>
                    <label>
                      <input type="checkbox" name="force" /> Rebuild unchanged
                      templates
                    </label>
                  </>
                ),
                action: (get) => ({
                  kind: "build",
                  distro:
                    get("distro") === "kali"
                      ? "kali"
                      : get("distro") === "ubuntu"
                        ? "ubuntu"
                        : undefined,
                  force: !!get("force"),
                  nested: !!get("nested"),
                }),
              })
            }
          >
            Build…
          </button>
        </Row>
        {api.platform === "win32" && (
          <Row
            title="Windows networking"
            description="Inspect the host egress stack and guest management plane."
          >
            <button
              disabled={busy}
              onClick={() =>
                run("Host diagnostics", { kind: "hostDiagnostics" })
              }
            >
              Diagnostics
            </button>
          </Row>
        )}
        <Row
          title="Stop all sandboxes"
          description="Stop every VM pair on this host."
        >
          <button
            disabled={busy}
            className="danger"
            onClick={() =>
              prompt({
                title: "Stop all sandboxes?",
                description:
                  "This interrupts active sessions across every sandbox on this host.",
                submit: "Stop all",
                danger: true,
                action: () => ({ kind: "stopAll" }),
              })
            }
          >
            Stop all
          </button>
        </Row>
        <Row
          title="Disconnect configuration"
          description="Keep local files and forget the repository."
        >
          <button
            disabled={busy}
            className="danger"
            onClick={() =>
              prompt({
                title: "Disconnect configuration?",
                description:
                  "Reconnect a repository to use your sandboxes again.",
                danger: true,
                submit: "Disconnect",
                action: () => ({ kind: "removeConfig" }),
              })
            }
          >
            Disconnect
          </button>
        </Row>
      </Section>
    </>
  );
}
