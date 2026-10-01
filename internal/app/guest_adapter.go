package app

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"asb/internal/guest"
	"asb/internal/hyperv"
)

// GuestAdapter implements create.GuestDeps + the runtime channel surface for
// one VM (sandbox or gateway) over the in-process SSH client (§09).
type GuestAdapter struct {
	VMName string
	Key    []byte // host private key PEM
	Warnf  func(format string, args ...any)
}

// Connect dials <vmName>.mshome.net:22 as agent (§09 connection target).
func (g *GuestAdapter) connect(ctx context.Context) (*guest.Client, error) {
	return guest.Dial(ctx, g.VMName+".mshome.net", 22, "agent", g.Key)
}

// WaitSSH polls until SSH answers (§09; template build + reconnects).
func (g *GuestAdapter) WaitSSH(ctx context.Context, vmName string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := net.JoinHostPort(vmName+".mshome.net", "22")
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err == nil {
			_ = conn.Close()
			// TCP up: try a real SSH handshake with the CLI key
			c, err := guest.Dial(ctx, vmName+".mshome.net", 22, "agent", g.Key)
			if err == nil {
				_ = c.Close()
				return nil
			}
			lastErr = err
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("ssh wait %s timed out after %s: %v", vmName, timeout, lastErr)
}

// WaitCloudInit waits cloud-init terminal state (§vm-factory 3e): exit 0 =
// clean; exit 2 = degraded-done → warn + continue; else failure + diagnostics.
func (g *GuestAdapter) WaitCloudInit(ctx context.Context, vmName string, timeout time.Duration) (bool, bool, string, error) {
	if err := g.WaitSSH(ctx, vmName, timeout); err != nil {
		return false, false, "", err
	}
	c, err := g.connect(ctx)
	if err != nil {
		return false, false, "", err
	}
	defer c.Close()
	deadline := time.Now().Add(timeout)
	for {
		res, err := c.RunCaptured(ctx, guest.RootBashScriptInvocation(
			"cloud-init-wait", "sudo cloud-init status --wait"), timeout)
		if err == nil {
			switch res.ExitCode {
			case 0:
				return true, false, "", nil
			case 2:
				// degraded-done → warn + continue (capture --long output)
				long, _ := c.RunCaptured(ctx, guest.DirectAgentArgs("sudo cloud-init status --long"), 30*time.Second)
				return true, true, long.Stdout, nil
			default:
				diag := captureDiagnostics(c)
				return false, false, diag, fmt.Errorf("cloud-init status exit %d", res.ExitCode)
			}
		}
		if time.Now().After(deadline) {
			return false, false, "", fmt.Errorf("cloud-init wait timed out after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return false, false, "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// captureDiagnostics grabs the last 100 lines of the cloud-init output log
// (§vm-factory failure handling).
func captureDiagnostics(c *guest.Client) string {
	res, err := c.RunCaptured(context.Background(),
		guest.DirectAgentArgs("sudo tail -n 100 /var/log/cloud-init-output.log 2>/dev/null || true"), 30*time.Second)
	if err != nil {
		return ""
	}
	return res.Stdout
}

// FinalizeTemplate uploads+runs finalize-template.sh as root (§vm-factory 3g).
func (g *GuestAdapter) FinalizeTemplate(ctx context.Context, vmName string) error {
	c, err := g.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	body, err := hyperv.LoadScript("scripts/guest/finalize-template.sh")
	if err != nil {
		return err
	}
	// root argv exec (shape 1) via base64 shield inside root bash
	argv := guest.RootBashScriptInvocation("finalize-template.sh",
		"cat > /tmp/asb-finalize.sh <<'ASB_EOF'\n"+body+"\nASB_EOF\nbash /tmp/asb-finalize.sh && rm -f /tmp/asb-finalize.sh")
	res, err := c.RunCaptured(ctx, argv, 120*time.Second)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("finalize-template exit %d: %s", res.ExitCode, res.Stderr)
	}
	return nil
}

// execRoot runs a root argv exec on this VM.
func (g *GuestAdapter) execRoot(ctx context.Context, argv []string, timeout time.Duration) (int, string, string, error) {
	c, err := g.connect(ctx)
	if err != nil {
		return 0, "", "", err
	}
	defer c.Close()
	res, err := c.RunCaptured(ctx, argv, timeout)
	if err != nil {
		return 0, "", "", err
	}
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

// pushText stages a file onto this VM (§09 staged-finalize).
func (g *GuestAdapter) pushText(ctx context.Context, content []byte, finalPath, mode, owner string) error {
	c, err := g.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.PushText(ctx, content, finalPath, guest.PushOpt{Mode: mode, Owner: owner, RestrictedHostTmp: strings.Contains(finalPath, "secret")})
}

// pushScript uploads an embedded guest script to /tmp and runs it as root
// with positional args (shape 1 with a base64-shielded body).
func (g *GuestAdapter) pushScript(ctx context.Context, scriptName string, args ...string) (int, string, string, error) {
	raw, err := hyperv.LoadScript(scriptName)
	if err != nil {
		return 0, "", "", err
	}
	name := scriptBase(scriptName)
	argv := guest.RootBashScriptInvocation(name,
		"cat > /tmp/asb-script.sh <<'ASB_SCRIPT_EOF'\n"+raw+"\nASB_SCRIPT_EOF\nbash /tmp/asb-script.sh \""+strings.Join(escapeArgs(args), "\" \"")+"\" && rm -f /tmp/asb-script.sh")
	c, err := g.connect(ctx)
	if err != nil {
		return 0, "", "", err
	}
	defer c.Close()
	res, err := c.RunCaptured(ctx, argv, 300*time.Second)
	if err != nil {
		return 0, "", "", err
	}
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

func scriptBase(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func escapeArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.ReplaceAll(a, `"`, `\"`)
	}
	return out
}

// RunStreaming tails a log on this VM (vm gateway logs, §15).
func (g *GuestAdapter) RunStreaming(ctx context.Context, command string, onLine func(string)) (int, error) {
	c, err := g.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return c.RunStreaming(ctx, command, onLine)
}

// Pull downloads a guest file (sync bundle pull, §12).
func (g *GuestAdapter) Pull(ctx context.Context, guestPath, hostPath string) error {
	c, err := g.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Pull(ctx, guestPath, hostPath)
}
