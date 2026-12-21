package configrepo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var githubURL = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([a-zA-Z0-9-]+/[a-zA-Z0-9_][a-zA-Z0-9._-]*)$`)

func githubRepo(url string) string {
	if m := githubURL.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

type request func(method, path string, body, result any) error

// The user's authenticated gh session owns all API permissions. Keep file
// contents off argv and never forward raw API responses into error messages.
func githubAPI(method, path string, body, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"api", "--hostname", "github.com", "--method", method, path}
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
		args = append(args, "--input", "-")
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		return errors.New("GitHub request failed. Check GitHub CLI sign-in and repository permissions")
	}
	if result != nil {
		return json.Unmarshal(out, result)
	}
	return nil
}

type gitRepo struct {
	Archived, Disabled bool
	Permissions        struct{ Push bool }
	Squash             bool `json:"allow_squash_merge"`
	Merge              bool `json:"allow_merge_commit"`
	Rebase             bool `json:"allow_rebase_merge"`
}

func (d *Documents) checkGitHub(api request) {
	d.Reason = "A writable GitHub repository is required. Sign in with GitHub CLI (gh) with permission to push branches and merge pull requests."
	base := "repos/" + d.Repository
	var repo gitRepo
	if err := api("GET", base, nil, &repo); err != nil || !repo.Permissions.Push || repo.Archived || repo.Disabled {
		return
	}
	switch {
	case repo.Squash:
		d.mergeMethod = "squash"
	case repo.Merge:
		d.mergeMethod = "merge"
	case repo.Rebase:
		d.mergeMethod = "rebase"
	default:
		return
	}
	var ref struct{ Object struct{ SHA string } }
	if err := api("GET", base+"/git/ref/heads/main", nil, &ref); err != nil {
		return
	}
	if ref.Object.SHA != d.Base {
		d.Reason = errStale.Error()
		return
	}
	// Explicit creation and update restrictions prevent this workflow. PR
	// reviews and required checks are handled when GitHub attempts the merge.
	for _, branch := range []string{"asb-config-preview", "main"} {
		var rules []struct{ Type string }
		if err := api("GET", base+"/rules/branches/"+branch, nil, &rules); err != nil {
			continue
		}
		for _, rule := range rules {
			if rule.Type == "update" || (branch != "main" && rule.Type == "creation") {
				d.Reason = "Branch rules restrict publishing. A writable repository with branch creation and merge access is required."
				return
			}
		}
	}
	d.Mode = "github"
	d.Reason = ""
}

type gitObject struct{ SHA string }

func (d *Documents) commitGitHub(cache string, c Change, api request) (Published, error) {
	base := "repos/" + d.Repository
	parent, err := gitOut(cache, "rev-parse", d.Base+"^{tree}")
	if err != nil {
		return Published{}, err
	}
	tree := []map[string]string{}
	for path, content := range c.Files {
		tree = append(tree, map[string]string{"path": path, "mode": d.modes[path], "type": "blob", "content": content})
	}
	var t, commit gitObject
	if err := api("POST", base+"/git/trees", map[string]any{"base_tree": parent, "tree": tree}, &t); err != nil || !commitID.MatchString(t.SHA) {
		return Published{}, errors.New("GitHub could not save the configuration files. Check repository write access")
	}
	if err := api("POST", base+"/git/commits", map[string]any{"message": c.Message, "tree": t.SHA, "parents": []string{d.Base}}, &commit); err != nil || !commitID.MatchString(commit.SHA) {
		return Published{}, errors.New("GitHub could not create the configuration commit")
	}
	branch := fmt.Sprintf("asb-config-%x", rand.Text()[:12])
	if err := api("POST", base+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil); err != nil {
		return Published{}, errors.New("GitHub could not create a branch. A writable repository with branch creation access is required")
	}
	var pr struct{ Number int }
	if err := api("POST", base+"/pulls", map[string]string{"title": c.Message, "head": branch, "base": "main", "body": "Configuration changes from Agent Sandbox Desktop."}, &pr); err != nil || pr.Number <= 0 {
		return Published{Commit: commit.SHA, URL: "https://github.com/" + d.Repository + "/compare/main..." + branch, Note: "Branch " + branch + " was pushed. Open and merge the pull request manually."}, nil
	}
	result := Published{Commit: commit.SHA, URL: fmt.Sprintf("https://github.com/%s/pull/%d", d.Repository, pr.Number), Note: "Merge this pull request manually, then pull and apply the configuration."}
	if !c.Merge {
		return result, nil
	}
	var merged struct {
		Merged bool
		SHA    string
	}
	if err := api("PUT", fmt.Sprintf("%s/pulls/%d/merge", base, pr.Number), map[string]string{"sha": commit.SHA, "merge_method": d.mergeMethod}, &merged); err != nil || !merged.Merged || !commitID.MatchString(merged.SHA) {
		result.Note = "GitHub did not confirm an immediate merge. Check the pull request and merge it manually, then pull and apply."
		return result, nil
	}
	result.Commit = merged.SHA
	result.Merged = true
	result.Note = ""
	return result, nil
}

// CheckMerge only follows the exact PR head published from this editor.
// A retargeted PR or additional commits require a fresh user review.
func CheckMerge(root string, input Published) (Published, error) {
	cfg, err := Load(root)
	if err != nil || cfg == nil {
		return Published{}, errors.New("configuration repository unavailable")
	}
	return checkMerge(githubRepo(cfg.URL), input, githubAPI)
}

func checkMerge(repo string, input Published, api request) (Published, error) {
	prefix := "https://github.com/" + repo + "/pull/"
	number, ok := strings.CutPrefix(input.URL, prefix)
	if !ok || repo == "" || !regexp.MustCompile(`^[1-9][0-9]*$`).MatchString(number) || !commitID.MatchString(input.Commit) {
		return Published{}, errors.New("configuration pull request does not match the repository")
	}
	var pr struct {
		State    string
		Head     gitObject
		Base     struct{ Ref string }
		Merged   bool
		MergeSHA string `json:"merge_commit_sha"`
	}
	if err := api("GET", "repos/"+repo+"/pulls/"+number, nil, &pr); err != nil {
		return Published{}, err
	}
	if pr.Head.SHA != input.Commit || pr.Base.Ref != "main" {
		return Published{}, errors.New("the pull request changed. Review the changes on GitHub before applying main")
	}
	if !pr.Merged {
		if pr.State != "open" {
			return Published{}, errors.New("pull request closed without merging")
		}
		return Published{URL: input.URL, Commit: input.Commit}, nil
	}
	if !commitID.MatchString(pr.MergeSHA) {
		return Published{}, errors.New("the merge commit is unavailable")
	}
	return Published{URL: input.URL, Merged: true, Commit: pr.MergeSHA}, nil
}
