import { useLayoutEffect, useRef, type ReactNode } from "react";
import { ArrowRight, Check, LoaderCircle, Plus } from "lucide-react";
import { configure, create } from "./forms.tsx";
import { api, type Controls } from "./ui.tsx";
import type { Action, Catalog } from "./service.ts";

type Operation = {
  kind: Action["kind"];
  state: "Running" | "Done" | "Failed";
  text: string;
  distro?: string;
};

function Step({
  index,
  current,
  title,
  detail,
  action,
  children,
}: {
  index: number;
  current: number;
  title: string;
  detail?: string;
  action?: ReactNode;
  children?: ReactNode;
}) {
  const item = useRef<HTMLLIElement>(null);
  useLayoutEffect(() => {
    if (index === current) item.current?.scrollIntoView({ block: "nearest" });
  }, [index, current]);
  const done = index < current;
  return (
    <li ref={item} aria-current={index === current ? "step" : undefined}>
      <span className="step-index" data-state={done ? "Done" : undefined}>
        {done ? <Check aria-label="Complete" /> : index}
      </span>
      <div className="grow">
        <div className="line">
          <h2>{title}</h2>
          {action}
        </div>
        {detail && <p>{detail}</p>}
        {children}
      </div>
    </li>
  );
}

export function setupProfiles(
  { profiles, profileDistros, builtDistros }: Catalog,
  choice: string,
) {
  const supported = profiles.filter((name) => {
    const distro = profileDistros?.[name];
    return (
      !profileDistros ||
      distro === "ubuntu" ||
      (distro === "kali" && api.platform !== "darwin")
    );
  });
  const profile = supported.includes(choice)
    ? choice
    : (supported.find((name) =>
        builtDistros?.includes(profileDistros?.[name] ?? ""),
      ) ?? supported[0]);
  return { supported, profile };
}

