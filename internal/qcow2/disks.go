// Package qcow2 manages image chains shared by the QEMU and libvirt providers.
package qcow2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"asb/internal/virt"
)

// Store invokes the provider’s qemu-img runner.
type Store struct {
	Run func(context.Context, ...string) (string, error)
}

// PrepareBaseDisk materialises the backend's base disk at dst (virt.Provider
// contract: conversion ONLY — download + SHA256 verify of the source stay
// with the caller).
//
// Two source shapes:
//   - qcow2 (Ubuntu's cloud image): a PLAIN COPY. io.Copy of the verified bytes
//     preserves them hash-stable and needs no spawn.
//   - anything else (Kali ships a raw disk.raw inside a tar.xz): `qemu-img
//     convert -O qcow2`, which also keeps the image sparse — copying a 12 GiB
//     raw disk would materialise every zero byte.
//
// os.Chmod 0444 marks the result read-only (backing files must stay read-only
// + path-stable; on the libvirt host the dir pool's DAC is managed by
// libvirt's storage layer).
//
// An existing dst is REFUSED (error, never a silent overwrite) — the caller
// owns the .tmp→rename promotion discipline, same as the Hyper-V backend.
// dst's parent dir must exist (the virt.VMSpec.DiskPath convention): the
// caller owns the layout, the provider stays side-effect-free.
func (s *Store) PrepareBaseDisk(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("refusing to overwrite existing base disk %s (delete it first — the verified bytes must not be clobbered)", dst)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("base disk %s: %w", dst, err)
	}
	if !isQCow2(src) {
		return s.convertBaseToQcow2(ctx, src, dst)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("base disk copy: %w", err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("base disk copy: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst) // don't leave a half-written base behind
		return fmt.Errorf("base disk copy %s → %s: %w", src, dst, err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("base disk copy %s → %s: %w", src, dst, err)
	}
	if err := os.Chmod(dst, 0o444); err != nil {
		return fmt.Errorf("base disk %s: marking read-only failed: %w", dst, err)
	}
	return nil
}

// isQCow2 sniffs the qcow2 magic ("QFI\xfb") at offset 0 — a spawn-free format
// check, so the verified-qcow2 copy path stays free of qemu-img invocations.
// An unreadable file is reported as not-qcow2 (the caller's convert then fails
// loudly with qemu-img's own diagnosis).
func isQCow2(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return magic == [4]byte{'Q', 'F', 'I', 0xfb}
}

// convertBaseToQcow2 converts a non-qcow2 base image (Kali's raw disk) into a
// sparse qcow2 base disk, then marks it read-only. A plain copy would
// materialise every zero byte of a 12 GiB raw disk.
func (s *Store) convertBaseToQcow2(ctx context.Context, src, dst string) error {
	if _, err := s.Run(ctx, "convert", "-O", "qcow2", src, dst); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("base disk convert %s → %s: %w", src, dst, err)
	}
	if err := os.Chmod(dst, 0o444); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("base disk %s: marking read-only failed: %w", dst, err)
	}
	return nil
}

// qemuImgInfoJSON is the slice of `qemu-img info --output=json` this backend
// reads: virtual-size (the virtual/MAXIMUM size in bytes) and the raw
// backing-filename recording (possibly relative to the image's directory).
type qemuImgInfoJSON struct {
	VirtualSize     int64  `json:"virtual-size"`
	BackingFilename string `json:"backing-filename"`
}

// DiskInfo returns VirtualSize + Parent for each queried path (virt.Provider
// contract: paths the backend cannot resolve are ABSENT from the map).
//
// DEVIATION from the interface comment's "all paths in ONE query": qemu-img
// takes exactly ONE image per invocation — no batching flag exists — so
// this loop pays ONE INVOCATION PER PATH
// (libvirt has no spawn cost).
//
// The stat comes FIRST to keep the two failure modes apart: a missing/
// unresolvable path is silently ABSENT (the sweep queries clones that
// may be gone — it must not fail the batch), while a qemu-img FAILURE (or
// unparseable output) on an EXISTING path is a loud error — a silently-
// wrong empty map would defeat the DeleteCloneDisk/ResizeDisk guards.
//
// Parent is the recorded backing-filename RESOLVED to an absolute path:
// relative recordings ride the image's own directory (resolveBackingPath).
func (s *Store) DiskInfo(ctx context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	res := map[string]virt.DiskInfo{}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		out, err := s.Run(ctx, "info", "--output=json", p)
		if err != nil {
			return nil, fmt.Errorf("qemu-img info %s: %w", p, err)
		}
		var raw qemuImgInfoJSON
		if err := json.Unmarshal([]byte(out), &raw); err != nil {
			return nil, fmt.Errorf("qemu-img info %s: unparseable JSON: %w", p, err)
		}
		res[p] = virt.DiskInfo{
			VirtualSize: raw.VirtualSize,
			Parent:      resolveBackingPath(p, raw.BackingFilename),
		}
	}
	return res, nil
}

