//go:build linux

// The Linux elevation check (linux-kvm plan §6): the effective user is
// "elevated" for asb purposes when they are a member of the libvirt group —
// that membership is exactly what qemu:///system access requires (plan §9.1:
// no session daemon, no sudo, no privileged token). A false result drives
// the verbs' existing guard to its exit-5 path unchanged.
package app

import (
	"os"
	"os/user"
	"strconv"
)

// elevatedToken reports libvirt-group membership of the effective user:
// the supplementary groups (getgroups(2)) PLUS the primary gid — getgroups
// does not report the primary group, and a user whose PRIMARY group is
// libvirt is equally privileged.
func elevatedToken() bool {
	gids := []string{}
	if groups, err := os.Getgroups(); err == nil {
		for _, g := range groups {
			gids = append(gids, strconv.Itoa(g))
		}
	}
	if u, err := user.Current(); err == nil && u.Gid != "" {
		gids = append(gids, u.Gid)
	}
	return isLibvirtMember(gids, lookupGroupName)
}

// lookupGroupName adapts os/user.LookupGroupId to the pure helper's
// name-returning shape.
func lookupGroupName(gid string) (string, error) {
	g, err := user.LookupGroupId(gid)
	if err != nil {
		return "", err
	}
	return g.Name, nil
}
