package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
)

// Console is the human-facing output surface: WriteLine (info) /
// WriteWarning / WriteError (stderr); success lines plain; colors honored
// unless NO_COLOR. Long operations run under Console.Task (tui.go): a
// bubbletea v2 mini-TUI on a tty, plain lines otherwise.
type Console struct {
	Out, Err io.Writer
	JSON     *JSONOutput
	NoColor  bool
	debug    bool // --debug: task views echo every line to stdout (full history)
	activeMu sync.Mutex
	active   *TaskHandle // set while a Task TUI is on screen
}

// JSONOutput tracks one invocation's response separately from the task log.
type JSONOutput struct {
	Writer    io.Writer
	Sent      bool
	Err       error
	LastError string
}

// NewConsole wires console writers; NO_COLOR in the env disables color.
func NewConsole() *Console {
	return &Console{
		Out:     os.Stdout,
		Err:     os.Stderr,
		NoColor: os.Getenv("NO_COLOR") != "",
	}
}

// SetDebug wires the --debug flag: task views keep a full echo history on
// stdout instead of the rolling 4-line window (timing lines survive).
func (c *Console) SetDebug(debug bool) { c.debug = debug }

const (
	ansiGreen  = "\x1b[32m"
	ansiRed    = "\x1b[31m"
	ansiYellow = "\x1b[33m"
	ansiReset  = "\x1b[0m"
)

func (c *Console) color(code, s string) string {
	if c.NoColor {
		return s
	}
	return code + s + ansiReset
}

// Step prints a step header "[step-id] <description>". On a color
// terminal the step id gets an accent tint.
func (c *Console) Step(id, description string) {
	line := fmt.Sprintf("[%s] %s", id, description)
	if !c.NoColor && isTTYWriter(c.Out) {
		line = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).
			Render("["+id+"]") + " " + description
	}
	c.WriteLine("%s", line)
}

// Banner prints the create-completion banner: plain layout for
// non-tty/NO_COLOR, lipgloss panel for a color terminal.
func (c *Console) Banner(d BannerData) {
	plain := c.NoColor || !isTTYWriter(c.Out)
	fmt.Fprint(c.Out, RenderBanner(d, plain))
}

// setActive points console writes at the active task (nil = plain output).
func (c *Console) setActive(t *TaskHandle) {
	c.activeMu.Lock()
	c.active = t
	c.activeMu.Unlock()
}

// WriteLine writes an info line to stdout, or into the active task view.
func (c *Console) WriteLine(format string, args ...any) {
	c.activeMu.Lock()
	t := c.active
	c.activeMu.Unlock()
	if t != nil {
		t.Line(format, args...)
		return
	}
	fmt.Fprintf(c.Out, strings.TrimSuffix(format, "\n")+"\n", args...)
}

// Info aliases WriteLine (the orchestrator surface name).
func (c *Console) Info(format string, args ...any) { c.WriteLine(format, args...) }

// WriteWarning writes a yellow warning (stderr); into the task view
// when one is active.
func (c *Console) WriteWarning(format string, args ...any) {
	c.activeMu.Lock()
	t := c.active
	c.activeMu.Unlock()
	if t != nil {
		t.Line("%s", "warning: "+fmt.Sprintf(format, args...))
		return
	}
	fmt.Fprintf(c.Err, "%s\n", c.color(ansiYellow, "warning: "+fmt.Sprintf(format, args...)))
}

// Warn aliases WriteWarning (the orchestrator surface name).
func (c *Console) Warn(format string, args ...any) { c.WriteWarning(format, args...) }

// WriteError writes a red error (stderr).
func (c *Console) WriteError(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	if c.JSON != nil {
		c.activeMu.Lock()
		c.JSON.LastError = message
		c.activeMu.Unlock()
	}
	fmt.Fprintf(c.Err, "%s\n", c.color(ansiRed, "error: "+message))
}

// Success writes a plain success line (green when colored).
func (c *Console) Success(format string, args ...any) {
	fmt.Fprintln(c.Out, c.color(ansiGreen, fmt.Sprintf(format, args...)))
}
