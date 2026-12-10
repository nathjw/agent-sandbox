// The ONE libvirt invocation contract (the hyperv powershell.go analog):
// every virsh call shells out as
//
//	virsh -c qemu:///system <args…>
//
// with uriSystem prepended HERE, in the runner — a call site cannot forget
// it, and it is load-bearing (nwfilter and managed networks
// exist only in the system daemon; a session URI silently degrades the
// product). qemu-img is a separate binary path with no URI. There are no
// embedded shell scripts on this backend ("Go + args") — every
// call is a direct argv and the Go side owns parsing.
//
// Tests point both binaries at stub executables via SetRunnerBinaryForTests
// / SetQemuImgBinaryForTests — the exact seam hyperv's
// SetRunnerBinaryForTests established (internal/hyperv/powershell.go): a
// package-level override func, restored by the returned reset func, so
// vmfactory-style tests run on any OS with no daemons.
package libvirt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"asb/internal/hostexec"
)

// defaultRunTimeout is the outer bound for ONE invocation (hyperv parity:
// host operations are bounded, probe 30 s … clone 300 s).
const defaultRunTimeout = 5 * time.Minute

// VirshBinary / QemuImgBinary are the production runners (PATH lookups).
const (
	VirshBinary   = "virsh"
	QemuImgBinary = "qemu-img"
)

// uriSystem is THE connection URI (the control plane). Constant on
// purpose: every call site shares it.
const uriSystem = "qemu:///system"

// Runner executes virsh with the pinned argv shape.
type Runner struct {
	binary string

	// DebugLog (optional) receives one redacted line per invocation —
	// subcommand + arg COUNT, never values (secrets never logged;
	// domain names/paths are not secrets but the shape matches hyperv).
	// Nil = off.
	DebugLog func(line string)
}

// NewRunner returns a runner using virsh.
func NewRunner() *Runner { return &Runner{binary: VirshBinary} }

// runnerBinaryOverride lets tests replace the exec'd binary (suffixRandN
// injection pattern, hyperv parity). Nil = production virsh.
var runnerBinaryOverride func() string

func runnerBinary() string {
	if runnerBinaryOverride != nil {
		return runnerBinaryOverride()
	}
	return VirshBinary
}

// SetRunnerBinaryForTests points every Runner.Run at a stub binary (tests
// run on any OS; the daemon is never needed). Restore with the returned
// reset func.
func SetRunnerBinaryForTests(b string) (reset func()) {
	runnerBinaryOverride = func() string { return b }
	return func() { runnerBinaryOverride = nil }
}

// Run executes `virsh -c qemu:///system args…`. Non-zero exit → a
// *runnerError carrying the argv + stderr (classification happens at call
// sites: domstate "not found", destroy "is not running", …).
func (r *Runner) Run(ctx context.Context, args ...string) (string, error) {
	start := time.Now()
	if r.DebugLog != nil {
		r.DebugLog(fmt.Sprintf("virsh subcommand=%q args=%d timeout=%s", argsSubcommand(args), len(args), defaultRunTimeout))
	}
	argv := make([]string, 0, len(args)+2)
	argv = append(argv, "-c", uriSystem)
	argv = append(argv, args...)
	out, err := runBinary(ctx, runnerBinary(), argv...)
	if r.DebugLog != nil {
		r.DebugLog(fmt.Sprintf("virsh took=%s subcommand=%q args=%d failed=%t", time.Since(start).Round(time.Millisecond), argsSubcommand(args), len(args), err != nil))
	}
	if err != nil && r.DebugLog != nil {
		r.DebugLog(fmt.Sprintf("virsh subcommand=%q failed: %v", argsSubcommand(args), err))
	}
	return out, err
}

