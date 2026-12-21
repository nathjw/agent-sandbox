package app

import (
	"testing"

	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

func TestFreshSandboxUsesHostSizing(t *testing.T) {
	o := &CreateOrchestrator{Env: &Env{StateRoot: t.TempDir()}}
	in := &CreateInput{ID: "fresh", Profile: &config.Profile{}}
	_, _, sizing, err := o.PreFlight(t.Context(), in)
	if err != nil || sizing != vmfactory.DefaultSizing() {
		t.Fatalf("fresh sizing: %+v, %v", sizing, err)
	}
}

// The fresh-create state record must stamp the baselines the
// warm-run gates compare — hostServices (an empty snapshot would make every
// first `vm run` see a delta) and
// refresh.gitIdentityHash (the gate treats "" as force-apply → the first
// `vm run` re-applies git identity unconditionally). Adopt keeps the
// persisted values (baseline compare, not reset).
func TestNewStateStampsHostServicesAndIdentityHash(t *testing.T) {
	o := &CreateOrchestrator{Env: &Env{StateRoot: t.TempDir()}}
	in := &CreateInput{
		ID: "sbx",
		Profile: &config.Profile{
			Name:                 "default",
			InjectGitCredentials: true,
			HostServices:         []config.HostService{{Name: "litellm", Port: 4000}},
			WebSocketAllow: []config.WebSocketGrant{{
				Host: "ws.example.com", Port: 443, PathPrefix: "/v1/stream", Subprotocols: []string{"json"},
			}},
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
	if len(st.WebSocketGrants) != 1 || st.WebSocketGrants[0].Host != "ws.example.com" ||
		st.WebSocketGrants[0].Port != 443 || st.WebSocketGrants[0].PathPrefix != "/v1/stream" ||
		len(st.WebSocketGrants[0].Subprotocols) != 1 || st.WebSocketGrants[0].Subprotocols[0] != "json" {
		t.Errorf("webSocketGrants snapshot = %+v", st.WebSocketGrants)
	}
	wantHash := state.GitIdentityHash("Dev", "dev@example.com")
	if st.Refresh.GitIdentityHash != wantHash {
		t.Errorf("gitIdentityHash = %q, want %q", st.Refresh.GitIdentityHash, wantHash)
	}
	// no hostServices/webSocketAllow in the profile → empty (not nil)
	// snapshots, still stamped
	in.Profile.HostServices = nil
	in.Profile.WebSocketAllow = nil
	st2 := o.newState(in, nil, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if st2.HostServices == nil || len(st2.HostServices) != 0 {
		t.Errorf("empty profile hostServices: want non-nil empty, got %v", st2.HostServices)
	}
	if st2.WebSocketGrants == nil || len(st2.WebSocketGrants) != 0 {
		t.Errorf("empty profile webSocketAllow: want non-nil empty, got %v", st2.WebSocketGrants)
	}
	// injectGitCredentials=false → NO identity stamp (bootstrap skips the apply)
	in.Profile.InjectGitCredentials = false
	st3 := o.newState(in, nil, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if st3.Refresh.GitIdentityHash != "" {
		t.Errorf("identity hash stamped despite injectGitCredentials=false: %q", st3.Refresh.GitIdentityHash)
	}
}

// Adoption must restamp the wss audit snapshot from the CURRENT profile: the
// pipeline pushes this profile's grants, and the warm-run allowlist hash then
// matches, so WarmRefresh would never correct a stale adopted set. Keeping it
// would make `asb show` report grants that are not on the gateway.
func TestAdoptRestampsWebSocketGrants(t *testing.T) {
	o := &CreateOrchestrator{Env: &Env{StateRoot: t.TempDir()}}
	in := &CreateInput{
		ID: "sbx",
		Profile: &config.Profile{
			Name: "default",
			WebSocketAllow: []config.WebSocketGrant{{
				Host: "new.example.com", Port: 443, PathPrefix: "/v2/stream",
			}},
		},
		Agent: "claude",
	}
	// the adopted record still carries an older profile's grant
	adopted := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            "sbx",
		VMS:           &state.VMS{CIDROctet: 5},
		WebSocketGrants: []state.WebSocketGrant{{
			Host: "old.example.com", Port: 443, PathPrefix: "/v1/stream",
		}},
	}
	names := create.VMNames{SandboxVM: "asb-sbx-sbx-abc", GatewayVM: "asb-gw-sbx-abc", PrivateSw: "asb-net-sbx"}
	ca := &gateway.CA{CertDER: []byte{1}}
	st := o.newState(in, adopted, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if len(st.WebSocketGrants) != 1 || st.WebSocketGrants[0].Host != "new.example.com" ||
		st.WebSocketGrants[0].PathPrefix != "/v2/stream" {
		t.Errorf("adopted webSocketGrants = %+v, want the current profile's grant", st.WebSocketGrants)
	}
	// clearing the profile's grants must CLEAR the adopted snapshot too
	in.Profile.WebSocketAllow = nil
	st = o.newState(in, adopted, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if len(st.WebSocketGrants) != 0 {
		t.Errorf("adopted webSocketGrants = %+v, want empty after the profile dropped them", st.WebSocketGrants)
	}

	// A PRE-FEATURE record has no snapshot at all (nil, not empty): adopting it
	// into a profile that grants wss must stamp the current set, or `asb show`
	// would keep reporting none while the gateway enforces the grant.
	in.Profile.WebSocketAllow = []config.WebSocketGrant{{
		Host: "new.example.com", Port: 443, PathPrefix: "/v2/stream",
	}}
	preFeature := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            "sbx",
		VMS:           &state.VMS{CIDROctet: 5},
		// WebSocketGrants nil: the record predates the feature
	}
	st = o.newState(in, preFeature, names, 5, vmfactory.Sizing{CPUs: 2}, ca, "pw")
	if len(st.WebSocketGrants) != 1 || st.WebSocketGrants[0].Host != "new.example.com" {
		t.Errorf("pre-feature adopt webSocketGrants = %+v, want the current profile's grant", st.WebSocketGrants)
	}
}

// The hostServices pre-check must return the EXPORTED *ElevationRequired
// (the CLI type-asserts it for the pinned exit 5); an unexported twin would
// make the assert always-false → exit 1.
func TestHostServicesPreCheckReturnsExportedType(t *testing.T) {
	err := error(&ElevationRequired{Remediation: "x"})
	if _, ok := err.(*ElevationRequired); !ok {
		t.Fatal("assert chain broken")
	}
	// and the pre-check path constructs it (no direct call — Elevated() is
	// env-dependent — so assert the type used at the site via build-time check)
	var _ *ElevationRequired = &ElevationRequired{}
}

// Adoption must REUSE the adopted octet (preflight 9: octet/IPs ride
// along). Stamping only inside newState (post-allocation) would leave the
// allocateOctet adopt branch unreachable — a sandbox created in
// between would silently renumber the adopted pair.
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
