// Package firstrun also owns the per-invocation file log (§02 logging):
// ~/.asb/logs/<yyyyMMdd-HHmmss>-<verb>.log — structured key=value lines.
// Every invocation appends a summary (verb, argv counts, duration, exit);
// the debug surface (§23: --debug / ASB_DEBUG=1) adds PowerShell + SSH argv
// logging with secret values REDACTED (callers pass already-redacted
// fingerprints; this layer never sees revealed values).
package firstrun

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// InvLog is one invocation's file log. Nil-safe: a nil *InvLog discards.
type InvLog struct {
	mu     sync.Mutex
	f      *os.File
	verb   string
	start  time.Time
	closed bool
}

// OpenInvLog creates <stateRoot>/logs/<stamp>-<verb>.log (the logs/ dir is
// seeded eagerly by Ensure; MkdirAll keeps it lazy-safe).
func OpenInvLog(stateRoot, verb string) *InvLog {
	dir := filepath.Join(stateRoot, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	name := filepath.Join(dir, time.Now().Format("20060102-150405")+"-"+sanitizeVerb(verb)+".log")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	l := &InvLog{f: f, verb: verb, start: time.Now()}
	l.write("ts=%s verb=%s", l.start.UTC().Format(time.RFC3339), verb)
	return l
}

// Line appends one structured key=value line (pre-formatted by the caller).
func (l *InvLog) Line(format string, args ...any) {
	if l == nil {
		return
	}
	l.write(format, args...)
}

// Close stamps the duration + exit and closes the file.
func (l *InvLog) Close(exit int) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	fmt.Fprintf(l.f, "exit=%d duration=%s\n", exit, time.Since(l.start).Round(time.Millisecond))
	_ = l.f.Close()
}

func (l *InvLog) write(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.f, format+"\n", args...)
}

func sanitizeVerb(v string) string {
	out := make([]rune, 0, len(v))
	for _, r := range v {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			out = append(out, r)
		} else {
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "asb"
	}
	return string(out)
}
