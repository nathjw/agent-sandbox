// Package hyperv hosts the ONE Hyper-V invocation contract (ASB-SPEC §cli):
// a pwsh runner with the pinned argv shape, a source-level argument escaper,
// and the go:embed loader for artifacts/scripts/hyperv/*.ps1.
//
// pwsh joins every remaining argv element after -Command into ONE string and
// re-lexes it as PowerShell source (verified on pwsh 7.6.6). The runner shape
//
//	pwsh -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { <script> }" -- <escaped args…>
//
// therefore works: the script block is parsed, and `-- args…` re-tokenises as
// block arguments. The escaper emits SOURCE-LEVEL tokens (quoting at the
// PowerShell-lexer layer), which is why '$' MUST trigger quoting — pwsh
// expands $var/$(…) inside barewords.
package hyperv

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Runner timeout: Hyper-V host operations are bounded per §constants (probe
// 30 s … clone 300 s); the runner cap is the outer bound for one invocation.
const defaultRunTimeout = 5 * time.Minute

// PwshBinary is the runner binary. pwsh is a build prerequisite (user
// decision 2026-10-01: always present; no probe/fallback — supersedes §cli's
// probe-then-powershell.exe wording).
const PwshBinary = "pwsh"

// Runner executes embedded PowerShell scripts with positional arguments.
type Runner struct {
	binary string
	// DebugLog (optional) receives one redacted line per invocation (§23
	// debug surface: PowerShell argv logged with values redacted). Nil = off.
	DebugLog func(line string)
}

// NewRunner returns a runner using pwsh.
func NewRunner() *Runner { return &Runner{binary: PwshBinary} }

// runnerBinaryOverride lets tests replace the exec'd binary (suffixRandN
// injection pattern). Nil = production pwsh.
var runnerBinaryOverride func() string

func runnerBinary() string {
	if runnerBinaryOverride != nil {
		return runnerBinaryOverride()
	}
	return PwshBinary
}

// SetRunnerBinaryForTests points every Runner.Run at a stub binary
// (vmfactory sweep tests run on any OS). Restore with the returned reset func.
func SetRunnerBinaryForTests(b string) (reset func()) {
	runnerBinaryOverride = func() string { return b }
	return func() { runnerBinaryOverride = nil }
}

// Escape renders one argument as a PowerShell SOURCE token.
//
//	""            → ''
//	bare token    → verbatim
//	otherwise     → '…' with ' → ''
//
// A token is bare only when it cannot possibly be re-lexed as anything but a
// string literal: the charset [A-Za-z0-9._\-\\/:] is a strict subset of the
// §cli trigger list (whitespace/$/'"/`,/;) and additionally excludes every
// other operator/keyword character (# | & ( ) { } [ ] < > = + * ? ! % ^ ~ @).
func Escape(arg string) string {
	if arg == "" {
		return "''"
	}
	if isBareToken(arg) {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", "''") + "'"
}

func isBareToken(arg string) bool {
	for _, r := range arg {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == '\\', r == '/', r == ':':
		default:
			return false
		}
	}
	return true
}

// Run executes scriptBody with args. argv shape (pinned, §cli):
//
//	-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { script }" -- <escapedArg>…
//
// Non-zero exit → error naming the script + stderr.
func (r *Runner) Run(ctx context.Context, scriptBody string, args ...string) (string, error) {
	argv := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "& { " + scriptBody + " }", "--"}
	for _, a := range args {
		argv = append(argv, Escape(a))
	}
	if r.DebugLog != nil {
		r.DebugLog(fmt.Sprintf("powershell script=%q args=%d timeout=%s", scriptBody, len(args), defaultRunTimeout))
	}
	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, defaultRunTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, runnerBinary(), argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	took := time.Since(start).Round(time.Millisecond)
	if r.DebugLog != nil {
		// FULL script body, multiline included (%q escapes newlines as \n so
		// the line stays one file-log record; the truncated firstLine form hid
		// exactly which query ran — e.g. the SnapshotVMs loop showed only its
		// first line).
		r.DebugLog(fmt.Sprintf("powershell took=%s script=%q args=%d", took, scriptBody, len(args)))
	}
	if err != nil {
		return stdout.String(), fmt.Errorf("powershell script %q failed: %w: %s",
			firstLine(scriptBody), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// script cache: embedded name → bytes (per-name, §cli).
var (
	scriptCacheMu sync.Mutex
	scriptCache   = map[string]string{}
)

// LoadScript returns the embedded script under logical name (e.g.
// "scripts/hyperv/create-vm.ps1"). Missing name → loud error (§cli).
func LoadScript(name string) (string, error) {
	scriptCacheMu.Lock()
	defer scriptCacheMu.Unlock()
	if s, ok := scriptCache[name]; ok {
		return s, nil
	}
	loaderMu.RLock()
	l := artifactsFS
	loaderMu.RUnlock()
	if l == nil {
		return "", fmt.Errorf("embedded script %q: no artifact loader wired (call hyperv.SetLoader)", name)
	}
	b, err := l(name)
	if err != nil {
		return "", fmt.Errorf("embedded script %q not found: %w", name, err)
	}
	s := string(b)
	scriptCache[name] = s
	return s, nil
}

// ScriptLoader abstracts the artifact tree (wired from the root embed package).
type ScriptLoader func(name string) ([]byte, error)

// artifactsFS is wired via SetLoader before first use (package main wires
// asb.ArtifactFS); nil loader → loud error.
var (
	loaderMu    sync.RWMutex
	artifactsFS ScriptLoader
)

// SetLoader wires the embedded artifact tree.
func SetLoader(l ScriptLoader) {
	loaderMu.Lock()
	defer loaderMu.Unlock()
	artifactsFS = l
}
