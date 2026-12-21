import {
  Box,
  Cpu,
  HardDrive,
  MemoryStick,
  ShieldCheck,
  Database,
  ClipboardCheck,
  Terminal,
} from "lucide-react";
import {
  CopyButton,
  Info,
  Row,
  Section,
  Status,
  type Controls,
} from "./ui.tsx";
import type { Sandbox, HarnessSession } from "./service.ts";

export function bytes(n: number) {
  if (!n) return "—";
  return n >= 2 ** 30
    ? (n / 2 ** 30).toLocaleString() + " GiB"
    : (n / 2 ** 20).toLocaleString() + " MiB";
}
export type PageProps = Controls & { box: Sandbox; sessions: HarnessSession[] };
export function Overview({ box, run, busy }: PageProps) {
  const { id, sizing, vms } = box;
  return (
    <>
      <div className="metrics panel">
        {(
          [
            [Cpu, "vCPUs", sizing.cpus || "—"],
            [MemoryStick, "Memory", bytes(sizing.memoryBytes)],
            [HardDrive, "System disk", bytes(sizing.diskBytes)],
            [
              Database,
              "Workspace",
              bytes(box.workspaceDisk?.sizeBytes || sizing.workspaceDiskBytes),
            ],
          ] as const
        ).map(([Icon, label, value]) => (
          <div key={label}>
            <p>
              <Icon />
              {label}
            </p>
            <b>{value}</b>
          </div>
        ))}
      </div>
      <Section
        title="Virtual machines"
        action={
          <button
            disabled={busy}
            onClick={() =>
              run("Readiness checks · " + id, { kind: "status", id })
            }
          >
            <ClipboardCheck />
            Check health
          </button>
        }
      >
        {(["sandbox", "gateway"] as const).map((role) => {
          const vm = vms[role];
          return (
            <div className="row machine" key={role}>
              <span className="glyph">
                {role === "sandbox" ? <Box /> : <ShieldCheck />}
              </span>
              <div className="grow">
                <strong>{role === "sandbox" ? "Sandbox" : "Gateway"}</strong>
                <p>{vm.name}</p>
              </div>
              <Status state={vm.state} />
              <div className="address">
                <code>{vm.ip || "—"}</code>
                {vm.ip && vm.ip !== "-" && <CopyButton value={vm.ip} />}
              </div>
              <button
                disabled={busy}
                onClick={() =>
                  run("SSH · " + role, {
                    kind: role === "sandbox" ? "ssh" : "gatewaySSH",
                    id,
                  })
                }
              >
                <Terminal />
                SSH
              </button>
            </div>
          );
        })}
      </Section>
      <Section title="Configuration">
        <Info
          rows={[
            ["Profile", box.profile],
            ["Guest OS", box.distro],
            ["Default agent", box.agent],
            ["Provisioning", box.status],
            ["Nested virtualization", box.nested ? "Enabled" : "Disabled"],
            ["Created", new Date(box.createdAt).toLocaleString()],
            ["Updated", new Date(box.updatedAt).toLocaleString()],
            ["Workspace disk", box.workspaceDisk?.path],
          ]}
        />
      </Section>
    </>
  );
}
export function Network({ box, run, busy }: PageProps) {
  const { id, network } = box;
  return (
    <>
      <Section
        title="Private network"
        action={
          <div className="actions">
            <button
              disabled={busy}
              onClick={() =>
                run("Gateway diagnostics", { kind: "gatewayDiagnostics", id })
              }
            >
              Diagnostics
            </button>
            <button
              disabled={busy}
              onClick={() => run("Gateway logs", { kind: "gatewayLogs", id })}
            >
              Live logs
            </button>
            <button
              disabled={busy}
              onClick={() => run("Gateway shell", { kind: "gatewayShell", id })}
            >
              Shell ↗
            </button>
          </div>
        }
      >
        <Info
          rows={[
            ["Subnet", network.subnet],
            ["Virtual switch", network.switch],
            ["Egress IP", network.egress],
            ["CA fingerprint", box.caFingerprint],
          ]}
        />
      </Section>
      <Section title="Host services">
        {box.hostServices.map((s) => (
          <Row key={s.name} title={s.name}>
            <code>Port {s.port}</code>
          </Row>
        ))}
        {!box.hostServices.length && <Row title="No host services" />}
      </Section>
      <Section title="Direct egress">
        {box.directRules.map((s) => (
          <Row
            key={s.ip + ":" + s.port}
            title={
              <code>
                {s.ip}:{s.port}
              </code>
            }
          />
        ))}
        {!box.directRules.length && <Row title="Proxy only" />}
      </Section>
      <Section title="WebSocket grants">
        {box.webSocketGrants.map((s, i) => (
          <Row
            key={i}
            title={
              <code>
                wss://{s.host}:{s.port}
                {s.pathPrefix}
              </code>
            }
            description={s.subprotocols?.join(", ")}
          />
        ))}
        {!box.webSocketGrants.length && <Row title="No grants" />}
      </Section>
    </>
  );
}
