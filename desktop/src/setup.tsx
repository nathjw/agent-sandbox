import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { ArrowRight, Check, LoaderCircle, Plus } from "lucide-react";
import { configure, create } from "./forms.tsx";
import { providers, useHostSignIn } from "./host-sign-in.tsx";
import { readBindings } from "./secrets.tsx";
import { api, type ConfigLinks, type Controls } from "./ui.tsx";
import type { Action, BindingReport, Catalog } from "./service.ts";

type Operation = {
  kind: Action["kind"];
  state: "Running" | "Done" | "Failed";
  text: string;
  distro?: string;
};

function Step({
  index,
  current,
  running,
  title,
  detail,
  action,
  children,
}: {
  index: number;
  current: number;
  running?: boolean;
  title: string;
  detail?: string;
  action?: ReactNode;
  children?: ReactNode;
}) {
  const item = useRef<HTMLLIElement>(null);
  useLayoutEffect(() => {
    // Starting an operation can open Output and shrink the visible setup area.
    if (index === current) item.current?.scrollIntoView({ block: "nearest" });
  }, [index, current, running]);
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

type TokenChoice = "configured" | "skipped";

// Match the CLI's PresetGH independently of the order in secret list.
function isDefaultGitHubToken(secret: BindingReport["secrets"][number]) {
  const preset = [
    ["api.github.com", "token"],
    ["uploads.github.com", "token"],
    ["github.com", "basic", "x-access-token"],
    ["codeload.github.com", "basic", "x-access-token"],
  ];
  return (
    secret.logicalName === "github-token" &&
    secret.bindings.length === preset.length &&
    preset.every(([host, scheme, username]) =>
      secret.bindings.some(
        (binding) =>
          binding.targetHostPattern === host &&
          !binding.targetPort &&
          !binding.githubOwner &&
          binding.headerName === "Authorization" &&
          binding.scheme === scheme &&
          binding.basicUsername === username,
      ),
    )
  );
}

function GitHubToken({
  busy,
  complete,
}: {
  busy: boolean;
  complete: (choice: TokenChoice) => void;
}) {
  const [state, setState] = useState<
    "checking" | "unavailable" | "conflict" | "ready" | "saving"
  >("checking");
  const [error, setError] = useState("");
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (state !== "checking") return;
    let stale = false;
    readBindings("global", false)
      .then(({ secrets }) => {
        if (stale) return;
        const existing = secrets.find(
          (s) => s.logicalName.toLowerCase() === "github-token",
        );
        if (!existing) setState("ready");
        else if (isDefaultGitHubToken(existing)) complete("configured");
        else setState("conflict");
      })
      .catch(() => {
        if (!stale) setState("unavailable");
      });
    return () => {
      stale = true;
    };
  }, [state, complete]);

  const disabled = busy || state === "saving";
  return (
    <>
      <form
        className="setup-options"
        autoComplete="off"
        onSubmit={async (event) => {
          event.preventDefault();
          if (disabled || state !== "ready" || !input.current) return;
          const value = input.current.value.trim();
          input.current.value = "";
          if (!value) return setError("Enter a token or skip this step.");
          setState("saving");
          setError("");
          try {
            await window.secrets.store(
              { scope: "global", binding: { preset: "gh" } },
              value,
            );
            complete("configured");
          } catch {
            setError(
              "Could not save the token. Check Global secrets or enter it again.",
            );
            setState("ready");
          }
        }}
      >
        {state === "checking" ? (
          <span role="status">Checking Global secrets…</span>
        ) : state === "conflict" ? (
          <span role="alert">
            Another secret uses the name github-token. Review it in Global
            secrets or skip this step.
          </span>
        ) : state === "unavailable" ? (
          <>
            <span role="alert">Could not check Global secrets.</span>
            <button
              type="button"
              disabled={busy}
              onClick={() => setState("checking")}
            >
              Retry
            </button>
          </>
        ) : (
          <>
            <label>
              GitHub personal access token
              <input
                ref={input}
                type="password"
                required
                autoComplete="new-password"
                disabled={disabled}
              />
            </label>
            <button className="primary" disabled={disabled}>
              {state === "saving" ? "Saving…" : "Save token"}
            </button>
          </>
        )}
        <button
          type="button"
          disabled={disabled}
          onClick={() => {
            sessionStorage.skipGitHubToken = "1";
            complete("skipped");
          }}
        >
          Skip
        </button>
      </form>
      {error && <p role="alert">{error}</p>}
    </>
  );
}

