import { useEffect, useState } from "react";
import type { ResourceBridge, ResourceSample } from "./service.ts";
import { errorMessage, Section, Status } from "./ui.tsx";
import { usageBytes } from "./overview.tsx";

declare global {
  interface Window {
    resources: ResourceBridge;
  }
}

type Usage = NonNullable<ResourceSample["host"]>;

function Meter({
  label,
  percent,
  detail,
}: {
  label: string;
  percent: number;
  detail: string;
}) {
  return (
    <div className="usage">
      <div className="line">
        <strong>{label}</strong>
        <b>{percent.toFixed(1)}%</b>
      </div>
      <meter aria-label={label} min={0} max={100} value={percent} />
      <p>{detail}</p>
    </div>
  );
}

function Storage({ label, usage }: { label: string; usage: Usage }) {
  const { used, total, available } = usage;
  return (
    <Meter
      label={label}
      percent={(100 * used) / total}
      detail={`${usageBytes(used)} of ${usageBytes(total)} used · ${usageBytes(available)} available`}
    />
  );
}

function uptime(seconds: number) {
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor(seconds / 3600) % 24;
  const minutes = Math.floor(seconds / 60) % 60;
  return (
    (days ? days + "d " : "") +
    (days || hours ? hours + "h " : "") +
    (seconds < 60 ? seconds + "s" : minutes + "m")
  );
}

function Machine({
  title,
  vm,
}: {
  title: string;
  vm: ResourceSample["sandbox"];
}) {
  const { state, usage, error } = vm;
  return (
    <Section title={title} action={<Status state={state} />}>
      {usage ? (
        <>
          <Meter
            label="CPU"
            percent={usage.cpuPercent}
            detail={`${usage.cpus} ${usage.cpus === 1 ? "vCPU" : "vCPUs"} · 1 min load ${usage.load.toFixed(2)} · Up ${uptime(usage.uptimeSeconds)}`}
          />
          <Storage label="Memory" usage={usage.memory} />
          <Storage label="System disk (/)" usage={usage.system} />
          {title === "Sandbox" &&
            (usage.workspace ? (
              <Storage label="Workspace (/data)" usage={usage.workspace} />
            ) : (
              <p className="row">Workspace disk is not mounted.</p>
            ))}
        </>
      ) : (
        <p className="row">
          {error || "Live usage is available while the VM is running."}
        </p>
      )}
    </Section>
  );
}

export function Resources({
  id,
  onAllocation,
}: {
  id: string;
  onAllocation: (value: ResourceSample["allocated"]) => void;
}) {
  const [sample, setSample] = useState<ResourceSample>();
  const [updated, setUpdated] = useState("");
  const [error, setError] = useState("");
  useEffect(() => {
    let generation = 0;
    let timer: number | undefined;
    let pending = false;
    function stop() {
      generation++;
      window.clearTimeout(timer);
      if (pending) void window.resources.cancel();
      pending = false;
    }
    async function refresh(current: number) {
      pending = true;
      try {
        const next = await window.resources.sample({ id });
        if (current !== generation) return;
        setSample(next);
        onAllocation(next.allocated);
        setUpdated(new Date().toLocaleTimeString());
        setError("");
      } catch (e) {
        if (current !== generation) return;
        setSample(undefined);
        setError(errorMessage(e));
      }
      pending = false;
      timer = window.setTimeout(() => refresh(current), 5000);
    }
    function visibility() {
      stop();
      if (!document.hidden) void refresh(generation);
    }
    document.addEventListener("visibilitychange", visibility);
    visibility();
    return () => {
      document.removeEventListener("visibilitychange", visibility);
      stop();
    };
  }, [id, onAllocation]);

  return (
    <div className="resources">
      <div className="line">
        <h2>Live resources</h2>
        <p>
          {sample
            ? "Updated " + updated
            : error
              ? "Retrying…"
              : "Reading usage…"}
        </p>
      </div>
      {error && <p role="alert">{error}</p>}
      {sample && (
        <>
          <div className="machines">
            <Machine title="Sandbox" vm={sample.sandbox} />
            <Machine title="Gateway" vm={sample.gateway} />
          </div>
          <Section title="Host storage">
            {sample.host ? (
              <Storage label={sample.diskRoot} usage={sample.host} />
            ) : (
              <p className="row">Storage unavailable for {sample.diskRoot}</p>
            )}
            <div className="row footprints">
              {(
                [
                  ["system", "Sandbox"],
                  ["workspace", "Workspace"],
                  ["gateway", "Gateway"],
                ] as const
              ).map(([disk, label]) => {
                const value = sample.allocated[disk];
                return (
                  <p key={disk}>
                    {label}{" "}
                    <strong>
                      {value === undefined ? "—" : usageBytes(value)}
                    </strong>
                  </p>
                );
              })}
            </div>
          </Section>
        </>
      )}
    </div>
  );
}
