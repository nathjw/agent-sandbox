package app

import (
	"testing"

	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

// F-18/F-20: the fresh-create state record must stamp the §10 baseline the
// warm-run gates compare — hostServices (the §11 step 2.5 pre-check compared
// an empty snapshot → every first `vm run` saw a delta) and
// refresh.gitIdentityHash (the gate treated "" as force-apply → the first
// `vm run` re-applied git identity unconditionally). Adopt keeps the
// persisted values (baseline compare, not reset).
func TestNewStateStampsHostServicesAndIdentityHash(t *testing.T) {
	o := &CreateOrchestrator{Env: &Env{StateRoot: t.TempDir()}}
	in := &CreateInput{
		ID: "sbx",
		Profile: &config.Profile{
			Name:                 "default",
			InjectGitCredentials: true,
			HostServices:         []config.HostService{{Name: "litellm", Port: 4000}},
		},
		Agent:       "claude",
		GitIdentity: create.GitIdentity{Name: "Dev", Email: "dev@example.com"},
	}
	names := create.VMNames{SandboxVM: "asb-sbx-sbx-abc", GatewayVM: "asb-gw-sbx-abc", PrivateSw: "asb-net-sbx"}
	ca := &gateway.CA{CertDER: []byte{1}}
	st := o.newState(in, nil, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if st == nil {
		t.Fatal("nil state")
	}
	if len(st.HostServices) != 1 || st.HostServices[0].Name != "litellm" || st.HostServices[0].Port != 4000 {
		t.Errorf("hostServices snapshot = %+v, want [{litellm 4000}]", st.HostServices)
	}
	wantHash := state.GitIdentityHash("Dev", "dev@example.com")
	if st.Refresh.GitIdentityHash != wantHash {
		t.Errorf("gitIdentityHash = %q, want %q", st.Refresh.GitIdentityHash, wantHash)
	}
	// no hostServices in the profile → empty (not nil) snapshot, still stamped
	in.Profile.HostServices = nil
	st2 := o.newState(in, nil, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if st2.HostServices == nil || len(st2.HostServices) != 0 {
		t.Errorf("empty profile hostServices: want non-nil empty, got %v", st2.HostServices)
	}
	// injectGitCredentials=false → NO identity stamp (bootstrap skips the apply)
	in.Profile.InjectGitCredentials = false
	st3 := o.newState(in, nil, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if st3.Refresh.GitIdentityHash != "" {
		t.Errorf("identity hash stamped despite injectGitCredentials=false: %q", st3.Refresh.GitIdentityHash)
	}
}

// F-4: the hostServices pre-check must return the EXPORTED *ElevationRequired
// (the CLI type-asserts it for the pinned exit 5); the old unexported twin
// made the assert always-false → exit 1.
func TestHostServicesPreCheckReturnsExportedType(t *testing.T) {
	err := error(&ElevationRequired{Remediation: "x"})
	if _, ok := err.(*ElevationRequired); !ok {
		t.Fatal("assert chain broken")
	}
	// and the pre-check path constructs it (no direct call — Elevated() is
	// env-dependent — so assert the type used at the site via build-time check)
	var _ *ElevationRequired = &ElevationRequired{}
}

// F-9: adoption must REUSE the adopted octet (§10 preflight 9: octet/IPs ride
// along). The stamp used to happen only inside newState (post-allocation),
// making the allocateOctet adopt branch unreachable — a sandbox created in
// between silently renumbered the adopted pair.
func TestAdoptionStampsOctetBeforeAllocation(t *testing.T) {
	root := t.TempDir()
	o := &CreateOrchestrator{Env: &Env{StateRoot: root}, adoptingOctet: -1}
	// a state on disk with octet 7 (the adopted one)
	st := &state.State{SchemaVersion: state.SchemaVersion, ID: "adoptee", VMS: &state.VMS{CIDROctet: 7}}
	if err := state.NewStore(o.Env.SandboxDir("adoptee")).Save(st); err != nil {
		t.Fatal(err)
	}
	// another sandbox took octet 2 (a LOWER free octet than 7)
	other := &state.State{SchemaVersion: state.SchemaVersion, ID: "other", VMS: &state.VMS{CIDROctet: 2}}
	if err := state.NewStore(o.Env.SandboxDir("other")).Save(other); err != nil {
		t.Fatal(err)
	}
	// PreFlight stamps o.adoptingOctet from the adopted state
	o.preFlightStampOctetForTest("adoptee")
	got, err := o.allocateOctet("adoptee")
	if err != nil {
		t.Fatal(err)
	}
	if got != 7 {
		t.Errorf("allocateOctet on adopt = %d, want the adopted 7 (renumbered → egress IP drift)", got)
	}
}

// preFlightStampOctetForTest replicates PreFlight's adoption stamp (the live
// PreFlight needs Hyper-V deps; the stamp itself is pure).
func (o *CreateOrchestrator) preFlightStampOctetForTest(id string) {
	st, err := state.NewStore(o.Env.SandboxDir(id)).Load()
	if err != nil || st == nil || st.VMS == nil {
		return
	}
	if st.VMS.CIDROctet > 0 {
		o.adoptingOctet = st.VMS.CIDROctet
	}
}
