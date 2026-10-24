package cli

// Task runs a long operation behind a bubbletea v2 mini-TUI (spinner +
// animated progress bar + status lines) when stderr is a terminal; plain
// lines otherwise (piped/e2e). The work function receives a TaskHandle and
// pushes updates; nothing here changes exit codes or output contracts.

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// taskMsg is one update pushed by the work function.
type taskMsg struct {
	line   string // non-empty → status line
	pct    float64
	text   string // non-empty → progress percent (0..1) + label
	done   bool
	failed bool // done + failed → ✗ in the final frame
}

// TaskHandle is the work function's reporting surface.
type TaskHandle struct {
	mu       sync.Mutex
	ch       chan taskMsg // nil = plain mode (direct console lines)
	console  *Console
	lastEmit time.Time // plain-mode progress throttle
	// quiet suppresses plain-mode status lines entirely (the TUI spinner
	// still shows them). Debug mode keeps echoing: --debug's whole point is
	// the full step history.
	quiet bool
}

// Line reports a mid-flight status line. Lines carrying a percent pattern
// (base-image download, qemu-img -p convert) are converted into progress
// updates; everything else is shown as-is.
func (t *TaskHandle) Line(format string, args ...any) {
	msg := format
	if len(args) > 0 { // pre-formatted strings must survive a second % pass
		msg = fmt.Sprintf(format, args...)
	}
	if pct, text, ok := parseStatusLine(msg); ok {
		t.Progress(pct, text)
		return
	}
	if !t.send(taskMsg{line: msg}) { // plain mode or TUI gone: direct print
		if t.quiet {
			return
		}
		t.console.Info("%s", msg)
	}
}

// Progress reports a 0..1 fraction with a label ("downloading 300/600 MiB").
func (t *TaskHandle) Progress(pct float64, text string) {
	pct = min(max(pct, 0), 1)
	t.mu.Lock()
	plain := t.ch == nil
	emit := plain && !t.quiet && time.Since(t.lastEmit) >= 2*time.Second
	if emit {
		t.lastEmit = time.Now()
	}
	t.mu.Unlock()
	if plain {
		if emit {
			t.console.Info("%s (%d%%)", text, int(pct*100))
		}
		return
	}
	t.send(taskMsg{pct: pct, text: text})
}

// send delivers a message to the TUI without ever blocking (updates are
// best-effort; a full/gone TUI drops them). Returns false for plain mode.
func (t *TaskHandle) send(m taskMsg) bool {
	t.mu.Lock()
	ch := t.ch
	t.mu.Unlock()
	if ch == nil {
		return false
	}
	select {
	case ch <- m:
	default:
	}
	return true
}

// Task runs fn under the task UI (or plain lines when stderr is not a tty,
// or ALWAYS under --debug: the full history of [step] lines and timing
// output is the point of debug mode, so no rolling view). While the TUI is
// active, console writes (Info/Warn/Step) route into the task view as status
// lines. fn's error is returned unchanged; fn runs exactly once.
func (c *Console) Task(label string, fn func(t *TaskHandle) error) error {
	return c.task(label, false, fn)
}

// TaskQuiet is Task without the plain-mode status lines: a piped invocation
// still runs fn, but only the spinner (on a tty) reports progress. The verb's
// own stdout stays clean, so `asb show | less` is not interleaved with
// "loading …" chatter. --debug still echoes (its contract is the history).
func (c *Console) TaskQuiet(label string, fn func(t *TaskHandle) error) error {
	return c.task(label, true, fn)
}

func (c *Console) task(label string, quiet bool, fn func(t *TaskHandle) error) error {
	// --debug always echoes (its contract is the full step history), so it
	// overrides quiet. A non-tty stderr has no spinner, so quiet suppresses
	// the plain lines there — the verb's own stdout stays clean.
	if c.debug || !isTTYWriter(c.Err) {
		echo := c.debug || !quiet
		if echo {
			c.Info("%s", label)
		}
		return fn(&TaskHandle{console: c, lastEmit: time.Now().Add(-2 * time.Second), quiet: !echo})
	}

	ch := make(chan taskMsg, 128)
	t := &TaskHandle{ch: ch, console: c, lastEmit: time.Now()}
	c.setActive(t)
	defer c.setActive(nil)

	m := newTaskModel(label, ch)
	// Input disabled: the task UI is non-interactive, and with input off
	// bubbletea skips terminal capability queries (mode 2026/2027 etc.) whose
	// replies otherwise leak into the shell after the program exits (#1590).
	p := tea.NewProgram(m, tea.WithOutput(c.Err), tea.WithInput(nil))

	errCh := make(chan error, 1)
	go func() {
		err := fn(t)
		select {
		case ch <- taskMsg{done: true, failed: err != nil}:
		default: // TUI gone: the plain-mode fallback already printed
		}
		errCh <- err
	}()

	if _, err := p.Run(); err != nil {
		// TUI itself failed (rare): degrade to plain output.
		if !quiet {
			c.Info("%s", label)
		}
		return <-errCh
	}
	// always leave a blank line after the task's final frame so the next
	// shell prompt / verb output starts clean.
	fmt.Fprint(c.Err, "\n")
	return <-errCh
}

