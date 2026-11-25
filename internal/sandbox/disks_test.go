package sandbox

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	asb "asb"
)

func TestDiskPreparationResolvesRootAliasAndPropagatesGrowthErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest shell harness runs on Unix")
	}
	body, err := fs.ReadFile(asb.ArtifactFS(), "scripts/guest/prepare-disks.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, grow, resize string
		fail               bool
	}{
		{"grow", "exit 0", "exit 0", false},
		{"unchanged", "echo 'NOCHANGE: partition 1 is full'; exit 1", "exit 0", false},
		{"grow failure with exit one", "echo 'FAILED: cannot update partition'; exit 1", "exit 0", true},
		{"filesystem failure", "exit 0", "exit 1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			mocks := map[string]string{
				"findmnt":   "echo /dev/root",
				"readlink":  "test \"$2\" = /dev/root || exit 7; echo /dev/sda1",
				"lsblk":     "test \"$3\" = /dev/sda1 || exit 8; echo sda",
				"cat":       "test \"$1\" = /sys/class/block/sda1/partition || exit 9; echo 1",
				"growpart":  "test \"$1 $2\" = '/dev/sda 1' || exit 10; " + tc.grow,
				"resize2fs": "echo \"$*\" >> \"$DISK_TEST_LOG\"; " + tc.resize,
				"blkid":     "echo /dev/sdb",
				"mount":     "exit 0", "mountpoint": "exit 0", "chown": "exit 0",
			}
			for name, script := range mocks {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/bash\n"+script+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			fstab := filepath.Join(dir, "fstab")
			if err := os.WriteFile(fstab, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", string(body), "prepare-disks", "asb-data", filepath.Join(dir, "data"), fstab, filepath.Join(dir, "workspace"), "agent:agent")
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DISK_TEST_LOG="+log)
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fail {
				t.Fatalf("error=%v output=%s", err, out)
			}
			if !tc.fail {
				calls, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				if strings.TrimSpace(string(calls)) != "/dev/sda1\n/dev/sdb" {
					t.Fatalf("resized devices: %s", calls)
				}
			}
		})
	}
}
