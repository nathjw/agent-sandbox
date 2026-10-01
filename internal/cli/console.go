package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Console is the human-facing output surface (§cli): WriteLine (info) /
// WriteWarning / WriteError (stderr); success lines plain; colors honored
// unless NO_COLOR.
type Console struct {
	Out, Err    io.Writer
	NoColor     bool
	spinnerMu   sync.Mutex
	spinnerOn   bool
	spinnerMsg  string
	spinnerFD   *os.File
	spinnerDone chan struct{}
}

// NewConsole wires console writers; NO_COLOR in the env disables color.
func NewConsole() *Console {
	return &Console{
		Out:     os.Stdout,
		Err:     os.Stderr,
		NoColor: os.Getenv("NO_COLOR") != "",
	}
}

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

// Step prints a step header "[step-id] <description>" (§cli).
func (c *Console) Step(id, description string) {
	c.WriteLine(fmt.Sprintf("[%s] %s", id, description))
}

// WriteLine writes an info line to stdout.
func (c *Console) WriteLine(format string, args ...any) {
	c.spinnerMu.Lock()
	on := c.spinnerOn
	c.spinnerMu.Unlock()
	if on {
		c.StopSpin()
	}
	fmt.Fprintf(c.Out, strings.TrimSuffix(format, "\n")+"\n", args...)
}

// Info aliases WriteLine (the orchestrator surface name).
func (c *Console) Info(format string, args ...any) { c.WriteLine(format, args...) }

// WriteWarning writes a yellow warning (stderr, §cli).
func (c *Console) WriteWarning(format string, args ...any) {
	fmt.Fprintf(c.Err, "%s\n", c.color(ansiYellow, "warning: "+fmt.Sprintf(format, args...)))
}

// Warn aliases WriteWarning (the orchestrator surface name).
func (c *Console) Warn(format string, args ...any) { c.WriteWarning(format, args...) }

// WriteError writes a red error (stderr, §cli).
func (c *Console) WriteError(format string, args ...any) {
	fmt.Fprintf(c.Err, "%s\n", c.color(ansiRed, "error: "+fmt.Sprintf(format, args...)))
}

// Success writes a plain success line (green when colored).
func (c *Console) Success(format string, args ...any) {
	fmt.Fprintln(c.Out, c.color(ansiGreen, fmt.Sprintf(format, args...)))
}

// Spin shows a spinner with live status text (plain \r-rewrite; no TUI dep,
// §cli). fn runs with the spinner active; mid-flight status updates via the
// returned Set function. Returns fn's result.
func (c *Console) Spin(label string, fn func(set func(status string)) error) error {
	stop := c.StartSpin(label)
	defer stop()
	set := func(status string) {
		c.spinnerMu.Lock()
		c.spinnerMsg = label + " — " + status
		c.spinnerMu.Unlock()
	}
	set("…")
	return fn(set)
}

var spinnerFrames = []string{"|", "/", "-", "\\"}

// StartSpin launches the rewrite loop on stderr; returns the stop func.
func (c *Console) StartSpin(label string) (stop func()) {
	f, ok := c.Err.(*os.File)
	c.spinnerMu.Lock()
	c.spinnerOn = ok // tty only: no \r spam into pipes
	c.spinnerMsg = label
	c.spinnerFD = f
	done := make(chan struct{})
	c.spinnerDone = done
	if !ok {
		// non-tty: print the label once
		c.spinnerMu.Unlock()
		fmt.Fprintf(c.Err, "%s\n", label)
		return func() {}
	}
	c.spinnerMu.Unlock()
	go func() {
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		i := 0
		for {
			select {
			case <-done:
				fmt.Fprintf(f, "\r\033[K")
				return
			case <-ticker.C:
				c.spinnerMu.Lock()
				msg := c.spinnerMsg
				c.spinnerMu.Unlock()
				fmt.Fprintf(f, "\r%s %s", spinnerFrames[i%len(spinnerFrames)], msg)
				i++
			}
		}
	}()
	return func() {
		c.spinnerMu.Lock()
		c.spinnerOn = false
		close(done)
		c.spinnerMu.Unlock()
	}
}

// StopSpin clears an active spinner (used before interleaved output).
func (c *Console) StopSpin() {
	c.spinnerMu.Lock()
	if !c.spinnerOn {
		c.spinnerMu.Unlock()
		return
	}
	done := c.spinnerDone
	c.spinnerOn = false
	c.spinnerMu.Unlock()
	if done != nil {
		<-done
	}
	if c.spinnerFD != nil {
		fmt.Fprintf(c.spinnerFD, "\r\033[K")
	}
}