func argsSubcommand(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// qemuImgBinaryOverride is the qemu-img twin of runnerBinaryOverride.
var qemuImgBinaryOverride func() string

func qemuImgBinary() string {
	if qemuImgBinaryOverride != nil {
		return qemuImgBinaryOverride()
	}
	return QemuImgBinary
}

// SetQemuImgBinaryForTests points every qemu-img invocation at a stub
// binary. Restore with the returned reset func.
func SetQemuImgBinaryForTests(b string) (reset func()) {
	qemuImgBinaryOverride = func() string { return b }
	return func() { qemuImgBinaryOverride = nil }
}

// runBinary is the shared exec core for both binary paths: timeout-bounded,
// stdout+stderr captured, non-zero exit → *runnerError.
func runBinary(ctx context.Context, binary string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, defaultRunTimeout)
	defer cancel()
	cmd := hostexec.CommandContext(cctx, binary, args...)
	// Pin the C locale: virsh translates state strings AND error wordings
	// (gettext) — a host with a non-English LANG would map every state to
	// Unknown (parseListAll) and defeat isNotFound/isNotRunning. The C
	// locale pins the canonical forms the parsers are written against.
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.String(), &runnerError{
			binary: binary,
			args:   args,
			err:    err,
			stderr: strings.TrimSpace(stderr.String()),
		}
	}
	return stdout.String(), nil
}

// runnerError carries the failing argv + captured stderr so callers can
// CLASSIFY virsh failures without re-spawning (domstate on a missing VM,
// destroy on an already-shut-off one, undefine on a vanished one — all of
// which are distinguished from real failures below).
type runnerError struct {
	binary string
	args   []string
	err    error
	stderr string
}

func (e *runnerError) Error() string {
	return fmt.Sprintf("%s %s failed: %v: %s", e.binary, strings.Join(e.args, " "), e.err, e.stderr)
}

func (e *runnerError) Unwrap() error { return e.err }

// errText renders the classification surface for a failure: the runner's
// captured stderr, lowercased — virsh/qemu-img write their "error: …" lines
// there (capitalisation has drifted across releases: "Domain not found:" vs
// "failed to get domain"). The HOST-side exec error is deliberately NOT part
// of the surface: a missing/mis-installed binary yields
// `exec: "virsh": executable file not found in $PATH`, whose text would
// otherwise satisfy isNotFound and make a genuine infrastructure failure
// masquerade as an absent VM — silently no-op'ing VMExists, DestroyVM and
// TeardownSandbox. Anything unmatched falls through to the call sites'
// fail-loud default. (runBinary pins the C locale so the stderr wording
// itself is the canonical English form regardless of the host's LANG.)
func errText(err error) string {
	var re *runnerError
	if errors.As(err, &re) {
		return strings.ToLower(re.stderr)
	}
	return strings.ToLower(err.Error())
}

// isNotFound reports a virsh "domain/network/filter not found" failure (the
// exact wording varies by virsh release; all known forms carry one of these).
// The FILTER wordings cover nwfilter-dumpxml on an undefined filter
// (defineFilter's fresh-define probe). Verified against libvirt 8.x/10.x
// source: virsh prints TWO stderr lines for a missing filter — its own
// "error: failed to get nwfilter 'x'" (virsh-nwfilter.c's
// virshCommandOptNWFilter) followed by the daemon's "error: Network filter
// not found: no nwfilter with matching name 'x'" (vshCommandRun →
// vshReportError prints the saved virError; vshErrorHandler only SAVEs it).
// A filter name can never appear in a domain/network call, so the filter
// patterns cannot misclassify those.
func isNotFound(err error) bool {
	t := errText(err)
	return strings.Contains(t, "not found") ||
		strings.Contains(t, "unknown domain") ||
		strings.Contains(t, "failed to get domain") ||
		strings.Contains(t, "failed to get network") ||
		strings.Contains(t, "unknown network") ||
		strings.Contains(t, "failed to get nwfilter") ||
		strings.Contains(t, "no nwfilter with matching name")
}

// isNotRunning reports the benign destroy/shutdown failure on a domain that
// is already inactive.
func isNotRunning(err error) bool {
	return strings.Contains(errText(err), "not running")
}

// isAlreadyActive reports the benign net-start failure on a network that
// was activated between our net-status probe and the start (the mirror of
// isNotRunning for the network plane).
func isAlreadyActive(err error) bool {
	return strings.Contains(errText(err), "already active")
}

// isAlreadyRunning reports the benign `virsh start` failure on a domain that
// is already up (a concurrent start won the race): the launch is a no-op and
// the wait that follows still proves the state. The match stays DOMAIN-
// specific on purpose — a broad "already active" would also match a network
// failure and swallow a real launch error into the budget again. Every OTHER
// start failure is the caller's to surface.
func isAlreadyRunning(err error) bool {
	t := errText(err)
	return strings.Contains(t, "already running") || strings.Contains(t, "domain is already active")
}
