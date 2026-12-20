package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"asb/internal/distro"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

// The advisory names the distro, both digests and the two-step remedy, and
// stays silent when there is nothing to say (no observation, untracked
// template, current, or an unknown distro).
func TestBaseImageAdvisory(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	store := state.NewBuildInfoStore(env.StateRoot)

	if got := BaseImageAdvisory(env, "sbx", "ubuntu"); got != "" {
		t.Errorf("unbuilt advisory = %q, want empty", got)
	}

	write := func(t *testing.T, entry *state.TemplateBuildInfo, remote *state.RemoteImageInfo, distroID string) {
		t.Helper()
		bi := &state.BuildInfo{Images: map[string]*state.TemplateBuildInfo{}}
		if entry != nil {
			bi.Set(state.SandboxImageKeyFor(distroID), entry)
		}
		if remote != nil {
			bi.Remote = map[string]*state.RemoteImageInfo{distroID: remote}
		}
		if err := store.Save(bi); err != nil {
			t.Fatal(err)
		}
	}

	remote := &state.RemoteImageInfo{SHA256: strings.Repeat("a", 64), CheckedAt: time.Now()}
	write(t, &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1", BaseImageHash: remote.SHA256}, remote, "ubuntu")
	if got := BaseImageAdvisory(env, "sbx", "ubuntu"); got != "" {
		t.Errorf("current base advisory = %q, want empty", got)
	}

	write(t, &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1"}, remote, "ubuntu")
	if got := BaseImageAdvisory(env, "sbx", "ubuntu"); got != "" {
		t.Errorf("untracked template advisory = %q, want empty", got)
	}

	behind := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1", BaseImageHash: strings.Repeat("b", 64)}
	write(t, behind, remote, "ubuntu")
	got := BaseImageAdvisory(env, "sbx", "ubuntu")
	if got == "" {
		t.Fatal("a stale base must produce an advisory")
	}
	for _, want := range []string{"newer Ubuntu 24.04 LTS base image", "aaaaaaaaaaaa", "bbbbbbbbbbbb", "asb build", "asb delete sbx", "asb new sbx"} {
		if !strings.Contains(got, want) {
			t.Errorf("advisory missing %q:\n%s", want, got)
		}
	}

	// a kali sandbox is judged against kali's own observation
	write(t, &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-k-t", BaseImageHash: strings.Repeat("c", 64)},
		&state.RemoteImageInfo{SHA256: strings.Repeat("c", 64), CheckedAt: time.Now()}, "kali")
	if got := BaseImageAdvisory(env, "sbx", "kali"); got != "" {
		t.Errorf("current kali base advisory = %q, want empty", got)
	}
}

// The daily probe stamps the observation for the distro, is skipped when that
// distro's cached observation is fresh, and leaves CheckedAt untouched when the
// fetch fails (so the next run retries).
func TestCheckBaseImageUpdate(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	store := state.NewBuildInfoStore(env.StateRoot)

	probe := func(sha string, err error) func() {
		return vmfactory.SetRemoteBaseProbeForTests(func(context.Context, distro.Distro) (string, string, error) {
			return sha, "image.img", err
		})
	}

	restore := probe(strings.Repeat("c", 64), nil)
	t.Cleanup(restore)
	CheckBaseImageUpdate(context.Background(), env, "ubuntu")
	bi, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if bi.Remote["ubuntu"] == nil || bi.Remote["ubuntu"].SHA256 != strings.Repeat("c", 64) {
		t.Fatalf("ubuntu remote = %+v", bi.Remote["ubuntu"])
	}
	if bi.Remote["ubuntu"].CheckedAt.IsZero() {
		t.Error("CheckedAt not stamped")
	}
	if bi.Remote["kali"] != nil {
		t.Error("a ubuntu probe must not stamp kali")
	}

	// fresh observation → the probe is not called again
	called := false
	restore2 := vmfactory.SetRemoteBaseProbeForTests(func(context.Context, distro.Distro) (string, string, error) {
		called = true
		return "", "", nil
	})
	defer restore2()
	CheckBaseImageUpdate(context.Background(), env, "ubuntu")
	if called {
		t.Error("probe ran inside the 24h window")
	}

	// a different distro is still due
	checkBaseImageUpdate(context.Background(), env, "kali", "arm64")
	if called {
		t.Error("unsupported architecture probed the x86 image")
	}
	checkBaseImageUpdate(context.Background(), env, "kali", "amd64")
	if !called {
		t.Error("an unchecked distro must be probed")
	}
	called = false

	// failure → no stamp change, no error
	old := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	bi, _ = store.Load()
	bi.Remote["ubuntu"].CheckedAt = old
	if err := store.Save(bi); err != nil {
		t.Fatal(err)
	}
	restore3 := probe("", context.DeadlineExceeded)
	defer restore3()
	CheckBaseImageUpdate(context.Background(), env, "ubuntu")
	after, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !after.Remote["ubuntu"].CheckedAt.Equal(old) {
		t.Errorf("CheckedAt moved on a failed probe: %v", after.Remote["ubuntu"].CheckedAt)
	}
}

// A pre-distro state record reads as Ubuntu; a recorded one wins.
func TestSandboxDistroID(t *testing.T) {
	if got := sandboxDistroID(&state.State{}); got != "ubuntu" {
		t.Errorf("empty record = %q, want ubuntu", got)
	}
	if got := sandboxDistroID(&state.State{Config: state.Config{Distro: "kali"}}); got != "kali" {
		t.Errorf("kali record = %q", got)
	}
	if got := sandboxDistroID(nil); got != "ubuntu" {
		t.Errorf("nil state = %q, want ubuntu", got)
	}
}
