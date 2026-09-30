# ASB-SPEC-19: Workspace Disks (DEFERRED — design kept for post-v1)

The persistent workspace VHDX (`~/.agent-sbx/workspaces/<id>.vhdx`, dynamic, SCSI-attached,
labelled `asb-data`, mounted `/data`) survives `vm delete` by default. Core verbs already handle
create/attach/prep (§create-pipeline, §vm-factory); this spec adds management + recovery.

## `vm disk list [--json]` (deferred)

Scan `~/.agent-sbx/workspaces/*.vhdx` + sizes; classify attached (a live sandbox state
references the path) vs orphaned. Table: id, size, attached-to/orphaned.

## `vm disk rm <id> [--force]` / `vm disk prune [--force]` (deferred)

- rm: refuse when attached to a live sandbox; confirm (or `--force`); delete file.
- prune: single confirmation listing count/ids/total size; best-effort per disk.

## `vm recover <id> [--unmount]` (deferred)

- Requires WSL2 (`wsl --install` hint when missing); usually needs an elevated shell
  (`wsl --mount` requirement).
- `wsl --mount --vhd <path> --type ext4` (NO `--partition`); the disk appears in WSL;
  `--unmount` releases (`wsl --unmount <path>`).
- Refuses a disk attached to a LIVE sandbox (corruption risk) — for a running sandbox use
  `vm code`/`vm mount`. No live state = allowed (the whole point: orphan recovery).

## Adopt/reuse semantics (already in v1 via create)

Adoption is IMPLICIT: `vm new` on an id with an existing VHDX adopts it automatically (no
prompt, no flags — §create-pipeline pre-flight). A fresh disk for an occupied id requires
deleting the disk first (`vm delete --delete-disk`, or the deferred `vm disk` group).
