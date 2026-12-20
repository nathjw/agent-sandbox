package oauth

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"
)

// Login opens the provider's consent page and receives its code on loopback.
// State and PKCE bind the callback to this invocation; no token enters a URL.
func (m Manager) Login(ctx context.Context, showURL func(string), open func(string) error) error {
	if m.Provider.Name == "codex" {
		release, err := m.lock()
		if err != nil {
			return err
		}
		defer release()
		dir, err := m.nativeDirectory()
		if err != nil {
			return err
		}
		_, err = m.runCodex(ctx, dir, nil)
		return err
	}
	if dir, err := m.nativeDirectory(); err != nil {
		return err
	} else if dir != "" {
		if err := runNativeClaude(ctx, dir, true); err != nil {
			return err
		}
		t, err := ReadClaudeCredentials(dir)
		if err != nil {
			return err
		}
		return m.Save(*t)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	a, err := m.Provider.Begin(fmt.Sprintf("http://localhost:%d/callback", ln.Addr().(*net.TCPAddr).Port))
	if err != nil {
		return err
	}
	codes := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(a.State)) != 1 {
			http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "Authorization is not completed. Return to asb and retry.", http.StatusBadRequest)
			return
		}
		select {
		case codes <- code:
			fmt.Fprintln(w, "Authorization received. Return to asb to finish signing in.")
		default:
			http.Error(w, "Authorization is already received", http.StatusConflict)
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer srv.Close()
	go func() { _ = srv.Serve(ln) }()
	if showURL != nil {
		showURL(a.URL)
	}
	if open == nil {
		open = OpenBrowser
	}
	_ = open(a.URL) // The displayed URL also supports a manually opened browser.
	select {
	case code := <-codes:
		t, err := m.Provider.Exchange(ctx, a, code)
		if err != nil {
			return err
		}
		return m.Save(t)
	case <-ctx.Done():
		return fmt.Errorf("%s OAuth login did not complete: %w", m.Provider.Name, ctx.Err())
	}
}

func OpenBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
