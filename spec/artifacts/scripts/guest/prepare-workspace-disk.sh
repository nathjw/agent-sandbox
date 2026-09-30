#!/usr/bin/env bash
#
# prepare-workspace-disk.sh — one idempotent in-guest root pass that detects the attached data
# disk, formats it on first use, and mounts it via a LABEL= fstab entry. Per-workspace agent
# homes (/data/workspace/<name>/agent-home/) are created at workspace-provision time, NOT here.
#
# Every environment-specific value (the disk label, the mount point, the workspace dir, the
# agent owner, even the fstab path) arrives as a POSITIONAL argument so the script body carries
# NO hardcoded paths and the CLI constants (ASB-SPEC §constants) stay the single source of
# truth. The CLI owns those constants and hands them to
# `sudo bash -c <this body> prepare-workspace-disk <args>`; this file owns only the mechanics.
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
# $6 use_data_disk — "disk" (default; Hyper-V attaches a dedicated VHDX data disk) or
# "rootfs" (single-disk model: no second disk is attached, so the same /data layout is created on
# the root filesystem instead). In rootfs mode steps 1-2 (detect/format/mount a data disk) are
# skipped; the workspace layout is identical.
use_data_disk="${6:-disk}"

# The LABEL= mount line is DERIVED here from the label + mount point (single source of truth) so the
# CLI side does not also carry a copy that could drift. See the `nofail`/`0 2` rationale above.
fstab_line="LABEL=$disk_label $mount_point ext4 defaults,nofail 0 2"

if [ "$use_data_disk" = "disk" ]; then
    # 1. First-time format: only when the labelled filesystem does not already exist. On the reuse
    #    path blkid resolves and we skip mkfs entirely (no data loss). The candidate disk is the
    #    TYPE=disk entry with an empty FSTYPE that is NOT the disk backing / — this skips the sr0
    #    cidata CD-ROM.
    if ! blkid -L "$disk_label" >/dev/null 2>&1; then
        rootsrc="$(findmnt -no SOURCE /)"
        rootdisk="$(lsblk -no PKNAME "$rootsrc")"
        datadisk=""
        while read -r name type fstype; do
            if [ "$type" = "disk" ] && [ -z "$fstype" ] && [ "$name" != "$rootdisk" ]; then
                datadisk="$name"
                break
            fi
        done < <(lsblk -drno NAME,TYPE,FSTYPE)
        if [ -z "$datadisk" ]; then
            echo "workspace-disk-prep: no unformatted data disk found (root disk: $rootdisk)" >&2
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
else
    # rootfs mode (macOS): no dedicated data disk to detect/format/mount — /data lives on the root
    # filesystem. Just ensure the mount-point directory exists; steps 3-5 below lay out the identical
    # workspace + Claude-state structure on it. No fstab entry, no mkfs, no mount.
    mkdir -p "$mount_point"
fi

# 3. Lay out the workspace root on the disk. Per-workspace agent homes
#    (/data/workspace/<name>/agent-home/) are created at workspace-provision time, NOT here.
mkdir -p "$workspace_dir"

# 3b. Grow the filesystem into a resized VHDX (vm resize --workspace-disk): grow-only and
#     idempotent — resize2fs on an already-full ext4 is a no-op, so this runs at every prep.
#     Only meaningful on a MOUNTED filesystem (device form via the LABEL mount, not /dev/sdX).
if [ "$use_data_disk" = "disk" ]; then
    resize2fs "$mount_point" 2>/dev/null || true
fi

# 4. Restore ownership of the mount point and the workspace root.
chown "$agent_owner" "$mount_point"
chown -R "$agent_owner" "$workspace_dir"