export function Setup({
  catalog,
  run,
  prompt,
  busy,
  operation,
  repositoryGuard,
  selectProfile,
  choice,
}: Controls & {
  operation?: Operation;
  repositoryGuard?: string;
  choice: string;
  selectProfile: (name: string) => void;
}) {
  const { repository, profileDistros, builtDistros } = catalog;
  const { supported, profile } = setupProfiles(catalog, choice);
  const distro = profileDistros?.[profile] === "kali" ? "kali" : "ubuntu";
  const ready =
    builtDistros?.includes(distro) ??
    (operation?.kind === "build" &&
      operation.state === "Done" &&
      operation.distro === distro);
  const current = !repository ? 1 : ready && profile ? 3 : 2;
  const task =
    operation?.kind === (current === 1 ? "configure" : "build") &&
    (!operation.distro || operation.distro === distro)
      ? operation
      : undefined;
  const running = task?.state === "Running";
  const image = distro === "ubuntu" ? "Ubuntu" : "Kali";
  const hint =
    api.platform === "win32"
      ? "Use Hyper-V Administrators membership or run as administrator. Initial network setup needs administrator rights."
      : api.platform === "darwin"
        ? "Apple silicon uses Ubuntu with QEMU and hardware virtualization."
        : "If setup added you to the kvm or libvirt group, log out and back in before building.";
  const feedback =
    task?.state === "Failed" ? (
      <p role="alert">
        {task.text.trim().split("\n").at(-1)?.slice(-300)} Check Output and try
        again.
      </p>
    ) : running ? (
      <p role="status" className="actions">
        <LoaderCircle className="spin" />
        {current === 1
          ? "Checking access and pulling main…"
          : "Building templates… Follow progress in Output."}
      </p>
    ) : null;

  return (
    <div className="setup">
      <div className="hero">
        <img src="icon.png" alt="" width="46" height="46" />
        <div className="grow">
          <h1>Set up Agent Sandbox</h1>
          <p>
            Step {current} of 3 ·{" "}
            {
              [
                "Connect your configuration",
                "Prepare this host",
                "Choose a project",
              ][current - 1]
            }
          </p>
        </div>
      </div>
      <ol className="panel">
        <Step
          index={1}
          current={current}
          title="Connect a configuration repository"
          detail={
            repository
              ? repository.url + " · main"
              : "A trusted Git repository supplies profiles, network rules, agents and harnesses from its main branch."
          }
          action={
            repository && (
              <button
                disabled={busy || !!repositoryGuard}
                title={repositoryGuard}
                onClick={() => prompt(configure)}
              >
                Change
              </button>
            )
          }
        >
          {!repository && (
            <>
              <div className="setup-options">
                <button
                  disabled={busy || !!repositoryGuard}
                  title={repositoryGuard}
                  className="primary"
                  onClick={() =>
                    run("Connect configuration", {
                      kind: "configure",
                      repository: "nathjw/agent-sandbox-config-example",
                    })
                  }
                >
                  Use example repository <ArrowRight />
                </button>
                <button
                  disabled={busy || !!repositoryGuard}
                  title={repositoryGuard}
                  onClick={() => prompt(configure)}
                >
                  Use my repository…
                </button>
              </div>
              <p>
                Start with nathjw/agent-sandbox-config-example or choose a Git
                URL or local folder.
              </p>
              {feedback}
            </>
          )}
        </Step>
        <Step
          index={2}
          current={current}
          title="Build VM templates"
          detail={
            current === 1
              ? "Prepare a sandbox image and its network gateway."
              : undefined
          }
        >
          {repository &&
            (!profile ? (
              <p role="alert">
                No compatible profile found. Check profile.json and ports.json
                in Configuration or change the repository.
                {api.platform === "darwin" &&
                  " Apple silicon requires an Ubuntu profile."}
              </p>
            ) : (
              <>
                <div className="setup-options">
                  <label>
                    Profile
                    <select
                      disabled={busy}
                      value={profile}
                      onChange={(e) => selectProfile(e.target.value)}
                    >
                      {supported.map((name) => (
                        <option key={name}>{name}</option>
                      ))}
                    </select>
                  </label>
                  {!ready && (
                    <button
                      className="primary"
                      disabled={busy}
                      onClick={() =>
                        run("Build VM templates", {
                          kind: "build",
                          distro,
                          force: false,
                          nested: false,
                        })
                      }
                    >
                      {task?.state === "Failed"
                        ? "Retry build"
                        : "Build templates"}{" "}
                      <ArrowRight />
                    </button>
                  )}
                </div>
                <p>
                  {image} sandbox and Ubuntu gateway ·{" "}
                  {ready
                    ? "Previously built. Agent Sandbox checks both images again at creation."
                    : "The first download and build can take several minutes."}
                </p>
                {!ready && (
                  <>
                    <p>{hint}</p>
                    {feedback}
                  </>
                )}
              </>
            ))}
        </Step>
        <Step
          index={3}
          current={current}
          title="Create your first sandbox"
          detail="Choose a local Git project with at least one commit and select an agent."
        >
          {current === 3 && (
            <>
              <div className="setup-options">
                <button
                  disabled={busy}
                  className="primary"
                  onClick={() => prompt(create(catalog, profile))}
                >
                  <Plus /> New sandbox
                </button>
                {(["claude", "codex"] as const)
                  .filter((provider) => catalog.agents.includes(provider))
                  .map((provider) => (
                    <button
                      key={provider}
                      disabled={busy}
                      onClick={() =>
                        run("Sign in · " + provider, {
                          kind: "login",
                          provider,
                        })
                      }
                    >
                      Sign in to {provider === "claude" ? "Claude" : "Codex"} ↗
                    </button>
                  ))}
              </div>
              <p>
                You can also sign in and add credentials later in Global
                secrets.
              </p>
            </>
          )}
        </Step>
      </ol>
    </div>
  );
}
