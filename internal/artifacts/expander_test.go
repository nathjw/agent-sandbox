package artifacts

import (
	"testing"
	"testing/fstest"
)

func fsWith(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}

// Directive contract (§22 tier 1): own-line regex, indent re-applied, empty
// lines empty, trailing-newline dropped, missing include = error, nesting.
func TestExpandContract(t *testing.T) {
	tpl := "before:\n" +
		"  {{include:shared/a.sh}}\n" +
		"after"
	files := fsWith(map[string]string{
		"shared/a.sh": "line1\nline2\n\nline4\n",
	})
	got, err := ExpandFromFS(tpl, files)
	if err != nil {
		t.Fatal(err)
	}
	want := "before:\n" +
		"  line1\n" +
		"  line2\n" +
		"\n" + // empty stays truly empty — no trailing indent
		"  line4\n" +
		"after"
	if got != want {
		t.Errorf("expand:\n got %q\nwant %q", got, want)
	}
}

func TestExpandTrailingNewlineDropped(t *testing.T) {
	// "x\n" splits to ["x", ""] — the trailing element is dropped so the
	// include line is replaced by exactly the content lines.
	got, err := ExpandFromFS("{{include:f}}", fsWith(map[string]string{"f": "x\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if got != "x" {
		t.Errorf("got %q", got)
	}
}

func TestExpandMissingIncludeIsError(t *testing.T) {
	_, err := ExpandFromFS("{{include:nope}}", fsWith(nil))
	if err == nil || !contains(err.Error(), "unresolved template includes") {
		t.Errorf("missing include must error: %v", err)
	}
}

func TestExpandNoIndentNoEmptyLines(t *testing.T) {
	got, err := ExpandFromFS("A\n{{include:f}}\nB", fsWith(map[string]string{"f": "1\n\n2\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if got != "A\n1\n\n2\nB" {
		t.Errorf("got %q", got)
	}
}

func TestDirectiveMustOwnItsLine(t *testing.T) {
	// inline directive (text after it on the same line) must NOT expand
	got, err := ExpandFromFS("x {{include:f}} y", fsWith(map[string]string{"f": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if got != "x {{include:f}} y" {
		t.Errorf("inline directive expanded: %q", got)
	}
}

func TestSubstitutePubkey(t *testing.T) {
	if got := SubstitutePubkey("k= {{ASB_HOST_SSH_PUBKEY}} v", "ssh-ed25519 AAA"); got != "k= ssh-ed25519 AAA v" {
		t.Errorf("got %q", got)
	}
}

func TestRenderFullSequence(t *testing.T) {
	files := fsWith(map[string]string{"shared/s.sh": "echo hi\n"})
	tpl := "# comment\n{{include:shared/s.sh}}\n{{ASB_HOST_SSH_PUBKEY}}\n"
	got, err := Render(tpl, "PUBKEY", files)
	if err != nil {
		t.Fatal(err)
	}
	if got != "# comment\necho hi\nPUBKEY\n" {
		t.Errorf("got %q", got)
	}
	// unresolved pubkey token → error
	if _, err := Render(tpl, "", files); err == nil {
		t.Error("empty pubkey must leave the token → Render errors")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
