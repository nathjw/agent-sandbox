import { ChevronRight } from "lucide-react";
import type { BaseImage } from "./service.ts";
import { api, Info, Row, Section, type Controls } from "./ui.tsx";

function timestamp(value?: string) {
  if (!value || value.startsWith("0001-") || isNaN(Date.parse(value))) return;
  return new Date(value).toLocaleString(undefined, {
    dateStyle: "medium",
    timeStyle: "short",
  });
}

function ImageDetails({ role, name, build, upstream }: BaseImage) {
  const built = timestamp(build?.builtAt);
  const base = build?.baseImageHash;
  const remote = upstream?.sha256;
  const label = (
    <>
      <strong>
        {role === "gateway" ? "Gateway" : "Sandbox"} · {name}
      </strong>
      <span>
        {built
          ? "Built " + built
          : build
            ? "Build recorded"
            : "No build recorded"}
        {build?.asbVersion && " · asb " + build.asbVersion}
      </span>
      {base &&
        remote &&
        (base.toLowerCase() === remote.toLowerCase() ? (
          <span>Matched at last check</span>
        ) : (
          <span className="image-update">Update available at last check</span>
        ))}
    </>
  );
  if (!build && !remote) return <div className="image-summary">{label}</div>;
  return (
    <details>
      <summary className="image-summary">
        <ChevronRight aria-hidden="true" />
        {label}
      </summary>
      <Info
        rows={[
          ["Template VM", build?.templateVmName],
          ["Template SHA-256", build && <code>{build.contentHash}</code>],
          ["Base image SHA-256", base && <code>{base}</code>],
          ["Upstream SHA-256", remote && <code>{remote}</code>],
          ["Last checked", timestamp(upstream?.checkedAt)],
        ]}
      />
    </details>
  );
}

export function HostTools({
  catalog: { baseImages },
  run,
  prompt,
  busy,
}: Controls) {
  return (
    <Section title="Maintenance">
      <Row
        title="Base images"
        description={
          baseImages
            ? "Last recorded build for each template. Building checks for image updates."
            : "Template build history is unavailable."
        }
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
      {baseImages && (
        <div className="base-images">
          {baseImages.map((image) => (
            <ImageDetails key={image.role + image.distro} {...image} />
          ))}
        </div>
      )}
      {api.platform === "win32" && (
        <Row
          title="Windows networking"
          description="Inspect the host egress stack and guest management plane."
        >
          <button
            disabled={busy}
            onClick={() => run("Host diagnostics", { kind: "hostDiagnostics" })}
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
    </Section>
  );
}
