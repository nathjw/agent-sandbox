package app

import (
	"context"
	"fmt"
	"time"

	"asb/internal/create"
	"asb/internal/guest"
	"asb/internal/hyperv"
	"asb/internal/vmfactory"
)

// NewCreateOrchestrator wires all concrete deps for one vm new run.
func NewCreateOrchestrator(
	env *Env,
	svc *hyperv.Service,
	factory *vmfactory.Builder,
	key []byte,
	pubkey string,
	console ConsoleI,
	syncDeps create.SyncDeps,
	agentDeps create.AgentDeps,
) *CreateOrchestrator {
	keyCopy := append([]byte(nil), key...)
	sbx := &GuestAdapter{Key: keyCopy, Warnf: func(string, ...any) {}}
	gw := &GuestAdapter{Key: keyCopy, Warnf: func(string, ...any) {}}
	o := &CreateOrchestrator{
		Env: env, Hyperv: svc, Factory: factory,
		GuestKey: key, Pubkey: pubkey,
		hyperv:        svc,
		factory:       factory,
		adoptingOctet: -1,
		multi:         &multiGuest{sbx: sbx, gw: gw, pubkey: pubkey},
	}
	if console != nil {
		o.Console = &consoleAdapter{c: console}
	}
	o.guestDepsVal = o.multi
	o.syncDepsVal = syncDeps
	o.agentDepsVal = agentDeps
	return o
}

// ConsoleI is the console surface the orchestrator reports through.
type ConsoleI interface {
	Step(id, desc string)
	Info(format string, args ...any)
	Warn(format string, args ...any)
}

// multiGuest routes create.GuestDeps calls to the right VM adapter.
type multiGuest struct {
	sbx    *GuestAdapter
	gw     *GuestAdapter
	pubkey string
}

// SetVMNames binds the adapters to their VM names (post-preflight).
func (m *multiGuest) SetVMNames(sandboxVM, gatewayVM string) {
	m.sbx.VMName = sandboxVM
	m.gw.VMName = gatewayVM
}

func (m *multiGuest) GatewayExec(ctx context.Context, argv []string, t time.Duration) (create.ExecResult, error) {
	return toExec(m.gw.execRoot(ctx, argv, t))
}
func (m *multiGuest) GatewayPushText(ctx context.Context, c []byte, p, mo, o string) error {
	return m.gw.pushText(ctx, c, p, mo, o)
}
func (m *multiGuest) SandboxExec(ctx context.Context, argv []string, t time.Duration) (create.ExecResult, error) {
	return toExec(m.sbx.execRoot(ctx, argv, t))
}
func (m *multiGuest) SandboxPushText(ctx context.Context, c []byte, p, mo, o string) error {
	return m.sbx.pushText(ctx, c, p, mo, o)
}
func (m *multiGuest) GatewayPushScript(ctx context.Context, n string, a ...string) (create.ExecResult, error) {
	return toExec(m.gw.pushScript(ctx, n, a...))
}
func (m *multiGuest) SandboxPushScript(ctx context.Context, n string, a ...string) (create.ExecResult, error) {
	return toExec(m.sbx.pushScript(ctx, n, a...))
}
func (m *multiGuest) InstallAuthorizedKeys(ctx context.Context, _ string) error {
	c, err := m.sbx.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return installAuthorizedKeysOn(c, m.pubkey)
}
func (m *multiGuest) EnsureSSHConfigBlock() error { return nil } // host-side; written by the CLI verb
func (m *multiGuest) WaitSSH(ctx context.Context, vmName string, t time.Duration) error {
	return m.forVM(vmName).WaitSSH(ctx, vmName, t)
}
func (m *multiGuest) WaitCloudInit(ctx context.Context, vmName string, t time.Duration) (bool, bool, string, error) {
	return m.forVM(vmName).WaitCloudInit(ctx, vmName, t)
}
func (m *multiGuest) FinalizeTemplate(ctx context.Context, vmName string) error {
	return m.forVM(vmName).FinalizeTemplate(ctx, vmName)
}

func (m *multiGuest) forVM(vm string) *GuestAdapter {
	if vm == m.gw.VMName && m.gw.VMName != "" {
		return m.gw
	}
	return m.sbx
}

// installAuthorizedKeysOn is the §09 idempotent authorized_keys install
// (0700 dir, 0600 file, grep-before-append).
func installAuthorizedKeysOn(c *guest.Client, pubkey string) error {
	inner := "mkdir -p ~/.ssh && chmod 0700 ~/.ssh && touch ~/.ssh/authorized_keys && chmod 0600 ~/.ssh/authorized_keys && (grep -qF " +
		guest.POSIXSingleQuote(pubkey) + " ~/.ssh/authorized_keys || echo " + guest.POSIXSingleQuote(pubkey) + " >> ~/.ssh/authorized_keys)"
	res, err := c.RunCaptured(context.Background(), guest.DirectAgentArgs(inner), 30*time.Second)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("authorized_keys install exit %d: %s", res.ExitCode, res.Stderr)
	}
	return nil
}

// toExec converts the guest result to the create.ExecResult.
func toExec(exit int, stdout, stderr string, err error) (create.ExecResult, error) {
	if err != nil {
		return create.ExecResult{}, err
	}
	return create.ExecResult{ExitCode: exit, Stdout: stdout, Stderr: stderr}, nil
}
