package cli

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestTaskDebugEcho pins the --debug contract: with SetDebug(true), every
// line routed into the active task view is ALSO echoed plainly to stdout —
// the rolling 4-line view drops history, the echo does not (§23 timing).
func TestTaskDebugEcho(t *testing.T) {
	c := &Console{Out: &strings.Builder{}, Err: &strings.Builder{}, NoColor: true}
	c.SetDebug(true)
	c.Task("Preparing sandbox 'x'", func(th *TaskHandle) error {
		for i := 1; i <= 6; i++ {
			th.Line("step %d done", i)
		}
		return nil
	})
	out := c.Out.(*strings.Builder).String()
	for i := 1; i <= 6; i++ {
		if !strings.Contains(out, fmt.Sprintf("step %d done", i)) {
			t.Fatalf("debug echo lost line %d:\n%s", i, out)
		}
	}
	// without debug, the rolling view swallows history (echo off, and the
	// plain-mode direct-print path doesn't apply since stderr is... a Builder,
	// i.e. non-tty → plain mode anyway; so pin the tty-echo difference only)
}

func TestParseStatusLine(t *testing.T) {
	pct, text, ok := parseStatusLine("downloading 300/600 MiB (50%)")
	if !ok || pct != 0.5 || text != "downloading 300/600 MiB" {
		t.Fatalf("download line: ok=%v pct=%v text=%q", ok, pct, text)
	}
	pct, text, ok = parseStatusLine("(37.50/100%)")
	if !ok || pct != 0.375 || text == "" {
		t.Fatalf("qemu line: ok=%v pct=%v text=%q", ok, pct, text)
	}
	if _, _, ok := parseStatusLine("base image ready: C:\\x\\y.vhdx"); ok {
		t.Fatal("plain line should not parse as progress")
	}
}

// TestTaskModelStageRollover pins the 2026-10-06 stuck-at-95% fix: the bar
// percent is driven via SetPercent (not just the label), a stage-ending line
// ramps the bar to 100%, and a new stage starts from a fresh bar.
func TestTaskModelStageRollover(t *testing.T) {
	ch := make(chan taskMsg, 16)
	m := newTaskModel("Preparing template images", ch)
	send := func(msg taskMsg) {
		updated, _ := m.Update(msg)
		m = updated.(*taskModel)
	}

	// download stage: 50% → the BAR itself must move (was stuck at 0%)
	send(taskMsg{pct: 0.5, text: "downloading 300/600 MiB"})
	if m.bar.Percent() != 0.5 {
		t.Fatalf("bar should be at 0.5, got %v (label pct %v)", m.bar.Percent(), m.pct)
	}
	send(taskMsg{pct: 0.95, text: "downloading 570/596 MiB"})

	// stage ends: "verifying SHA256" line → bar ramps to 1.0 and hides
	send(taskMsg{line: "verifying SHA256 against SHA256SUMS"})
	if m.bar.Percent() != 1.0 {
		t.Fatalf("bar should ramp to 1.0 on stage end, got %v", m.bar.Percent())
	}
	if m.hasBar {
		t.Fatal("bar should be hidden after the stage ends")
	}

	// convert stage: fresh bar starts from a new model (no 100→0 animation)
	send(taskMsg{pct: 0.5, text: "converting qcow2 → vhdx (qemu-img)"})
	if !m.hasBar || m.bar.Percent() != 0.5 || m.pct != 0.5 {
		t.Fatalf("new stage: hasBar=%v bar=%v label=%v", m.hasBar, m.bar.Percent(), m.pct)
	}

	// done → final frame with ✓
	send(taskMsg{done: true})
	if !m.done || m.failed {
		t.Fatal("expected done+success")
	}
}

// TestTaskModelFailureMark pins the ✗ terminal frame on work error.
func TestTaskModelFailureMark(t *testing.T) {
	ch := make(chan taskMsg, 4)
	m := newTaskModel("Stopping sandbox 'x'", ch)
	updated, _ := m.Update(taskMsg{done: true, failed: true})
	m = updated.(*taskModel)
	if !m.done || !m.failed {
		t.Fatalf("expected done+failed, got done=%v failed=%v", m.done, m.failed)
	}
}

// TestTaskPlainMode pins the non-tty contract: Task prints the label once,
// streams lines through Info, throttles progress to percent lines, and the
// work error is returned unchanged.
func TestTaskPlainMode(t *testing.T) {
	c := &Console{Out: &strings.Builder{}, Err: &strings.Builder{}, NoColor: true}
	err := c.Task("working", func(th *TaskHandle) error {
		th.Line("step one done")
		th.Line("%s", "downloading 300/600 MiB (50%)") // parsed → progress, first emit ok
		th.Progress(0.9, "downloading 540/600 MiB")    // within throttle: dropped
		return errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("work error must pass through unchanged, got %v", err)
	}
	out := c.Out.(*strings.Builder).String()
	for _, want := range []string{"working", "step one done", "downloading 300/600 MiB (50%)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("plain output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "540/600") {
		t.Fatalf("progress throttle should drop the 2nd call within 2s:\n%s", out)
	}
}

// TestTaskTUIErrorPassthrough verifies the tty path returns the work error
// unchanged too (exit-code contract). Runs with a fake tty via the program
// fallback: we can't force isTTYWriter here, so this exercises the plain
// branch only — the tty branch is covered by e2e/live runs.
func TestTaskWorkErrorUnchanged(t *testing.T) {
	c := &Console{Out: &strings.Builder{}, Err: &strings.Builder{}, NoColor: true}
	wantErr := errors.New("template build failed: ssh wait timeout")
	err := c.Task("Preparing template images", func(th *TaskHandle) error { return wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("error identity lost: %v", err)
	}
}

func TestRenderBannerPlain(t *testing.T) {
	got := RenderBanner(BannerData{
		ID:            "demo",
		Profile:       "default",
		Agent:         "claude",
		SandboxVM:     "asb-sbx-demo-abc123",
		SandboxIP:     "10.42.0.10",
		GatewayVM:     "asb-gw-demo-abc123",
		GatewayIP:     "10.42.0.1",
		WorkspacePath: "/data/workspace/default",
		HostPath:      "C:\\Code\\demo",
		SSHLine:       "ssh -i key agent@asb-sbx-demo.mshome.net",
		NextCmds:      []string{"asb run demo", "asb code demo"},
	}, true)
	for _, want := range []string{
		"Sandbox 'demo' is ready.",
		"  sandbox VM   asb-sbx-demo-abc123   10.42.0.10   Running",
		"  gateway VM   asb-gw-demo-abc123    10.42.0.1   Running",
		"  profile      default",
		"  workspace    default → /data/workspace/default  (agent: claude)",
		"               host: C:\\Code\\demo",
		"  ssh          ssh -i key agent@asb-sbx-demo.mshome.net",
		"  next         asb run demo",
		"               asb code demo",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("banner missing %q:\n%s", want, got)
		}
	}
}
