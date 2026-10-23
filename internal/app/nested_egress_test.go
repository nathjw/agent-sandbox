package app

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDetectNestedEgressNormalHost pins the unchanged default: a host with no
// proxy in its environment is NOT nested, so nothing chains and a sandbox
// behaves exactly as before.
func TestDetectNestedEgressNormalHost(t *testing.T) {
	for _, k := range []string{"ASB_PARENT_PROXY", "https_proxy", "HTTPS_PROXY", "http_proxy", "HTTP_PROXY"} {
		t.Setenv(k, "")
	}
	// Point the /etc/environment fallback at an empty temp file so a real
	// /etc/environment on the test host cannot make this test lie.
	tmp := filepath.Join(t.TempDir(), "environment")
	if err := os.WriteFile(tmp, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	envFileOverrideForTests = tmp
	t.Cleanup(func() { envFileOverrideForTests = "" })

	if ne := detectNestedEgress(); ne.Enabled() {
		t.Fatalf("normal host reported nested: %+v", ne)
	}
}

// TestDetectNestedEgressFromEnv pins the sandbox case: the proxy create pushes
// into the guest's environment IS the parent, and its host is also the DNS
// resolver that is actually reachable from inside.
func TestDetectNestedEgressFromEnv(t *testing.T) {
	t.Setenv("ASB_PARENT_PROXY", "http://10.42.2.2:3128")
	t.Setenv("ASB_PARENT_PROXY_CA", "")
	t.Setenv("ASB_PARENT_DNS", "")
	ne := detectNestedEgress()
	if !ne.Enabled() {
		t.Fatal("explicit ASB_PARENT_PROXY not detected")
	}
	if ne.ParentHost != "10.42.2.2" || ne.ParentPort != 3128 {
		t.Errorf("parent = %s:%d, want 10.42.2.2:3128", ne.ParentHost, ne.ParentPort)
	}
	if len(ne.DNSUpstreams) != 1 || ne.DNSUpstreams[0] != "10.42.2.2" {
		t.Errorf("dns upstreams = %v, want [10.42.2.2] (the public resolvers are unreachable inside)", ne.DNSUpstreams)
	}
}

// TestDetectNestedEgressFromEnvironmentFile pins the fallback: a non-login
// shell may never have sourced /etc/environment, but the file is where create
// bakes the proxy — detection must still work.
func TestDetectNestedEgressFromEnvironmentFile(t *testing.T) {
	for _, k := range []string{"ASB_PARENT_PROXY", "https_proxy", "HTTPS_PROXY", "http_proxy", "HTTP_PROXY"} {
		t.Setenv(k, "")
	}
	tmp := filepath.Join(t.TempDir(), "environment")
	body := "http_proxy=http://10.42.9.2:3128\nhttps_proxy=http://10.42.9.2:3128\n"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	envFileOverrideForTests = tmp
	t.Cleanup(func() { envFileOverrideForTests = "" })

	ne := detectNestedEgress()
	if ne.ParentHost != "10.42.9.2" {
		t.Fatalf("file fallback: parent = %q, want 10.42.9.2", ne.ParentHost)
	}
}

// TestDetectNestedEgressExplicitDNS pins the escape hatch for hosts whose
// resolver is not the proxy host.
func TestDetectNestedEgressExplicitDNS(t *testing.T) {
	t.Setenv("ASB_PARENT_PROXY", "http://10.42.2.2:3128")
	t.Setenv("ASB_PARENT_DNS", "10.42.2.2, 10.42.2.3")
	ne := detectNestedEgress()
	want := []string{"10.42.2.2", "10.42.2.3"}
	if len(ne.DNSUpstreams) != len(want) {
		t.Fatalf("dns = %v, want %v", ne.DNSUpstreams, want)
	}
	for i := range want {
		if ne.DNSUpstreams[i] != want[i] {
			t.Errorf("dns[%d] = %q, want %q", i, ne.DNSUpstreams[i], want[i])
		}
	}
}
