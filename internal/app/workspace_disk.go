package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Managed publishers and ordinary sandboxes can both use ao-<hostname>.
// Keep the disk role beside the disk, outside the tree removed by --forget.
// The marker contains no credentials and never authorizes a publisher bind.
func needsDiskRole(path string) bool {
	return strings.HasPrefix(strings.ToLower(filepath.Base(path)), "ao-")
}

func diskRole(publisher bool) string {
	if publisher {
		return "publisher\n"
	}
	return "workspace\n"
}

func checkDiskRole(path string, publisher, bound bool) error {
	if !needsDiskRole(path) {
		return nil
	}
	marker := path + ".asb-role"
	info, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		if bound {
			return nil
		}
		// An unmarked orphan in the publisher namespace could contain a
		// private node from an older installation.
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		return fmt.Errorf("unknown workspace disk role at %s, restore the original ASB state", path)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(len(diskRole(publisher))) {
		return fmt.Errorf("invalid workspace disk reservation at %s", marker)
	}
	role, err := os.ReadFile(marker)
	if err != nil {
		return err
	}
	if string(role) != diskRole(publisher) {
		return fmt.Errorf("cannot share workspace disk %s between a publisher and an ordinary sandbox", path)
	}
	return nil
}

// Exclusive creation prevents a competing clone from replacing a reservation.
// A partial or malformed marker blocks both roles.
func reserveDiskRole(path string, publisher bool) error {
	if !needsDiskRole(path) {
		return nil
	}
	f, err := os.OpenFile(path+".asb-role", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		return checkDiskRole(path, publisher, true)
	}
	if err != nil {
		return err
	}
	if _, err = f.WriteString(diskRole(publisher)); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func removeWorkspaceDisk(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if needsDiskRole(path) {
		if err := os.Remove(path + ".asb-role"); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
