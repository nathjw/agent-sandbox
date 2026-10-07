package sandbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

type fakePusher struct {
	pushes   []string
	exec     [][]string
	scripts  []string
	failPush string
}

func (f *fakePusher) PushText(ctx context.Context, content []byte, finalPath, mode, owner string) error {
	if f.failPush == finalPath {
		return fmt.Errorf("injected failure")
	}
	f.pushes = append(f.pushes, finalPath+" "+mode+" "+owner)
	return nil
}
func (f *fakePusher) Exec(ctx context.Context, argv []string, t timeoutDur) (int, string, string, error) {
	f.exec = append(f.exec, argv)
	return 0, "", "", nil
}
func (f *fakePusher) PushScript(ctx context.Context, scriptName string, args ...string) (int, string, string, error) {
	f.scripts = append(f.scripts, scriptName+"|"+strings.Join(args, "|"))
	return 0, "", "", nil
}

// §08 file table: paths/modes/owners + proxy content; htpdate flags exact.
// BOTH env cases pinned: curl ignores uppercase http_proxy for http:// URLs
// (CGI security); other tools read one case or the other — both cases must
// carry the gateway (2026-10-07).
func TestProxyEnvFiles(t *testing.T) {
	c := &Configurator{GatewayIP: "10.42.5.2"}
	files := c.proxyEnvFiles()
	want := map[string]struct{ mode, owner, contains string }{
		"/etc/environment":                                {"0644", "root:root", "http_proxy=http://10.42.5.2:3128"},
		"/etc/profile.d/proxy.sh":                         {"0755", "root:root", "export NO_PROXY=localhost,127.0.0.1"},
		"/etc/apt/apt.conf.d/95proxy":                     {"0644", "root:root", `Acquire::http::Proxy "http://10.42.5.2:3128";`},
		"/etc/skel/.npmrc":                                {"0644", "root:root", "cafile=/usr/local/share/ca-certificates/asb-ca.crt"},
		"/etc/pip.conf":                                   {"0644", "root:root", "proxy = http://10.42.5.2:3128"},
		"/etc/systemd/system/docker.service.d/proxy.conf": {"0644", "root:root", `Environment="HTTPS_PROXY=http://10.42.5.2:3128"`},
		"/home/agent/.docker/config.json":                 {"0644", "agent:agent", `"httpProxy":"http://10.42.5.2:3128"`},
		"/etc/systemd/system/asb-htpdate.service":         {"0644", "root:root", "htpdate -F -l -s -m 300 -M 900 -P 10.42.5.2:3128"},
	}
	if len(files) != len(want) {
		t.Fatalf("files = %d, want %d", len(files), len(want))
	}
	for _, f := range files {
		w, ok := want[f.path]
		if !ok {
			t.Errorf("unexpected file %s", f.path)
			continue
		}
		if f.mode != w.mode || f.owner != w.owner {
			t.Errorf("%s: mode=%s owner=%s, want %s %s", f.path, f.mode, f.owner, w.mode, w.owner)
		}
		if !strings.Contains(f.body, w.contains) {
			t.Errorf("%s body missing %q:\n%s", f.path, w.contains, f.body)
		}
	}
	// env files must carry BOTH cases (lowercase = curl for http://; uppercase
	// = the other convention-readers); NO_PROXY both cases too. Shape differs:
	// /etc/environment is bare KEY=value, profile.d/docker drop-in use exports/
	// Environment= assignments — assert on the bare key name in all shapes.
	bodyOf := func(path string) string {
		for _, f := range files {
			if f.path == path {
				return f.body
			}
		}
		return ""
	}
	for _, path := range []string{"/etc/environment", "/etc/profile.d/proxy.sh", "/etc/systemd/system/docker.service.d/proxy.conf"} {
		body := bodyOf(path)
		for _, want := range []string{"http_proxy=", "https_proxy=", "HTTP_PROXY=", "HTTPS_PROXY=", "no_proxy=", "NO_PROXY="} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q (both env cases required):\n%s", path, want, body)
			}
		}
	}
}

// htpdate exact flags (§08: hardware-validated; do not change).
func TestHtpdateUnitFlags(t *testing.T) {
	c := &Configurator{GatewayIP: "1.2.3.4"}
	unit := c.htpdateUnit()
	for _, want := range []string{
		"-F -l -s -m 300 -M 900 -P 1.2.3.4:3128",
		"https://api.anthropic.com https://github.com https://mcr.microsoft.com",
		"Restart=always", "RestartSec=30", "RuntimeMaxSec=900",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "-f ") {
		t.Error("htpdate -F is foreground; -f is the driftfile swallow (forbidden)")
	}
}

// Install order: mkdirs → files → daemon-reload → htpdate → docker (§08).
func TestApplyOrder(t *testing.T) {
	f := &fakePusher{}
	c := &Configurator{GatewayIP: "10.42.5.2", Guest: f}
	if err := c.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.exec) < 3 {
		t.Fatalf("exec calls = %d", len(f.exec))
	}
	if !strings.Contains(f.exec[0][3], "mkdir -p /etc/systemd/system/docker.service.d") {
		t.Errorf("mkdirs must be FIRST: %s", f.exec[0][3])
	}
	if !strings.Contains(f.exec[1][3], "daemon-reload") {
		t.Errorf("daemon-reload must precede unit restarts: %s", f.exec[1][3])
	}
	if !strings.Contains(f.exec[2][3], "enable --now asb-htpdate.service") {
		t.Errorf("htpdate enable: %s", f.exec[2][3])
	}
	if !strings.Contains(f.exec[3][3], "list-unit-files docker.service") {
		t.Errorf("docker presence check: %s", f.exec[3][3])
	}
	// all 8 files pushed
	if len(f.pushes) != 8 {
		t.Errorf("pushes = %d, want 8", len(f.pushes))
	}
}

// CA trust: push 0444 + update-ca-certificates.
func TestApplyCATrust(t *testing.T) {
	f := &fakePusher{}
	c := &Configurator{GatewayIP: "10.42.5.2", Guest: f}
	if err := c.ApplyCATrust(context.Background(), "CERTPEM"); err != nil {
		t.Fatal(err)
	}
	if f.pushes[0] != "/usr/local/share/ca-certificates/asb-ca.crt 0444 root:root" {
		t.Errorf("CA push: %s", f.pushes[0])
	}
	if !strings.Contains(f.exec[0][3], "update-ca-certificates") {
		t.Errorf("trust update: %s", f.exec[0][3])
	}
}

// Workspace disk prep: 5 positional args, root invocation (§08/M9).
func TestPrepWorkspaceDiskArgs(t *testing.T) {
	f := &fakePusher{}
	c := &Configurator{GatewayIP: "10.42.5.2", Guest: f}
	if err := c.PrepWorkspaceDisk(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.scripts[0] != "scripts/guest/prepare-workspace-disk.sh|asb-data|/data|/etc/fstab|/data/workspace|agent:agent" {
		t.Errorf("prep args: %s", f.scripts[0])
	}
}

func TestPushFailureSurfaces(t *testing.T) {
	f := &fakePusher{failPush: "/etc/pip.conf"}
	c := &Configurator{GatewayIP: "10.42.5.2", Guest: f}
	if err := c.Apply(context.Background()); err == nil || !strings.Contains(err.Error(), "/etc/pip.conf") {
		t.Errorf("push failure: %v", err)
	}
}
