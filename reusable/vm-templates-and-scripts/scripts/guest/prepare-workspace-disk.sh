#!/usr/bin/env bash
#
# prepare-workspace-disk.sh — one idempotent in-guest root pass that detects the attached data
# disk, formats it on first use, mounts it via a LABEL= fstab entry, lays out the workspace +
# Claude-state directories on it, and relocates the agent's ~/.claude onto the disk via a symlink.
#
# This replaces a host-rendered, string-substituted bash one-liner. Every environment-specific
# value (the disk label, the mount point, the on-disk dirs, the agent owner, even the fstab path)
# now arrives as a POSITIONAL argument so the script body carries NO hardcoded paths and the C#
# constants stay the single source of truth. The C# caller (WorkspaceDiskInitializer.PrepareAsync)
# owns those constants and hands them to `sudo bash -c <this body> prepare-workspace-disk <args>`;
# this file owns only the mechanics. Parameterising fstab_path also lets the integration tests
# point the fstab append at a temp file instead of the real /etc/fstab.
#
# Positional arguments (all required):
#   $1  disk_label        — ext4 label stamped on / probed for the data disk (prod: claude-data)
#   $2  mount_point       — where the data disk is mounted (prod: /data)
#   $3  fstab_path        — fstab file the LABEL= mount line is appended to (prod: /etc/fstab)
#   $4  workspace_dir     — on-disk root for cloned repos (prod: /data/workspace)
#   $5  claude_data_dir   — on-disk home for relocated Claude state (prod: /data/claude)
#   $6  agent_claude_path — the agent user's ~/.claude path, made a symlink (prod: /home/agent/.claude)
#   $7  agent_owner       — owner:group restored on the disk-backed paths (prod: agent:agent)
#
# why (hardware-validated):
#   * First-time disk detection: exclude the disk backing / and pick the lsblk TYPE=disk entry with
#     an EMPTY FSTYPE. This correctly picks the unformatted data disk and skips the sr0 cidata
#     CD-ROM (which is TYPE=rom, not disk) — so we never reformat the root disk or the cloud-init
#     CD-ROM.
#   * The blkid gate makes first-time-vs-reuse idempotent: when `blkid -L <label>` already resolves
#     the labelled filesystem we skip mkfs ENTIRELY, so re-running on an existing disk never
#     reformats (no data loss).
#   * Mount by LABEL= (never /dev/sdX, which is not stable across reboots / disk re-enumeration /
#     `multipass set disk`); the LABEL= entry survives a reboot and a disk resize.
#   * `nofail` keeps a missing disk from blocking boot; `0 2` are the standard dump/pass values for
#     a non-root ext4 filesystem.

set -euo pipefail

disk_label="$1"
mount_point="$2"
fstab_path="$3"
workspace_dir="$4"
claude_data_dir="$5"
agent_claude_path="$6"
agent_owner="$7"
# $8 use_data_disk — "disk" (default; Windows/Hyper-V attaches a dedicated VHDX data disk) or
# "rootfs" (macOS single-shared-bridge model: no second disk is attached, so the same /data layout
# is created on the root filesystem instead). In rootfs mode steps 1-2 (detect/format/mount a data
# disk) are skipped; the workspace + Claude-state layout (steps 3-5) is identical, so the repo clone
# and config push downstream are unaffected. Persistence across `vm rm` (the VHDX's purpose) is the
# documented macOS deferral — see MACOS.md.
use_data_disk="${8:-disk}"

# The LABEL= mount line is DERIVED here from the label + mount point (single source of truth) so the
# C# side does not also carry a copy that could drift. See the `nofail`/`0 2` rationale above.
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

    # 2. Mount at the mount point via a LABEL= fstab entry (survives reboot + multipass set disk).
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

# 3. Lay out the workspace + Claude-state directories on the disk.
mkdir -p "$workspace_dir" "$claude_data_dir"

# 4. Relocate ~agent/.claude onto the disk and symlink it back. If it already exists as a real
#    directory, move its contents across once; if it is already a symlink, just retarget.
if [ -e "$agent_claude_path" ] && [ ! -L "$agent_claude_path" ]; then
    cp -a "$agent_claude_path/." "$claude_data_dir/" 2>/dev/null || true
    rm -rf "$agent_claude_path"
    ln -sfn "$claude_data_dir" "$agent_claude_path"
else
    ln -sfn "$claude_data_dir" "$agent_claude_path"
fi

# 5. Restore ownership: the symlink itself, the mount point, and the disk-backed dirs.
chown -h "$agent_owner" "$agent_claude_path"
chown "$agent_owner" "$mount_point"
chown -R "$agent_owner" "$workspace_dir" "$claude_data_dir"
