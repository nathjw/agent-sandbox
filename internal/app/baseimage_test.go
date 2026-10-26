package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"asb/internal/state"
	"asb/internal/vmfactory"
)

// The advisory names both digests and the two-step remedy, and stays silent
// when there is nothing to say (no observation, untracked template, current).
func TestBaseImageAdvisory(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	store := state.NewBuildInfoStore(env.StateRoot)

	// nothing built yet → silent
	if got := BaseImageAdvisory(env, "sbx"); got != "" {
		t.Errorf("unbuilt advisory = %q, want empty", got)
	}

	write := func(t *testing.T, entry *state.TemplateBuildInfo, remote *state.RemoteImageInfo) {
		t.Helper()
		bi := &state.BuildInfo{Images: map[string]*state.TemplateBuildInfo{}, Remote: remote}
		if entry != nil {
			bi.Set(state.ImageKeySandbox, entry)
		}
		if err := store.Save(bi); err != nil {
			t.Fatal(err)
		}
	}

	remote := &state.RemoteImageInfo{SHA256: strings.Repeat("a", 64), CheckedAt: time.Now()}
	current := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1", BaseImageHash: remote.SHA256}
	write(t, current, remote)
	if got := BaseImageAdvisory(env, "sbx"); got != "" {
		t.Errorf("current base advisory = %q, want empty", got)
	}

	write(t, &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1"}, remote)
	if got := BaseImageAdvisory(env, "sbx"); got != "" {
		t.Errorf("untracked template advisory = %q, want empty", got)
	}

	behind := &state.TemplateBuildInfo{TemplateVmName: "asb-sbx-t-1", BaseImageHash: strings.Repeat("b", 64)}
	write(t, behind, remote)
	got := BaseImageAdvisory(env, "sbx")
	if got == "" {
		t.Fatal("a stale base must produce an advisory")
	}
	for _, want := range []string{"newer Ubuntu base image", "aaaaaaaaaaaa", "bbbbbbbbbbbb", "asb build", "asb delete sbx", "asb new sbx"} {
		if !strings.Contains(got, want) {
			t.Errorf("advisory missing %q:\n%s", want, got)
		}
	}
}

// The daily probe stamps the observation when the fetch succeeds, is skipped
// when the cached observation is fresh, and leaves CheckedAt untouched when the
// fetch fails (so the next run retries).
func TestCheckBaseImageUpdate(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	store := state.NewBuildInfoStore(env.StateRoot)

	restore := vmfactory.SetRemoteBaseProbeForTests(func(context.Context) (string, error) {
		return strings.Repeat("c", 64), nil
	})
	t.Cleanup(restore)

	CheckBaseImageUpdate(context.Background(), env)
	bi, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if bi.Remote == nil || bi.Remote.SHA256 != strings.Repeat("c", 64) {
		t.Fatalf("Remote = %+v, want the probed digest", bi.Remote)
	}
	if bi.Remote.CheckedAt.IsZero() {
		t.Error("CheckedAt not stamped")
	}

	// fresh observation → the probe is not called again
	called := false
	restore2 := vmfactory.SetRemoteBaseProbeForTests(func(context.Context) (string, error) {
		called = true
		return "", nil
	})
	defer restore2()
	CheckBaseImageUpdate(context.Background(), env)
	if called {
		t.Error("probe ran inside the 24h window")
	}

	// failure → no stamp change, no error
	old := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	bi.Remote.CheckedAt = old
	if err := store.Save(bi); err != nil {
		t.Fatal(err)
	}
	restore3 := vmfactory.SetRemoteBaseProbeForTests(func(context.Context) (string, error) {
		return "", context.DeadlineExceeded
	})
	defer restore3()
	CheckBaseImageUpdate(context.Background(), env)
	after, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !after.Remote.CheckedAt.Equal(old) {
		t.Errorf("CheckedAt moved on a failed probe: %v", after.Remote.CheckedAt)
	}
}
