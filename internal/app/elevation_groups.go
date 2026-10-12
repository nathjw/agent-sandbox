// The pure core of the Linux elevation check, shared by every non-Windows
// build (the linux-kvm plan §6: libvirt group membership IS the access
// model — `elevation_windows.go`'s elevated-token/ Hyper-V-Admins check has
// no counterpart; a libvirt-group user talks to qemu:///system without any
// privileged token). Kept build-tag-free so the membership matrix is
// testable from any host: the group→name LOOKUP is injected, this file only
// matches.
package app

import "strings"

// libvirtGroupName is the Unix group the installer joins the user into
// (plan §6: effective user in the `libvirt` group ⇒ Elevated() true, so the
// verbs' guard reaches its exit-5 path only for genuinely unprivileged
// users).
const libvirtGroupName = "libvirt"

// isLibvirtMember reports whether any of the gid strings resolves to the
// libvirt group. lookup maps a gid to its group NAME (os/user's
// LookupGroupId shape, narrowed to the name); lookup failures (a deleted
// group, a numeric gid with no name) are skipped, not fatal — one broken
// entry must not mask a good one. Match is exact: Unix group names are
// case-sensitive and the group is lowercase.
func isLibvirtMember(gids []string, lookup func(string) (string, error)) bool {
	for _, gid := range gids {
		name, err := lookup(gid)
		if err != nil {
			continue
		}
		if strings.TrimSpace(name) == libvirtGroupName {
			return true
		}
	}
	return false
}
