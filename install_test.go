package asb

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Run only each installer's freshness function against a temporary checkout.
// Never execute the installation steps (packages, groups, registry or copies).
func TestInstallerFreshness(t *testing.T) {
	installers := []struct {
		name, shell, source, declaration, binary, harness string
		args                                              []string
	}{
		{
			name: "linux", shell: "bash", source: "install.sh",
			declaration: "bin_is_stale() {", binary: "bin/asb", harness: "check.sh",
			args: []string{"-c", `set -euo pipefail
SCRIPT_DIR="$1"
BIN_SRC="$SCRIPT_DIR/bin/asb"
source "$SCRIPT_DIR/check.sh"
if bin_is_stale; then printf stale; else printf current; fi`, "--"},
		},
		{
			name: "windows", shell: "pwsh", source: "install.ps1",
			declaration: "function Test-BinStale {", binary: "bin/asb.exe", harness: "check.ps1",
			args: []string{"-NoProfile", "-NonInteractive", "-File"},
		},
	}
	for _, installer := range installers {
		t.Run(installer.name, func(t *testing.T) {
			if installer.name == "linux" && runtime.GOOS == "windows" {
				t.Skip("Linux installer requires a POSIX host")
			}
			shell, err := exec.LookPath(installer.shell)
			if err != nil {
				t.Skipf("%s not available", installer.shell)
			}
			harness := installerFunction(t, installer.source, installer.declaration)
			if installer.name == "windows" {
				harness = `$ErrorActionPreference = 'Stop'
$srcExe = Join-Path $PSScriptRoot 'bin/asb.exe'
` + harness +
					"if (Test-BinStale) { 'stale' } else { 'current' }\n"
			}
			cases := []struct {
				name, newer string
				missing     bool
				want        string
			}{
				{name: "up_to_date", want: "current"},
				{name: "missing_binary", missing: true, want: "stale"},
				{name: "newer_guest_script", newer: "assets/scripts/guest/setup.sh", want: "stale"},
				{name: "newer_template", newer: "assets/sandbox-template.user-data.yaml.template", want: "stale"},
				{name: "newer_cloud_init", newer: "assets/cloud-init/packages.yaml", want: "stale"},
				{name: "newer_command", newer: "cmd/asb/main.go", want: "stale"},
				{name: "newer_internal_source", newer: "internal/app/app.go", want: "stale"},
				{name: "newer_root_source", newer: "artifacts_embed.go", want: "stale"},
				{name: "newer_module", newer: "go.mod", want: "stale"},
				{name: "newer_module_checksums", newer: "go.sum", want: "stale"},
				{name: "newer_archived_notes", newer: "docs/archive/TASKS.md", want: "current"},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					root := filepath.Join(t.TempDir(), "checkout with spaces")
					files := []string{installer.binary, "cmd/asb/main.go", "internal/app/app.go", "go.mod", "go.sum", "artifacts_embed.go",
						"assets/scripts/guest/setup.sh", "assets/sandbox-template.user-data.yaml.template",
						"assets/cloud-init/packages.yaml", "docs/archive/TASKS.md"}
					for _, name := range files {
						path := filepath.Join(root, filepath.FromSlash(name))
						if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte("fixture\n"), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					harnessPath := filepath.Join(root, installer.harness)
					if err := os.WriteFile(harnessPath, []byte(harness), 0o644); err != nil {
						t.Fatal(err)
					}
					old := time.Unix(1600000000, 0)
					// Age directories too: find considers their timestamps, so a
					// fresh parent must not mask the missing asset-file check.
					if err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
						if err != nil {
							return err
						}
						return os.Chtimes(path, old, old)
					}); err != nil {
						t.Fatal(err)
					}
					binary := filepath.Join(root, filepath.FromSlash(installer.binary))
					built := old.Add(time.Hour)
					if err := os.Chtimes(binary, built, built); err != nil {
						t.Fatal(err)
					}
					if tc.missing {
						if err := os.Remove(binary); err != nil {
							t.Fatal(err)
						}
					}
					if tc.newer != "" {
						newer := built.Add(time.Hour)
						if err := os.Chtimes(filepath.Join(root, filepath.FromSlash(tc.newer)), newer, newer); err != nil {
							t.Fatal(err)
						}
					}
					args := append([]string{}, installer.args...)
					if installer.name == "linux" {
						args = append(args, root)
					} else {
						args = append(args, harnessPath)
					}
					out, err := exec.Command(shell, args...).CombinedOutput()
					if err != nil {
						t.Fatalf("freshness check failed: %v\n%s", err, out)
					}
					if got := strings.TrimSpace(string(out)); got != tc.want {
						t.Fatalf("freshness = %q, want %q", got, tc.want)
					}
				})
			}
		})
	}
}