function AgentSignIn({
  available,
  busy,
  run,
  complete,
}: Pick<Controls, "busy" | "run"> & {
  available: (typeof providers)[number][];
  complete: () => void;
}) {
  const { status, error, retry, watchLogin } = useHostSignIn(busy);
  const connected = available.some(([, name]) => status?.connected.has(name));
  return (
    <>
      <div className="setup-options" aria-live="polite">
        {available.map(([provider, name]) =>
          status?.connected.has(name) ? (
            <button key={provider} disabled data-state="Done">
              <Check /> {name} connected
            </button>
          ) : (
            <button
              key={provider}
              disabled={busy || (!status && !error)}
              onClick={() => {
                watchLogin(name);
                run("Sign in · " + provider, { kind: "login", provider });
              }}
            >
              Sign in to {name} ↗
            </button>
          ),
        )}
        <button
          disabled={busy}
          className={connected ? "primary" : undefined}
          onClick={complete}
        >
          {connected ? (
            <>
              Continue <ArrowRight />
            </>
          ) : (
            "Skip"
          )}
        </button>
      </div>
      {error && (
        <div className="actions" role="alert">
          Could not check sign-in status.
          <button disabled={busy} onClick={retry}>
            Retry
          </button>
        </div>
      )}
    </>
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
  configLink,
  catalog,
  creating,
  run,
  prompt,
  busy,
  operation,
  repositoryGuard,
  selectProfile,
  choice,
}: Controls &
  ConfigLinks & {
    creating: boolean;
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
  const [tokenChoice, setTokenChoice] = useState<TokenChoice | undefined>(() =>
    sessionStorage.skipGitHubToken ? "skipped" : undefined,
  );
  const available = providers.filter(
    ([id]) => !repository || catalog.agents.includes(id),
  );
  const signInKey = available.map(([id]) => id).join(",");
  const [completedSignInStep, setCompletedSignInStep] = useState(() =>
    sessionStorage.getItem("completedSignInStep"),
  );
  const steps = [
    "Connect your configuration",
    "Prepare this host",
    "Set up GitHub access",
    ...(available.length ? ["Sign in to your agents"] : []),
    "Choose a project",
  ];
  const current = !repository
    ? 1
    : !ready || !profile
      ? 2
      : !tokenChoice
        ? 3
        : available.length && completedSignInStep !== signInKey
          ? 4
          : steps.length;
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
            Step {current} of {steps.length} · {steps[current - 1]}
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
                No compatible profile found. Check {configLink("profile.json")}{" "}
                and {configLink("ports.json")} in Configuration or change the
                repository.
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
          title="Add a GitHub token (optional)"
          detail={
            tokenChoice === "configured"
              ? "GitHub token configured in Global secrets."
              : tokenChoice === "skipped"
                ? "Skipped. You can add a token later in Global secrets."
                : "Use a fine-grained token limited to the repositories you need. Saving it in Global secrets shares it across sandboxes."
          }
        >
          {current === 3 && (
            <GitHubToken busy={busy} complete={setTokenChoice} />
          )}
        </Step>
        {available.length > 0 && (
          <Step
            index={4}
            current={current}
            title="Sign in to your agents (optional)"
            detail="You can manage sign-ins later in Global secrets."
          >
            {current === 4 && (
              <AgentSignIn
                available={available}
                busy={busy}
                run={run}
                complete={() => {
                  sessionStorage.completedSignInStep = signInKey;
                  setCompletedSignInStep(signInKey);
                }}
              />
            )}
          </Step>
        )}
        <Step
          index={steps.length}
          current={current}
          running={creating}
          title="Create your first sandbox"
          detail="Choose a local Git project with at least one commit and select an agent."
        >
          {current === steps.length && (
            <div className="setup-options">
              <button
                disabled={busy}
                className="primary"
                onClick={() => prompt(create(catalog, profile))}
              >
                <Plus /> New sandbox
              </button>
              {creating && (
                <span role="status" className="actions">
                  <LoaderCircle className="spin" />
                  Creating sandbox… Follow progress in Output.
                </span>
              )}
            </div>
          )}
        </Step>
      </ol>
    </div>
  );
}
