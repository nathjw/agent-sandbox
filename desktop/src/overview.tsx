import { useState } from "react";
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
  type ConfigLinks,
  type Controls,
} from "./ui.tsx";
import type { Sandbox, HarnessSession } from "./service.ts";

export function bytes(n: number) {
  if (!n) return "—";
  return n >= 2 ** 30
    ? (n / 2 ** 30).toLocaleString() + " GiB"
    : (n / 2 ** 20).toLocaleString() + " MiB";
}
export function usageBytes(n: number) {
  const unit =
    n >= 2 ** 40 ? 4 : n >= 2 ** 30 ? 3 : n >= 2 ** 20 ? 2 : n >= 1024 ? 1 : 0;
  return (
    (n / 1024 ** unit).toLocaleString(undefined, { maximumFractionDigits: 2 }) +
    " " +
    ["B", "KiB", "MiB", "GiB", "TiB"][unit]
  );
}

function disk(max: number, allocated?: number) {
  if (allocated === undefined || allocated === max) return <b>{bytes(max)}</b>;
  return (
    <>
      <b>{usageBytes(allocated)}</b> on host
      {max > 0 && <p>{bytes(max)} max</p>}
    </>
  );
}

export type PageProps = Controls &
  ConfigLinks & { box: Sandbox; sessions: HarnessSession[] };
export function Overview({ box, run, busy }: PageProps) {
  const { id, sizing, vms } = box;
  return (
    <>
      <div className="metrics panel">
        {(
          [
            [Cpu, "vCPUs", <b>{sizing.cpus || "—"}</b>],
            [MemoryStick, "Memory", <b>{bytes(sizing.memoryBytes)}</b>],
            [
              HardDrive,
              "System disk",
              disk(sizing.diskBytes, box.allocated?.system),
            ],
            [
              Database,
              "Workspace",
              disk(
                box.workspaceDisk?.sizeBytes || sizing.workspaceDiskBytes,
                box.allocated?.workspace,
              ),
            ],
          ] as const
        ).map(([Icon, label, value]) => (
          <div key={label}>
            <p>
              <Icon />
              {label}
            </p>
            {value}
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
export function Network({ box, run, busy, configLink }: PageProps) {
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
      <AllowedHosts key={id} box={box} configLink={configLink} />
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
      {box.publisherPolicyPending ? (
        <Section title="Publisher policy">
          <Row
            title="Refresh incomplete"
            description="Applied grants are unknown. Refresh the running pair before restarting."
          />
        </Section>
      ) : box.tailscaleRelays?.length ? (
        <Section title="Tailscale upgrades">
          <Row title="Control" description="controlplane.tailscale.com:443" />
          {box.tailscaleRelays.map((host) => (
            <Row key={host} title="DERP" description={host + ":443"} />
          ))}
        </Section>
      ) : null}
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
        {!box.webSocketGrants.length && <Row title={box.publisherPolicyPending ? "Grants unknown" : "No grants"} />}
      </Section>
    </>
  );
}

function AllowedHosts({ box, configLink }: ConfigLinks & { box: Sandbox }) {
  const [query, setQuery] = useState("");
  const [preview, setPreview] = useState(false);
  const { applied, profile } = box.allowedHosts ?? {};
  const differs =
    applied &&
    profile &&
    (applied.length !== profile.length ||
      applied.some((e, i) => e !== profile[i]));
  const showProfile = !applied || (differs && preview);
  const entries = showProfile ? profile : applied;
  const filter = query.trim().toLowerCase();
  const rows = entries
    ?.map((value) => {
      const [host, port] = value.split(":");
      return { value, host, ports: port || "80, 443" };
    })
    .filter(
      ({ value, ports }) =>
        value.toLowerCase().includes(filter) || ports.includes(filter),
    );
  return (
    <Section
      title="Allowed hosts"
      action={
        differs ? (
          <div className="actions policy-tabs">
            <button
              aria-pressed={!showProfile}
              onClick={() => setPreview(false)}
            >
              Last applied
            </button>
            <button
              aria-pressed={!!showProfile}
              onClick={() => setPreview(true)}
            >
              Profile
            </button>
          </div>
        ) : (
          entries && (
            <span className="badge">
              {applied ? "Last applied" : "Profile only"}
            </span>
          )
        )
      }
    >
      <div className="policy-note">
        <p>
          To change network settings, edit{" "}
          {configLink(`profiles/${box.profile}/ports.json`)} in your config
          repository.
        </p>
        <p>
          {!box.allowedHosts
            ? "Update the CLI to view allowed hosts."
            : !profile
              ? "The local profile is missing or invalid."
              : !applied
                ? "Showing profile rules. No applied snapshot is available yet."
                : differs
                  ? "The profile differs from the last applied rules. Run an agent to refresh the gateway."
                  : "These gateway rules match the local profile."}
        </p>
      </div>
      {entries && rows && (
        <>
          <div className="row">
            <input
              type="search"
              className="grow"
              placeholder="Filter by host or port"
              aria-label="Filter allowed hosts"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            <span aria-live="polite">
              {filter ? rows.length + " of " : ""}
              {entries.length} {entries.length === 1 ? "rule" : "rules"}
            </span>
          </div>
          {rows.length ? (
            <div className="allowed-hosts">
              <table aria-label="Allowed hosts">
                <thead>
                  <tr>
                    <th>Host pattern</th>
                    <th>Ports</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map(({ value, host, ports }) => (
                    <tr key={value}>
                      <td>
                        <code>{host}</code>
                      </td>
                      <td>{ports}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <Row
              title={entries.length ? "No matching hosts" : "No allowed hosts"}
            />
          )}
        </>
      )}
    </Section>
  );
}
