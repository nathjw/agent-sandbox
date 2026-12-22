package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/oauth"

	"github.com/spf13/cobra"
)

func TestJSONConsole(t *testing.T) {
	for _, code := range []int{cli.ExitOK, cli.ExitFailure} {
		withEnv(t, testEnv(t))
		var stdout, diagnostics bytes.Buffer
		env.Console.Err = &diagnostics
		cmd := &cobra.Command{}
		cmd.SetOut(&stdout)
		beginJSON(cmd)
		env.Console.Info("config repo updated: example")
		env.Console.WriteWarning("offline")
		if code != 0 {
			env.Console.WriteError("item %d failed", 2)
		}
		if got := finishJSON(code); got != code {
			t.Fatal(got)
		}
		if !strings.Contains(diagnostics.String(), "config repo updated: example") || !strings.Contains(diagnostics.String(), "offline") {
			t.Fatal(diagnostics.String())
		}
		if code == 0 {
			var response contract.CompletionResponse
			if json.Unmarshal(stdout.Bytes(), &response) != nil || !response.OK {
				t.Fatal(stdout.String())
			}
		} else {
			var failure contract.FailureResponse
			if json.Unmarshal(stdout.Bytes(), &failure) != nil || failure.Code != "failed" || failure.Message != "item 2 failed" {
				t.Fatal(stdout.String())
			}
		}
	}
}

func TestJSONAuthStatus(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	var out bytes.Buffer
	cmd := findChild(t, newAuthCmd(), "status")
	cmd.SetOut(&out)
	beginJSON(cmd)
	provider := oauth.Claude()
	m := oauth.Manager{Root: env.StateRoot, Provider: provider}
	expires := time.Unix(1700000000, 0).UTC()
	token := oauth.Token{AccessToken: "private-access", RefreshToken: "private-refresh", Scopes: provider.Scopes, ExpiresAt: expires.UnixMilli(), RefreshTokenExpiresAt: expires.Add(time.Hour).UnixMilli()}
	if err := m.Save(token); err != nil {
		t.Fatal(err)
	}
	if err := runLeaf(t, cmd, "claude"); err != nil {
		t.Fatal(err)
	}
	var status contract.AuthStatusResponse
	if err := json.Unmarshal(out.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "private") || len(status.Providers) != 1 || status.Renewal == nil {
		t.Fatal("unexpected credential or status metadata")
	}
	row := status.Providers[0]
	if row.Provider != "claude" || !row.Configured || row.AccessExpires != expires.Format(time.RFC3339) || row.LoginEnds != expires.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("wrong status: %+v", row)
	}
}

func TestGatewayLogRecords(t *testing.T) {
	withEnv(t, testEnv(t))
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	beginJSON(cmd)
	code := streamGatewayLogs(func(_ context.Context, _ string, emit func(string)) (int, error) {
		for _, line := range []string{"1697779200.123 10.42.5.10 TCP_TUNNEL/200 403 CONNECT allowed.example:443 -", "1697779200.124 10.42.5.10 TCP_DENIED/403 0 CONNECT blocked.example:443 -", "a note with \"quotes\""} {
			emit(line)
		}
		return 0, nil
	})
	if finishJSON(code) != cli.ExitOK {
		t.Fatal(out.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatal(out.String())
	}
	for i, line := range lines[:3] {
		var row contract.GatewayLogResponse
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if row.Traffic != nil || row.Line != "a note with \"quotes\"" {
				t.Fatal(row)
			}
			continue
		}
		if row.Traffic == nil || row.Traffic.Denied != (i == 1) || row.Traffic.Success != (i == 0) || row.Traffic.Method != "CONNECT" {
			t.Fatal(line)
		}
	}
	if lines[3] != `{"ok":true}` {
		t.Fatal(lines[3])
	}
}

func TestTerminalCommandPreservesArguments(t *testing.T) {
	for _, platform := range []string{"windows", "darwin", "linux"} {
		_, args := terminalCommand(platform, "a b", []string{"run", "box", "--workspace", "docs", "--agent", "codex"})
		if got := args[len(args)-7:]; strings.Join(got, "|") != "a b|run|box|--workspace|docs|--agent|codex" {
			t.Fatal(got)
		}
	}
}

func TestGatewayLogRemoteFailure(t *testing.T) {
	withEnv(t, testEnv(t))
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	beginJSON(cmd)
	code := finishJSON(streamGatewayLogs(func(_ context.Context, _ string, emit func(string)) (int, error) {
		emit("last line")
		return 7, nil
	}))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var failure contract.FailureResponse
	if code != cli.ExitFailure || len(lines) != 2 || !strings.Contains(lines[0], "last line") ||
		json.Unmarshal([]byte(lines[1]), &failure) != nil || failure.Code != "failed" || !strings.Contains(failure.Message, "status 7") {
		t.Fatalf("exit %d, output %s", code, out.String())
	}
}

func TestJSONTerminalSandboxID(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	withEnv(t, testEnv(t))
	old := openTerminal
	t.Cleanup(func() { openTerminal = old })
	for _, tc := range []struct {
		cmd        *cobra.Command
		args, want []string
	}{
		{newRunCmd(), []string{"--workspace", "docs", "--", "--model", "test"}, []string{"run", "project", "--workspace", "docs", "--", "--model", "test"}},
		{newShellCmd(), nil, []string{"shell", "project", "--workspace", ""}},
		{findChild(t, newGatewayCmd(), "shell"), nil, []string{"gateway", "shell", "project"}},
		{newRunCmd(), []string{"other"}, []string{"run", "other", "--workspace", ""}},
	} {
		var got []string
		openTerminal = func(args []string) error { got = args; return nil }
		tc.cmd.SetOut(&bytes.Buffer{})
		beginJSON(tc.cmd)
		if err := tc.cmd.ParseFlags(tc.args); err != nil {
			t.Fatal(err)
		}
		if err := runLeaf(t, tc.cmd, tc.cmd.Flags().Args()...); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("terminal args %q, want %q", got, tc.want)
		}
	}
}

func TestJSONTerminalRejectsFlagAsSandboxID(t *testing.T) {
	project := filepath.Join(t.TempDir(), "--help")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	withEnv(t, testEnv(t))
	old := openTerminal
	t.Cleanup(func() { openTerminal = old })
	openTerminal = func([]string) error { t.Fatal("unexpected launch"); return nil }
	cmd := newRunCmd()
	cmd.SetOut(&bytes.Buffer{})
	beginJSON(cmd)
	if code := mapExit(runLeaf(t, cmd)); code != cli.ExitUsage {
		t.Fatalf("exit %d, want usage error", code)
	}
}
