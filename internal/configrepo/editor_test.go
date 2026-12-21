package configrepo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const profilePath = "profiles/demo/profile.json"

func editorFixture(t *testing.T) (string, string, Change) {
	t.Helper()
	repo := initRepo(t, map[string]string{
		profilePath:                `{"distro":"ubuntu","unknown":9007199254740993}`,
		"profiles/demo/ports.json": "{}",
		"agents/example/config/sub/settings.json": "{}\n",
		"harnesses/.gitkeep":                      "", "README.json": "{}",
	})
	root := t.TempDir()
	_, sha, _, err := Sync(root, repo, "", true)
	if err != nil {
		t.Fatal(err)
	}
	return root, repo, Change{Repository: repo, Base: sha, Message: "Update profile", Files: map[string]string{profilePath: `{"distro":"ubuntu","unknown":9007199254740993,"active":true}`}}
}

func TestLocalConfigurationCommit(t *testing.T) {
	root, repo, c := editorFixture(t)
	d, err := Open(root)
	if err != nil || d.Mode != "local" || len(d.Files) != 3 || d.Files["agents/example/config/sub/settings.json"] != "{}\n" {
		t.Fatalf("%+v %v", d, err)
	}
	result, err := Publish(root, c)
	if err != nil || !result.Merged || result.Commit != headOf(t, repo) {
		t.Fatalf("%+v %v", result, err)
	}
	if git(repo, "show", "HEAD:"+profilePath) != c.Files[profilePath] || git(repo, "status", "--porcelain") != "" {
		t.Fatal("wrong file or dirty checkout")
	}
	if _, err := Publish(root, c); err == nil {
		t.Fatal("replayed old edit")
	}
}

func TestConfigurationEditsAreBoundToSnapshot(t *testing.T) {
	root, repo, c := editorFixture(t)
	for path, body := range map[string]string{profilePath: `{"distro":"bogus"}`, "profiles/demo/ports.json": `{"networkAllow":{"a":["https://invalid"]}}`, "../a.json": "{}", "README.json": "{}", "agents/example/config/sub/settings.json": "{"} {
		c.Files = map[string]string{path: body}
		if _, err := Publish(root, c); err == nil {
			t.Fatal(path)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, profilePath), []byte("private edit"), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(root)
	if err != nil || d.Mode != "readonly" || headOf(t, repo) != c.Base || strings.Contains(d.Files[profilePath], "private") {
		t.Fatal(d, err)
	}
}

func TestGitHubConfiguration(t *testing.T) {
	root, _, c := editorFixture(t)
	c.Repository = "org/config"
	if err := Save(root, &Config{URL: "git@github.com:org/config", LastCommit: c.Base}); err != nil {
		t.Fatal(err)
	}
	push, restricted, merged := false, false, false
	var writes []string
	api := func(method, path string, body, out any) error {
		if method != "GET" {
			writes = append(writes, path)
		}
		switch path {
		case "repos/org/config":
			v := out.(*gitRepo)
			v.Permissions.Push = push
			v.Squash = true
		case "repos/org/config/git/ref/heads/main":
			return json.Unmarshal([]byte(`{"object":{"sha":"`+c.Base+`"}}`), out)
		case "repos/org/config/rules/branches/main":
			if restricted {
				return json.Unmarshal([]byte(`[{"type":"update"}]`), out)
			}
		case "repos/org/config/git/trees", "repos/org/config/git/commits":
			out.(*gitObject).SHA = strings.Repeat("a", 40)
		case "repos/org/config/git/refs":
			if !strings.HasPrefix(body.(map[string]string)["ref"], "refs/heads/asb-config-") {
				t.Fatal(body)
			}
		case "repos/org/config/pulls":
			if body.(map[string]string)["base"] != "main" {
				t.Fatal(body)
			}
			return json.Unmarshal([]byte(`{"number":55}`), out)
		case "repos/org/config/pulls/55/merge":
			if method != "PUT" || body.(map[string]string)["sha"] != strings.Repeat("a", 40) {
				t.Fatal(body)
			}
			if merged {
				return json.Unmarshal([]byte(`{"merged":true,"sha":"`+strings.Repeat("b", 40)+`"}`), out)
			}
		}
		return nil
	}
	if _, err := publish(root, c, api); err == nil || len(writes) != 0 {
		t.Fatal("read-only user published")
	}
	push, restricted = true, true
	if _, err := publish(root, c, api); err == nil || len(writes) != 0 {
		t.Fatal("restricted branch published")
	}
	restricted = false
	result, err := publish(root, c, api)
	if err != nil || len(writes) != 4 || result.URL != "https://github.com/org/config/pull/55" || result.Merged {
		t.Fatal(writes, result, err)
	}
	c.Merge = true
	result, err = publish(root, c, api)
	if err != nil || result.Merged || !strings.Contains(result.Note, "manually") {
		t.Fatal(result, err)
	}
	merged = true
	result, err = publish(root, c, api)
	if err != nil || !result.Merged || result.Commit != strings.Repeat("b", 40) {
		t.Fatal(result, err)
	}
}

func TestPullForApplyChecksSourceAndMergedCommit(t *testing.T) {
	root, repo, c := editorFixture(t)
	result, err := Publish(root, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PullForApply(root, "other", result.Commit); err == nil {
		t.Fatal("switched source")
	}
	if _, err := PullForApply(root, repo, c.Base); err == nil {
		t.Fatal("stale main")
	}
	commit, err := PullForApply(root, repo, result.Commit)
	if err != nil || commit != result.Commit {
		t.Fatal(commit, err)
	}
	body, err := os.ReadFile(filepath.Join(root, profilePath))
	if err != nil || string(body) != c.Files[profilePath] {
		t.Fatal(string(body), err)
	}
}

func TestManualMergeChecksHeadTargetAndRepository(t *testing.T) {
	input := Published{URL: "https://github.com/org/config/pull/23", Commit: strings.Repeat("a", 40)}
	confirmed := strings.Repeat("b", 40)
	merged := false
	branch := "main"
	api := func(method, path string, body, result any) error {
		if method != "GET" || path != "repos/org/config/pulls/23" {
			t.Fatal(path)
		}
		out, _ := json.Marshal(map[string]any{"head": gitObject{SHA: strings.Repeat("a", 40)}, "base": map[string]string{"ref": branch}, "state": "open", "merged": merged, "merge_commit_sha": confirmed})
		return json.Unmarshal(out, result)
	}
	if p, err := checkMerge("org/config", input, api); err != nil || p.Merged {
		t.Fatal(p, err)
	}
	merged = true
	if p, err := checkMerge("org/config", input, api); err != nil || !p.Merged || p.Commit != confirmed {
		t.Fatal(p, err)
	}
	if _, err := checkMerge("another/config", input, api); err == nil {
		t.Fatal("changed repo")
	}
	branch = "different"
	if _, err := checkMerge("org/config", input, api); err == nil {
		t.Fatal("changed target")
	}
	branch = "main"
	input.Commit = confirmed
	if _, err := checkMerge("org/config", input, api); err == nil {
		t.Fatal("changed head")
	}
}
