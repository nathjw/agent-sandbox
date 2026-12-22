package main

import (
	"bytes"
	"encoding/json"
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
	for _, line := range []string{"1697779200.123 10.42.5.10 TCP_TUNNEL/200 403 CONNECT allowed.example:443 -", "1697779200.124 10.42.5.10 TCP_DENIED/403 0 CONNECT blocked.example:443 -", "a note with \"quotes\""} {
		respond(accessRecord(line))
	}
	finishJSON(cli.ExitOK)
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
