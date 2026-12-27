package tailnet

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrivateBootstrap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "input")
	for _, key := range []string{"", "tskey-auth-", "tskey-auth-example\nextra", "test", "tskey-auth-example\n"} {
		if err := os.WriteFile(path, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := bootstrap(path)
		if key == "tskey-auth-example\n" {
			if err != nil || string(got) != key {
				t.Fatal("private key rejected")
			}
		} else if err == nil {
			t.Fatal("accepted invalid key")
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrap(path); err == nil {
		t.Fatal("accepted public input")
	}
}