// Extract the function up to its unindented closing brace. Tests never run
// installation steps or access the real scheduler.
func installerFunction(t *testing.T, file, declaration string) string {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(strings.ReplaceAll(string(source), "\r\n", "\n"), declaration+"\n")
	if !ok {
		t.Fatalf("missing %s in %s", declaration, file)
	}
	body, _, ok = strings.Cut(body, "\n}\n")
	if !ok {
		t.Fatalf("unterminated function in %s", file)
	}
	return declaration + "\n" + body + "\n}\n"
}

// Exercise the actual download functions with fixture responses. The host
// package manager, registry and installation directories stay untouched.
func TestReleaseDownload(t *testing.T) {
	for _, platform := range []string{"linux", "darwin", "windows"} {
		t.Run(platform, func(t *testing.T) {
			shell := "bash"
			if platform == "windows" {
				shell = "pwsh"
			}
			if shell == "bash" && runtime.GOOS == "windows" {
				t.Skip("Linux installer")
			}
			if _, err := exec.LookPath(shell); err != nil {
				t.Skip(err)
			}
			script := ""
			args := []string{}
			if shell == "bash" {
				script = installerFunction(t, "install.sh", "github_digest() {") + installerFunction(t, "install.sh", "download_release() {") + `
set -euo pipefail
die() { echo "$*" >&2; exit 1; }
step() { :; }
BIN_SRC="$PWD/download"
curl() {
    case "$*" in
        *"/releases/tags/v1.2.3") printf '{"immutable":true,"draft":false,"prerelease":false,"tag_name":"v1.2.3","assets":[{"name":"asb-linux-amd64","state":"uploaded","digest":"sha256:%s"}]}' "$GITHUB_HASH";;
        *"/latest/download/VERSION") echo "$TAG";;
        *"/download/v1.2.3/asb-linux-amd64.sha256") echo "$HASH  asb-linux-amd64";;
        *"/download/v1.2.3/asb-linux-amd64 -o $BIN_SRC") printf binary > "$BIN_SRC";;
        *) return 1;;
    esac
}
download_release
`
				if platform == "darwin" {
					if _, err := exec.LookPath("shasum"); err != nil {
						t.Skip(err)
					}
					script = strings.ReplaceAll(script, `"name":"asb-linux-amd64"`, `"name":"asb-darwin-arm64"`)
					script = strings.ReplaceAll(script, "/v1.2.3/asb-linux-amd64", "/v1.2.3/asb-darwin-arm64")
					script = strings.ReplaceAll(script, "$HASH  asb-linux-amd64", "$HASH  asb-darwin-arm64")
					script = strings.TrimSuffix(script, "download_release\n") + "download_release asb-darwin-arm64\n"
				}
				args = []string{"-c", script}
			} else {
				script = installerFunction(t, "install.ps1", "function Get-GitHubDigest($Tag, $Name) {") + installerFunction(t, "install.ps1", "function Get-AsbRelease {") + `
$ErrorActionPreference = 'Stop'
function Invoke-RestMethod($Uri) {
    return @{immutable=$true;draft=$false;prerelease=$false;tag_name=$env:TAG;assets=@(@{name='asb-windows-amd64.exe';state='uploaded';digest="sha256:$env:GITHUB_HASH"})}
}
function Invoke-WebRequest {
    param([switch]$UseBasicParsing, $Uri, $OutFile)
    $data = switch -Wildcard ($Uri) {
        '*/latest/download/VERSION' { $env:TAG }
        '*/download/v1.2.3/asb-windows-amd64.exe.sha256' { "$env:HASH  asb-windows-amd64.exe" }
        '*/download/v1.2.3/asb-windows-amd64.exe' { 'binary' }
        default { throw "Unexpected URL $Uri" }
    }
    [IO.File]::WriteAllText($OutFile, $data)
}
Get-AsbRelease (Join-Path $PWD 'download')
`
				args = []string{"-NoProfile", "-NonInteractive", "-Command", script}
			}
			hash := fmt.Sprintf("%x", sha256.Sum256([]byte("binary")))
			for _, tc := range []struct{ tag, hash, githubHash, want string }{
				{"v1.2.3", hash, hash, ""},
				{"v1.2.3", hash, strings.Repeat("0", 64), "SHA-256 mismatch"},
				{"v1.2.3", "invalid", hash, "SHA-256 mismatch"},
				{"v1.2.3-rc.1", hash, hash, "invalid release tag"},
			} {
				cmd := exec.Command(shell, args...)
				cmd.Dir = t.TempDir()
				cmd.Env = append(os.Environ(), "TAG="+tc.tag, "HASH="+tc.hash, "GITHUB_HASH="+tc.githubHash)
				out, err := cmd.CombinedOutput()
				if (err == nil) != (tc.want == "") || !strings.Contains(strings.ToLower(string(out)), strings.ToLower(tc.want)) {
					t.Fatalf("%s: %v %s", tc.tag, err, out)
				}
				if err == nil {
					if b, err := os.ReadFile(filepath.Join(cmd.Dir, "download")); err != nil || string(b) != "binary" {
						t.Fatal("missing release binary")
					}
				}
			}
		})
	}
}
