package vmfactory

import (
	"os/exec"
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"
	"gopkg.in/yaml.v3"
)

func TestDotnetToolInstallRetries(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash unavailable")
	}
	rendered, _, err := ExpandTemplate(asb.ArtifactFS(), state.ImageKeySandbox, imageTemplates[state.ImageKeySandbox], proofPubkey, "libvirt")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Runcmd []any `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, entry := range doc.Runcmd {
		argv, ok := entry.([]any)
		if !ok || len(argv) != 7 {
			continue
		}
		body, _ := argv[6].(string)
		if strings.Contains(body, "install_tool powershell") {
			if argv[0] != "sudo" || argv[1] != "-u" || argv[2] != "agent" || argv[3] != "-H" || argv[4] != "bash" || argv[5] != "-lc" {
				t.Fatalf("unexpected installer argv: %v", argv[:6])
			}
			script = body
		}
	}
	if script == "" {
		t.Fatal("missing argv-form tool installer")
	}
	for _, failAlways := range []bool{false, true} {
		t.Run(map[bool]string{false: "transient", true: "persistent"}[failAlways], func(t *testing.T) {
			prelude := `attempts=0
dotnet() {
 echo "dotnet $*"
 if [ "$1" = --info ]; then return 0; fi
 if [ "$4" = powershell ]; then
  test "$5" = --version && test "$6" = '7.6.*' || return 99
  attempts=$((attempts + 1))
  if [ "$attempts" -le 2 ] || [ "$FAIL_ALWAYS" = true ]; then return 1; fi
 fi
}
sleep() { echo "sleep $1"; }
pwsh() { echo pwsh-verified; }
`
			cmd := exec.Command("bash", "-c", prelude+script)
			cmd.Env = append(cmd.Environ(), "FAIL_ALWAYS="+map[bool]string{false: "false", true: "true"}[failAlways])
			out, err := cmd.CombinedOutput()
			if (err != nil) != failAlways {
				t.Fatalf("err=%v output=%s", err, out)
			}
			s := string(out)
			wantAttempts := 3
			if failAlways {
				wantAttempts = 4
			}
			if strings.Count(s, "dotnet tool install -g powershell --version 7.6.*") != wantAttempts || strings.Count(s, "dotnet tool install -g csharpier") != 1 {
				t.Fatalf("unexpected attempts:\n%s", s)
			}
			for _, want := range []string{"attempt 1 failed; retrying in 10s", "attempt 2 failed; retrying in 20s", "sleep 10", "sleep 20"} {
				if !strings.Contains(s, want) {
					t.Errorf("missing %q:\n%s", want, s)
				}
			}
			if strings.Contains(s, "pwsh-verified") == failAlways {
				t.Errorf("verification must only run after successful installs:\n%s", s)
			}
		})
	}
}
