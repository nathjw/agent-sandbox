import { Choice, Folder, type Prompt } from "./ui.tsx";
import type { Catalog } from "./service.ts";
export const configure: Prompt = {
  title: "Connect configuration",
  description:
    "Choose a trusted Git repository. Agent Sandbox pulls profiles, agents and harnesses from main. Keep credentials out of URLs.",
  content: <Folder repository />,
  submit: "Connect",
  action: (get) => {
    const repository = get("repository");
    if (/^https?:\/\/[^/\s]+@/i.test(repository))
      throw Error("Remove credentials from the repository URL.");
    return { kind: "configure", repository };
  },
};
function sizeHint(bytes?: number) {
  if (!bytes) return;
  return bytes % 2 ** 30 === 0 ? bytes / 2 ** 30 + "G" : bytes / 2 ** 20 + "M";
}
function Resources({ defaults }: { defaults?: Catalog["defaultSizing"] }) {
  const sizes = [
    ["Memory", "memory", defaults?.memoryBytes],
    ["Disk", "disk", defaults?.diskBytes],
    ["Workspace disk", "workspaceDisk", defaults?.workspaceDiskBytes],
  ] as const;
  return (
    <div className="grid resource-sizes">
      <label>
        vCPUs
        <input
          type="number"
          name="cpus"
          min="1"
          placeholder={defaults?.cpus.toString()}
        />
      </label>
      {sizes.map(([label, name, bytes]) => (
        <label key={name}>
          {label}
          <input
            name={name}
            pattern="[1-9][0-9]*[KkMmGgTt]"
            title="Use a size like 4G or 512M"
            placeholder={sizeHint(bytes)}
          />
        </label>
      ))}
    </div>
  );
}
const resources = (get: (key: string) => string) => ({
  cpus: get("cpus") || undefined,
  memory: get("memory") || undefined,
  disk: get("disk") || undefined,
  workspaceDisk: get("workspaceDisk") || undefined,
});
export function create(c: Catalog, profile = c.profiles[0]): Prompt {
  return {
    title: "New sandbox",
    description:
      "Start from a local Git repository with at least one commit. The first build can take several minutes.",
    submit: "Create sandbox",
    content: (
      <>
        <Choice name="id" label="Sandbox name" placeholder="my-project" />
        <Folder />
        <div className="grid">
          <Choice
            name="profile"
            label="Profile"
            options={c.profiles}
            initial={profile}
          />
          <Choice
            name="agent"
            label="Agent"
            options={c.agents}
            initial={c.agents[0]}
          />
        </div>
        <fieldset className="create-resources">
          <legend>Resources and options</legend>
          <p>
            Leave fields blank to use defaults or keep previously saved sizes.
          </p>
          <Resources defaults={c.defaultSizing} />
          <div className="resource-options">
            <label>
              <input type="checkbox" name="diagnostics" defaultChecked />{" "}
              Capture guest diagnostics
            </label>
            <label>
              <input type="checkbox" name="nested" /> Enable nested
              virtualization
            </label>
          </div>
        </fieldset>
      </>
    ),
    action: (get) => {
      if (/^[.-]/.test(get("id")))
        throw Error("Start the name with a letter, digit or underscore.");
      return {
        kind: "create",
        id: get("id"),
        agent: get("agent"),
        profile: get("profile"),
        directory: get("directory"),
        nested: !!get("nested"),
        diagnostics: !!get("diagnostics"),
        ...resources(get),
      };
    },
  };
}
export function resize(id: string): Prompt {
  return {
    title: "Resize " + id,
    description:
      "Stop the sandbox first. Disks can only grow. Blank fields keep their current values.",
    content: <Resources />,
    submit: "Resize",
    action: (get) => {
      const sizes = resources(get);
      if (!Object.values(sizes).some(Boolean))
        throw Error("Enter at least one size.");
      return { kind: "resize", id, ...sizes };
    },
  };
}
export function destroy(id: string): Prompt {
  return {
    title: "Delete " + id + "?",
    description:
      "Tear down both VMs. By default, the sandbox record, CA, secrets and workspace disk stay on the host.",
    danger: true,
    submit: "Delete sandbox",
    content: (
      <>
        <label>
          <input name="forget" type="checkbox" /> Also erase the record, CA and
          sandbox secrets
        </label>
        <label>
          <input name="disk" type="checkbox" /> Also erase the workspace disk
          and its unsynced changes
        </label>
        <label>
          Type {id} to confirm
          <input name="confirm" required autoComplete="off" />
        </label>
      </>
    ),
    action: (get) => {
      if (get("confirm") !== id)
        throw Error("The sandbox name does not match.");
      return {
        kind: "delete",
        id,
        forget: !!get("forget"),
        deleteDisk: !!get("disk"),
      };
    },
  };
}
