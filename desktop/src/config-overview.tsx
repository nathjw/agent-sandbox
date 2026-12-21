import {
  Bot,
  Download,
  FileJson,
  GitBranch,
  Layers,
  Pencil,
  RefreshCw,
  Terminal,
  Unplug,
} from "lucide-react";
import { configure } from "./forms.tsx";
import { Row, Section, type Controls } from "./ui.tsx";

export const groups = [
  ["profiles", "Profiles", Layers],
  ["agents", "Agents", Bot],
  ["harnesses", "Harnesses", Terminal],
] as const;

type Props = Pick<Controls, "catalog" | "prompt" | "busy"> & {
  edit: () => void;
  onPull: () => void;
  pullAndApply: () => void;
  repositoryGuard?: string;
  stopChecking: React.ReactNode;
  children: React.ReactNode;
};

export function ConfigOverview({
  catalog,
  prompt,
  busy,
  edit,
  onPull,
  pullAndApply,
  repositoryGuard,
  stopChecking,
  children,
}: Props) {
  const repo = catalog.repository;
  const locked = busy || !!repositoryGuard;
  return (
    <>
      <div className="hero">
        <span className="glyph">
          <FileJson />
        </span>
        <div className="grow">
          <h1>Configuration</h1>
          <p>
            {repositoryGuard ||
              "Manage the profiles, agents and harnesses shared by your sandboxes."}
          </p>
        </div>
        {stopChecking}
        {repo && (
          <button className="primary" disabled={busy} onClick={edit}>
            <Pencil /> Edit configuration
          </button>
        )}
      </div>
      {children}
      <Section title="Repository">
        <Row
          title={repo?.url || "Connect a configuration repository"}
          description={
            repo ? (
              <span className="config-branch">
                <GitBranch /> main · {repo.lastCommit.slice(0, 12)}
              </span>
            ) : (
              "Choose a trusted Git repository to load your configuration from main."
            )
          }
        >
          <button
            disabled={locked}
            className={repo ? undefined : "primary"}
            onClick={() => prompt(configure)}
          >
            {repo ? "Change repository" : "Connect"}
          </button>
        </Row>
        {repo && (
          <Row
            title="Pull from main"
            description="Pull replaces managed files on this host. Pull & apply also refreshes running sandboxes."
          >
            <button
              disabled={locked}
              onClick={() =>
                prompt({
                  title: "Pull configuration?",
                  description:
                    "Replace managed files on this host with the latest version of main. Local edits are overwritten. Running sandboxes keep their current settings.",
                  submit: "Pull",
                  action: () => {
                    onPull();
                    return { kind: "pullConfig" };
                  },
                })
              }
            >
              <Download /> Pull
            </button>
            <button disabled={locked} onClick={pullAndApply}>
              <RefreshCw /> Pull &amp; apply
            </button>
          </Row>
        )}
      </Section>
      {repo && (
        <>
          <Section title="On this host">
            {groups.map(([key, title, Icon]) => (
              <div key={key} className="row">
                <span className="glyph">
                  <Icon />
                </span>
                <div className="grow">
                  <strong>{title}</strong>
                  <p>{catalog[key].join(", ") || "None"}</p>
                </div>
                <span className="badge">{catalog[key].length}</span>
              </div>
            ))}
          </Section>
          <section className="panel">
            <Row
              title="Disconnect configuration"
              description="Keep local files and forget the repository."
            >
              <button
                disabled={locked}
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
                <Unplug /> Disconnect
              </button>
            </Row>
          </section>
        </>
      )}
    </>
  );
}
