package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"asb/internal/cli"
	"asb/internal/gateway"
	"asb/internal/state"
	"asb/internal/testconfig"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

type templateUpdateProvider struct {
	orphanCapture
	teardownErr error
	removed     []string
}

func (p *templateUpdateProvider) TeardownSandbox(_ context.Context, sandbox, gateway, sw string, _ int) error {
	p.removed = []string{sandbox}
	if p.teardownErr == nil {
		p.removed = append(p.removed, gateway, sw)
	}
	return p.teardownErr
}

func (p *templateUpdateProvider) EnsureNetwork(context.Context, virt.NetworkPlan) error {
	return errors.New("network unavailable")
}

func TestTemplateUpdateRecreatesOnlyTheSelectedPair(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	provider := &templateUpdateProvider{}
	env := &Env{StateRoot: t.TempDir(), DiskRoot: t.TempDir(), testProvider: provider, Console: cli.NewConsole()}
	if err := testconfig.Write(env.StateRoot); err != nil {
		t.Fatal(err)
	}
	const id = "demo"
	disk := env.WorkspaceVHDX(id)
	seedDeleteFixture(t, env.StateRoot, env.DiskRoot, id, &state.VMS{
		Sandbox: state.VMRef{Name: "sbx"}, Gateway: state.VMRef{Name: "gw"}, VSwitch: "private", CIDROctet: 7,
	}, disk)
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	path := "/host/repo"
	st.Workspaces = []state.Workspace{{Name: "default", Agent: "codex", HostPath: &path}, {Name: "other", Agent: "claude"}}
	st.Config.Nested = true
	st.Config.DisableDiagCapture = true
	st.Refresh.TemplateImageHash = "old"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if _, err := TemplateUpdateInput(env, id); err == nil {
		t.Fatal("missing build information permits teardown")
	}
	builds := &state.BuildInfo{}
	builds.Set(state.ImageKeySandbox, &state.TemplateBuildInfo{TemplateVmName: "sbx2", ContentHash: "new"})
	builds.Set(state.ImageKeyGateway, &state.TemplateBuildInfo{TemplateVmName: "gw2", ContentHash: "gw-new"})
	if err := state.NewBuildInfoStore(env.StateRoot).Save(builds); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(env.StateRoot, "profiles", "default", "profile.json")
	for _, target := range []string{"missing", "codex"} {
		body := `{"distro":"ubuntu","globalAgents":{"claude":"` + target + `"}}`
		if err := os.WriteFile(profile, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := TemplateUpdateInput(env, id); err == nil || !strings.Contains(err.Error(), "globalAgents") || provider.removed != nil {
			t.Errorf("invalid global agent %q reached update preparation: %v", target, err)
		}
	}
	if err := testconfig.Write(env.StateRoot); err != nil {
		t.Fatal(err)
	}
	in, err := TemplateUpdateInput(env, id)
	if err != nil {
		t.Fatal(err)
	}
	if in.Agent != "codex" || !in.Nested || in.DiagCapture || in.HostPath != nil {
		t.Fatalf("unexpected update input: %+v", in)
	}
	factory := &vmfactory.Builder{StateRoot: env.StateRoot, DiskRoot: env.DiskRoot, Hyperv: provider}
	run := func(want string) {
		t.Helper()
		o := NewCreateOrchestrator(env, provider, factory, nil, "", nopConsole(), nil, nil)
		if _, err := o.Run(t.Context(), in); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want %q", err, want)
		}
	}
	ca, err := gateway.GenerateCA(id)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"asb-ca.crt": ca.CertPEM, "asb-ca.key": ca.KeyPEM} {
		if err := os.WriteFile(filepath.Join(env.CADir(id), name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("required disk unavailable")
	if provider.removed != nil {
		t.Fatal("teardown without replacement disks")
	}
	if err := os.MkdirAll(vmfactory.TemplateDir(env.DiskRoot), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sbx2", "gw2"} {
		if err := os.WriteFile(filepath.Join(vmfactory.TemplateDir(env.DiskRoot), name+".vhdx"), []byte("template"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	provider.teardownErr = errors.New("VM busy")
	run("VM busy")
	if len(provider.paths) != 0 {
		t.Fatal("failed teardown removed disks")
	}
	if !reflect.DeepEqual(provider.removed, []string{"sbx"}) {
		t.Fatal("expected partial teardown")
	}
	in, err = TemplateUpdateInput(env, id)
	if err != nil {
		t.Fatal(err)
	}
	pending := in.replace
	if !pending.VMS.TemplateUpdatePending || pending.Status == state.StatusReady || pending.VMS.Sandbox.Name != "sbx" || pending.VMS.Gateway.Name != "gw" {
		t.Errorf("partial teardown lost recovery checkpoint: %s %+v", pending.Status, pending.VMS)
	}
	provider.teardownErr = nil
	run("network unavailable")
	if !reflect.DeepEqual(provider.removed, []string{"sbx", "gw", "private"}) || !reflect.DeepEqual(provider.paths, []string{filepath.Join(env.SandboxDiskDir(id), "sandbox.vhdx"), filepath.Join(env.SandboxDiskDir(id), "gateway.vhdx")}) {
		t.Fatalf("unexpected removals: %v %v", provider.removed, provider.paths)
	}
	retry, err := TemplateUpdateInput(env, id)
	if err != nil {
		t.Fatal(err)
	}
	after := retry.replace
	if !after.VMS.TemplateUpdatePending || after.Status != state.StatusProvisioningFailed || TemplatesChanged(after, builds) || after.Refresh.TemplateImageHash != "new" || after.VMS.Gateway.Template != "gw2" {
		t.Fatalf("missing checkpoint: %+v", after.VMS)
	}
	if !reflect.DeepEqual(after.Workspaces, in.replace.Workspaces) || after.Config != in.replace.Config || *after.WorkspaceDisk != *in.replace.WorkspaceDisk || after.VMS.CIDROctet != 7 {
		t.Fatal("lost saved configuration")
	}
	for _, f := range []string{disk, filepath.Join(env.StateRoot, "secrets", id, "v.bin"), filepath.Join(env.CADir(id), "asb-ca.key")} {
		if _, err := os.Stat(f); err != nil {
			t.Fatal(err)
		}
	}
	run("sandbox changed")
}
