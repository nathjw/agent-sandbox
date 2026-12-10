#!/usr/bin/env bash
#
# prepare-disks.sh — one idempotent in-guest root pass that grows the root disk to fill the
# clone VHDX, detects the attached data disk, formats it on first use, and mounts it via a
# LABEL= fstab entry. Per-workspace agent homes (/data/workspace/<name>/agent-home/) are
# created at workspace-provision time, NOT here.
#
# Every environment-specific value (the disk label, the mount point, the workspace dir, the
# agent owner, even the fstab path) arrives as a POSITIONAL argument so the script body carries
# NO hardcoded paths and the CLI constants (ASB-SPEC §constants) stay the single source of
# truth. The CLI owns those constants and hands them to
# `sudo bash -c <this body> prepare-disks <args>`; this file owns only the mechanics.
# Parameterising fstab_path also lets the integration tests point the fstab append at a temp
# file instead of the real /etc/fstab.
#
# Positional arguments (all required):
#   $1  disk_label        — ext4 label stamped on / probed for the data disk (prod: asb-data)
#   $2  mount_point       — where the data disk is mounted (prod: /data)
#   $3  fstab_path        — fstab file the LABEL= mount line is appended to (prod: /etc/fstab)
#   $4  workspace_dir     — on-disk root for cloned repos (prod: /data/workspace)
#   $5  agent_owner       — owner:group restored on the disk-backed paths (prod: agent:agent)
#
# why (hardware-validated):
#   * First-time disk detection: exclude the disk backing / and pick the lsblk TYPE=disk entry with
#     an EMPTY FSTYPE. This correctly picks the unformatted data disk and skips the sr0 cidata
#     CD-ROM (which is TYPE=rom, not disk) — so we never reformat the root disk or the cloud-init
#     CD-ROM.
#   * The blkid gate makes first-time-vs-reuse idempotent: when `blkid -L <label>` already resolves
#     the labelled filesystem we skip mkfs ENTIRELY, so re-running on an existing disk never
#     reformats (no data loss).
#   * Mount by LABEL= (never /dev/sdX, which is not stable across reboots / disk re-enumeration);
#     the LABEL= entry survives a reboot and a disk resize.
#   * `nofail` keeps a missing disk from blocking boot; `0 2` are the standard dump/pass values for
#     a non-root ext4 filesystem.

set -euo pipefail

disk_label="$1"
mount_point="$2"
fstab_path="$3"
workspace_dir="$4"
agent_owner="$5"

# The LABEL= mount line is DERIVED here from the label + mount point (single source of truth) so the
# CLI side does not also carry a copy that could drift. See the `nofail`/`0 2` rationale above.
fstab_line="LABEL=$disk_label $mount_point ext4 defaults,nofail 0 2"

# 0. Grow the ROOT partition + filesystem into the clone VHDX (grow-only, idempotent). The
#    template is built at the 15 GiB baseline and cloud-init grows sda1 to fill it AT TEMPLATE
#    BUILD only. Clones are SEEDLESS (finalize-template removed cloud-init state, so no
#    cloud-init module ever replays), while create-vm.ps1 re-maxes the differencing VHDX to the
#    sandbox size (default 50 GiB) — without this pass the root filesystem stays at the
#    template's ~14G on every fresh clone and fills (ENOSPC) as soon as provisioning writes
#    land (repo install, agent-home, tool caches; every shell tool also tmpdirs on /).
#    Derivation mirrors step 1's root-disk detection: resolve the SOURCE of /, its backing
#    disk via PKNAME, and the partition number from sysfs — no hardcoded device names, no new
#    CLI constants. sda1 is the LAST partition in table order (sda14/15/16 are the BIOS-boot /
#    EFI / kernel partitions sitting before it), so growpart can always extend it in place.
#    growpart is a NOCHANGE NO-OP when the partition already ends at the disk end —
#    template-sized clones and `vm resize` re-preps re-run this safely; resize2fs likewise
#    grows an online ext4 (mounted /) and is a no-op when already full-size. growpart exit
#    output identifies NOCHANGE on re-runs; other failures abort the pass.
#    Only a genuine failure aborts the prep (§22 fail-fast): a failed root grow on a fresh
#    50G clone is a provisioning defect that starves every later step. The device must be
#    passed as /dev/<name> — growpart rejects the bare sysfs name ("sda: does not exist").
    rootsrc="$(readlink -f "$(findmnt -no SOURCE /)")"
    rootdisk="$(lsblk -no PKNAME "$rootsrc")"
    partnum="$(cat "/sys/class/block/$(basename "$rootsrc")/partition")"
    grow_output="$(growpart "/dev/$rootdisk" "$partnum" 2>&1)" || {
        if [[ "$grow_output" != NOCHANGE:* ]]; then
            printf '%s\n' "$grow_output" >&2
            exit 1
        fi
    }
    resize2fs "$rootsrc"

# 1-2 guarded inline; the data disk is ALWAYS present (Hyper-V attaches the dedicated VHDX)
    # 1. First-time format: only when the labelled filesystem does not already exist. On the reuse
    #    path blkid resolves and we skip mkfs entirely (no data loss). The candidate disk is the
    #    TYPE=disk entry with an empty FSTYPE that is NOT the disk backing / — this skips the sr0
    #    cidata CD-ROM.
    if ! blkid -L "$disk_label" >/dev/null 2>&1; then
        rootsrc="$(readlink -f "$(findmnt -no SOURCE /)")"
        rootdisk="$(lsblk -no PKNAME "$rootsrc")"
        datadisk=""
        while read -r name type fstype; do
            if [ "$type" = "disk" ] && [ -z "$fstype" ] && [ "$name" != "$rootdisk" ]; then
                datadisk="$name"
                break
            fi
        done < <(lsblk -drno NAME,TYPE,FSTYPE)
        if [ -z "$datadisk" ]; then
            echo "prepare-disks: no unformatted data disk found (root disk: $rootdisk)" >&2
            exit 1
        fi
        mkfs.ext4 -q -L "$disk_label" "/dev/$datadisk"
    fi

    # 2. Mount at the mount point via a LABEL= fstab entry (survives reboot + disk resize).
    mkdir -p "$mount_point"
    if ! grep -qF "$fstab_line" "$fstab_path"; then
        echo "$fstab_line" >> "$fstab_path"
    fi
    mount -a
    mountpoint -q "$mount_point"

# 3. Lay out the workspace root on the disk. Per-workspace agent homes
#    (/data/workspace/<name>/agent-home/) are created at workspace-provision time, NOT here.
mkdir -p "$workspace_dir"

# 3b. Grow the filesystem into a resized VHDX (vm resize --workspace-disk): grow-only and
#     idempotent — resize2fs on an already-full ext4 is a no-op, so this runs at every prep.
resize2fs "$(blkid -L "$disk_label")"

# 4. Restore ownership of the mount point and the workspace root.
chown "$agent_owner" "$mount_point"
chown -R "$agent_owner" "$workspace_dir"
