# ASB-SPEC-19: Workspace Disks (DEFERRED — design kept for post-v1)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

The persistent workspace VHDX (`~/.asb/workspaces/<id>.vhdx`, dynamic, SCSI-attached,
labelled `asb-data`, mounted `/data`) survives `vm delete` by default. Core verbs already handle
create/attach/prep (§create-pipeline, §vm-factory); this spec adds management. There is NO
recovery/mount verb — orphaned disks are managed as files (delete via the deferred `vm disk`
group; the VHDX is ext4 and can be mounted by any tool if ever needed).

## `vm disk list [--json]` (deferred)

Scan `~/.asb/workspaces/*.vhdx` + sizes; classify attached (a live sandbox's `state.workspaceDisk.path` references the file) vs
orphaned. Table: id, size, attached-to/orphaned.

## `vm disk rm <id> [--force]` / `vm disk prune [--force]` (deferred)

- rm: refuse when attached to a live sandbox; confirm (or `--force`); delete file.
- prune: single confirmation listing count/ids/total size; best-effort per disk.

