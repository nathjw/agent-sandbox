package guest

import (
	"strings"
	"testing"
)

func TestForwardedSSH(t *testing.T) {
	address := "127.0.0.1:22123"
	if got := RenderSSHBlock("asb-test", address, "key"); !strings.Contains(got, "HostName 127.0.0.1\n    Port 22123\n") {
		t.Fatal(got)
	}
	if got := SSHOneLiner(address, "key"); !strings.HasSuffix(got, "-p 22123 agent@127.0.0.1") {
		t.Fatal(got)
	}
	if got := SSHOneLiner("192.0.2.1", "key"); !strings.HasSuffix(got, "6 agent@192.0.2.1") {
		t.Fatal(got)
	}
}
