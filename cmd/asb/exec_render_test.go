package main

import (
	"strings"
	"testing"

	"asb/internal/guest"
)

// renderExecCommand must preserve the user's argv boundaries: the pre-fix
// space-join collapsed `sh -c '<payload>'` into bare words (payload became
// $0/$1, pipes and quoting never reached the guest).
func TestRenderExecCommandQuotesEachElement(t *testing.T) {
	cases := []struct {
		name string
		fwd  []string
		want string
	}{
		{
			name: "simple tokens unchanged",
			fwd:  []string{"go", "test", "./..."},
			want: "'go' 'test' './...'",
		},
		{
			name: "sh -c payload stays one element",
			fwd:  []string{"sh", "-c", "echo hi; ls -la /tmp"},
			// the payload must be one quoted unit, not four bare words
			want: `'sh' '-c' 'echo hi; ls -la /tmp'`,
		},
		{
			name: "pipe survives inside payload",
			fwd:  []string{"sh", "-c", "echo aGkK | base64 -d"},
			want: `'sh' '-c' 'echo aGkK | base64 -d'`,
		},
		{
			name: "embedded single quote escaped POSIX-style",
			fwd:  []string{"sh", "-c", "echo 'quoted'"},
			want: `'sh' '-c' 'echo '\''quoted'\'''`,
		},
		{
			name: "path with spaces one element",
			fwd:  []string{"ls", "-la", "/data/my dir"},
			want: `'ls' '-la' '/data/my dir'`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderExecCommand(tc.fwd)
			if got != tc.want {
				t.Errorf("renderExecCommand(%q) =\n  %s\nwant\n  %s", tc.fwd, got, tc.want)
			}
		})
	}
	// invariant: the joined line starts with the first element quoted
	fwd := []string{"sh", "-c", "echo hi; printf '%s\\n' x"}
	line := renderExecCommand(fwd)
	if !strings.HasPrefix(line, "'sh'") {
		t.Errorf("first element not quoted: %s", line)
	}
	// single-element contract: rides raw (a whole command line the guest
	// shell parses - `asb exec -- sh -c '...'` style)
	if got := renderExecCommand([]string{"sh -c 'echo hi; ls'"}); got != "sh -c 'echo hi; ls'" {
		t.Errorf("single element must ride raw, got %q", got)
	}
	_ = guest.POSIXSingleQuote // keep the import pinned (the contract it implements)
}