// isTTYWriter reports whether w is a terminal (character device file).
func isTTYWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

// IsTTY is the exported tty check for verb-layer styling decisions.
func IsTTY(w io.Writer) bool { return isTTYWriter(w) }

// ---- bubbletea model ----

type taskModel struct {
	label  string
	ch     chan taskMsg
	sp     spinner.Model
	bar    progress.Model
	lines  []string // rolling status lines
	pct    float64
	hasBar bool
	text   string
	done   bool
	failed bool
}

func newTaskModel(label string, ch chan taskMsg) *taskModel {
	sp := spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		spinner.WithStyle(lipgloss.NewStyle().Foreground(lipgloss.Color("39"))),
	)
	return &taskModel{label: label, ch: ch, sp: sp, bar: newProgressBar()}
}

// newProgressBar builds the per-stage animated progress bar. The built-in
// percentage readout is disabled — the view formats its own (next to the
// stage text); bubbles would otherwise print a second identical "%".
func newProgressBar() progress.Model {
	return progress.New(progress.WithDefaultBlend(), progress.WithoutPercentage(), progress.WithWidth(36))
}

func (m *taskModel) Init() tea.Cmd {
	return tea.Batch(m.sp.Tick, waitTaskMsg(m.ch))
}

func waitTaskMsg(ch chan taskMsg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return taskMsg{done: true}
		}
		return msg
	}
}

func (m *taskModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.sp, cmd = m.sp.Update(msg)
		return m, cmd
	case progress.FrameMsg:
		pm, cmd := m.bar.Update(msg)
		m.bar = pm
		return m, cmd
	case taskMsg:
		if msg.done {
			m.done = true
			m.failed = msg.failed
			return m, tea.Quit
		}
		if msg.line != "" {
			// a plain status line ends the current progress stage: the
			// download → verify → convert phases report one after the other,
			// so a new line means the previous stage finished. Ramp the bar
			// to 100% (animated) and hide it until the next percent update.
			var ramp tea.Cmd
			if m.hasBar {
				ramp = m.bar.SetPercent(1)
				m.hasBar = false
			}
			m.lines = append(m.lines, msg.line)
			if len(m.lines) > 4 {
				m.lines = m.lines[len(m.lines)-4:]
			}
			if ramp != nil {
				return m, tea.Batch(ramp, waitTaskMsg(m.ch))
			}
		}
		if msg.text != "" {
			if !m.hasBar { // new stage: fresh bar (no 100→0 down-animation)
				m.bar = newProgressBar()
			}
			m.hasBar = true
			m.pct = msg.pct
			m.text = msg.text
			return m, tea.Batch(m.bar.SetPercent(m.pct), waitTaskMsg(m.ch))
		}
		return m, waitTaskMsg(m.ch)
	}
	return m, nil
}

func (m *taskModel) View() tea.View {
	var b strings.Builder
	b.WriteString("\n")
	for _, l := range m.lines {
		b.WriteString("  " + lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Render(l) + "\n")
	}
	if m.done {
		mark, col := "✓", "46"
		if m.failed {
			mark, col = "✗", "196"
		}
		b.WriteString("  " + lipgloss.NewStyle().Foreground(lipgloss.Color(col)).Render(mark) + " " + m.label + "\n")
		return tea.NewView(b.String())
	}
	b.WriteString("  " + m.sp.View() + " " + m.label + "\n")
	if m.hasBar {
		b.WriteString("  " + m.bar.View() + fmt.Sprintf(" %3.0f%%  %s\n", m.pct*100, m.text))
	}
	return tea.NewView(b.String())
}

// ---- status-line → progress parsing (CLI edge) ----

var (
	reDownload    = regexp.MustCompile(`downloading (\d+)/(\d+) MiB \((\d+)%\)`)
	reQemuPercent = regexp.MustCompile(`\((\d+(?:\.\d+)?)/100%\)`)
)

// parseStatusLine recognizes percent-bearing status lines emitted by
// vmfactory (base-image download, qemu-img -p convert) and returns the
// 0..1 fraction + display text. ok=false for everything else.
func parseStatusLine(line string) (pct float64, text string, ok bool) {
	if m := reDownload.FindStringSubmatch(line); m != nil {
		p, _ := strconv.ParseFloat(m[3], 64)
		return p / 100, fmt.Sprintf("downloading %s/%s MiB", m[1], m[2]), true
	}
	if m := reQemuPercent.FindStringSubmatch(line); m != nil {
		p, _ := strconv.ParseFloat(m[1], 64)
		return p / 100, "preparing base disk (from the verified qcow2)", true
	}
	return 0, "", false
}
