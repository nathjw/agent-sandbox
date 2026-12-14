package app

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/state"
)

type legacyReleaseAssets map[string]string

func (assets legacyReleaseAssets) RoundTrip(req *http.Request) (*http.Response, error) {
	name := strings.TrimPrefix(req.URL.Path, "/repos/nathanw-io/agent-orchestrator/releases")
	body, ok := assets[name]
	if !ok {
		return nil, fmt.Errorf("unexpected release request %s", req.URL.Path)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestLegacyDaemonRequiresVerificationBeforeUpdate(t *testing.T) {
	root := t.TempDir()
	flow := RunFlow{Env: &Env{StateRoot: root}}
	dir := filepath.Join(root, "harnesses", orchestrator)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{
 "hostSchedule":true,
 "release":{"repository":"nathanw-io/agent-orchestrator","target":"daemon-linux-x64","access":"public","policy":"stable"},
 "bundle":{"root":"/home/agent/.ao/host","executable":"resources/daemon/ao","verify":"true"},
 "env":{"AO_DAEMON_UPDATE_MODE":"asb","AO_DATA_DIR":"/data/ao/data"},
 "home":"/data/ao","serve":"true","health":"true","port":3011,"urlPattern":"url"}`
	if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	// Metadata checks still work for the old release. No archive or VM is needed.
	const stem = "ao-daemon-v2.0.0-linux-x64"
	digest := strings.Repeat("a", 64)
	build := fmt.Sprintf(`"formatVersion":1,"tag":"v2.0.0","version":"2.0.0","sourceCommit":"%s","schemaCompatibility":"ao-sqlite-%s"`, strings.Repeat("b", 40), strings.Repeat("c", 40))
	target := fmt.Sprintf(`"target":"daemon-linux-x64","archive":"%s.tar.gz","size":3,"sha256":"%s"`, stem, digest)
	assets := legacyReleaseAssets{
		"":          `[{"id":1,"tag_name":"v2.0.0","draft":false,"prerelease":false}]`,
		"/assets/1": `{` + build + `,"publisher":"nathanw-io/agent-orchestrator","component":"daemon","channel":"stable","apiCompatibility":{"min":1,"max":1},"releaseNotes":"test","targets":[{` + target + `}]}`,
		"/assets/2": `{` + build + `,"sourceDate":"today",` + target + `}`,
		"/assets/3": digest + "  " + stem + ".tar.gz\n",
	}
	assets["/1/assets"] = fmt.Sprintf(`[
 {"id":1,"state":"uploaded","name":"ao-daemon.json","size":%d},
 {"id":2,"state":"uploaded","name":"%s.manifest.json","size":%d},
 {"id":3,"state":"uploaded","name":"%s.tar.gz.sha256","size":%d},
 {"id":4,"state":"uploaded","name":"%s.tar.gz","size":3}]`,
		len(assets["/assets/1"]), stem, len(assets["/assets/2"]), stem, len(assets["/assets/3"]), stem)
	previous := http.DefaultTransport
	http.DefaultTransport = assets
	t.Cleanup(func() { http.DefaultTransport = previous })

	// Legacy receipts record a release and matching VM stamp but neither
	// the daemon mode nor the paired host identity.
	oldDigest := strings.Repeat("d", 64)
	installed := state.HarnessBundle{
		Current: "/home/agent/.ao/host/releases/fork-" + oldDigest,
		SHA256:  oldDigest, ExecutableSHA256: strings.Repeat("e", 64),
		Release: &state.HarnessRelease{Repository: "nathanw-io/agent-orchestrator", Target: "daemon-linux-x64", Tag: "v1.0.0", SHA256: oldDigest},
	}
	st := &state.State{ID: "dev", SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Sandbox: state.VMRef{Name: "vm"}}, Harnesses: map[string]string{orchestrator: "vm"}, HarnessBundles: map[string]state.HarnessBundle{orchestrator: installed}}
	store := state.NewStore(flow.Env.SandboxDir("dev"))
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	plan, err := flow.CheckHarnessUpdate(t.Context(), "dev", orchestrator, false)
	if err != nil || plan.Offer == nil || plan.Offer.Release.Tag != "v2.0.0" {
		t.Fatal(plan, err)
	}
	for _, tc := range []struct{ mode, host string }{{"", ""}, {"", "host"}, {"asb", ""}, {"pinned", ""}} {
		t.Run(fmt.Sprintf("mode=%s,host=%s", tc.mode, tc.host), func(t *testing.T) {
			installed.UpdateMode, installed.HostID = tc.mode, tc.host
			st.HarnessBundles[orchestrator] = installed
			unlock, err := flow.lockHarness(t.Context(), "dev")
			if err != nil {
				t.Fatal(err)
			}
			err = store.SaveHarness(st)
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			for _, stable := range []bool{false, true} {
				saved, err := store.Load()
				if err != nil {
					t.Fatal(err)
				}
				receipt, ok := saved.HarnessBundles[orchestrator]
				if !ok || receipt.UpdateMode != tc.mode || receipt.HostID != tc.host {
					t.Fatalf("stored mode=%q host=%q, want mode=%q host=%q", receipt.UpdateMode, receipt.HostID, tc.mode, tc.host)
				}
				plan, err := flow.UpdateHarness(t.Context(), "dev", orchestrator, HarnessUpdateOptions{Stable: stable})
				if err == nil || !strings.Contains(err.Error(), "asb harness orchestrator dev") || plan.Offer != nil {
					t.Errorf("receipt=%+v, stable=%v: entered unclaimed deployment or missing launch guidance: %v, %v", tc, stable, plan, err)
				}
			}
		})
	}
}
