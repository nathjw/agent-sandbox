package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"asb/internal/cli"
	"asb/internal/oauth"
)

func TestAuthStatusRedactsCredentialsAndLogoutDisablesSession(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	var out bytes.Buffer
	env.Console.Out = &out
	m := oauth.Manager{Root: env.StateRoot, Provider: oauth.Claude()}
	token := oauth.Token{AccessToken: "private-access-value", RefreshToken: "private-refresh-value", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: oauth.Claude().Scopes}
	if err := m.Save(token); err != nil {
		t.Fatal(err)
	}
	cmd := newAuthCmd()
	if !isGateFree(findChild(t, cmd, "status")) {
		t.Fatal("OAuth status requires a hypervisor")
	}
	if got := mapExit(runLeaf(t, findChild(t, cmd, "status"))); got != cli.ExitOK {
		t.Fatalf("status exit=%d", got)
	}
	if !strings.Contains(out.String(), "configured") || strings.Contains(out.String(), token.AccessToken) || strings.Contains(out.String(), token.RefreshToken) {
		t.Fatal("status fails to report safe metadata")
	}
	if got := mapExit(runLeaf(t, findChild(t, cmd, "logout"), "claude")); got != cli.ExitOK {
		t.Fatalf("logout exit=%d", got)
	}
	if tok, err := m.Load(); err != nil || tok != nil {
		t.Fatal("logout leaves a configured session")
	}
}

func TestAuthRejectsUnsupportedProvider(t *testing.T) {
	withEnv(t, testEnv(t))
	for _, verb := range []string{"login", "status", "logout"} {
		if got := mapExit(runLeaf(t, findChild(t, newAuthCmd(), verb), "unknown")); got != cli.ExitUsage {
			t.Fatalf("%s exit=%d", verb, got)
		}
	}
}