// resolveBackingPath resolves a qcow2's recorded backing-filename to an
// absolute host path: qemu-img records RELATIVE names relative to the
// image's own directory, absolute recordings pass through cleaned.
func resolveBackingPath(imagePath, backing string) string {
	if backing == "" {
		return ""
	}
	if filepath.IsAbs(backing) {
		return filepath.Clean(backing)
	}
	return filepath.Clean(filepath.Join(filepath.Dir(imagePath), backing))
}

// ResizeDisk grows one disk to sizeBytes (grow-only). CONTRACT
// (virt.Provider): a shrink must error, never silently shrink — the guard
// mirrors hyperv's ResizeDisk (Resize-VHD WOULD shrink, and
// qemu-img resize behaves the same WITHOUT --shrink, so the explicit
// DiskInfo-based guard is enforced here too — one extra spawn on this rare
// interactive verb is the price of the contract). The resize argv is the
// ABSOLUTE size, not +N: idempotent and matching Resize-VHD -SizeBytes
// semantics.
//
// A path DiskInfo cannot resolve (missing file, info failure) falls through
// to qemu-img resize's own loud failure — hyperv parity ("a size Get-VHD
// cannot resolve falls through to Resize-VHD's native loud failure").
func (s *Store) ResizeDisk(ctx context.Context, path string, sizeBytes int64) error {
	if infos, err := s.DiskInfo(ctx, path); err == nil {
		if info, ok := infos[path]; ok && sizeBytes < info.VirtualSize {
			return fmt.Errorf("refusing to shrink %s to %d bytes: current virtual size is %d - disks are grow-only",
				path, sizeBytes, info.VirtualSize)
		}
	}
	_, err := s.Run(ctx, "resize", path, strconv.FormatInt(sizeBytes, 10))
	return err
}

// DeleteCloneDisk removes a clone disk under the PARENT GUARD (parent must
// be a template qcow2 under templateDir
// — guard identical to DeleteCloneVhdx): the clone's RESOLVED backing path
// must name a LIVE template disk under templateDir before os.Remove (the
// throw texts are part of the contract); the prefix test is containedIn's
// CLEANED,
// separator-aware match so "…/templates" can never admit "…/templates-evil".
//
// A missing clone is a benign no-op (teardown-sandbox.ps1's `if (-not $vhd)
// { return }`), keeping the delete verb idempotent.
func (s *Store) DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error {
	if _, err := os.Stat(clonePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("delete clone disk %s: %w", clonePath, err)
	}
	out, err := s.Run(ctx, "info", "--output=json", clonePath)
	if err != nil {
		return fmt.Errorf("qemu-img info %s: %w", clonePath, err)
	}
	var raw qemuImgInfoJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return fmt.Errorf("qemu-img info %s: unparseable JSON: %w", clonePath, err)
	}
	parent := resolveBackingPath(clonePath, raw.BackingFilename)
	if parent == "" {
		return fmt.Errorf("refusing to delete %s: not a differencing disk (no parent)", clonePath)
	}
	if !containedIn(parent, templateDir) {
		return fmt.Errorf("refusing to delete %s: parent %s is not a template disk under %s",
			clonePath, parent, templateDir)
	}
	if fi, err := os.Stat(parent); err != nil {
		return fmt.Errorf("refusing to delete %s: parent %s is not a live template disk under %s: %w",
			clonePath, parent, templateDir, err)
	} else if fi.IsDir() {
		// A directory under templateDir is not a template disk — hyperv's
		// -contains match enumerates FILES only (Get-ChildItem); keep the
		// port exactly as strict.
		return fmt.Errorf("refusing to delete %s: parent %s is not a live template disk under %s (it is a directory)",
			clonePath, parent, templateDir)
	}
	return os.Remove(clonePath)
}

// containedIn reports whether path lies under dir — computed on CLEANED
// paths with a SEPARATOR-AWARE prefix (filepath.Clean + trailing-separator
// HasPrefix), never a raw string prefix: raw matching would admit a sibling
// directory spelled with the templateDir as a prefix ("templates-evil"),
// which is exactly the traversal edge the DeleteCloneDisk guard closes.
func containedIn(path, dir string) bool {
	path = filepath.Clean(path)
	dir = filepath.Clean(dir)
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(path, dir)
}
