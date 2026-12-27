package configrepo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/harnesses"
)

// Documents are from one committed tree. Never stage the mirrored state
// directory, which can also contain private, untracked user files.
type Documents struct {
	Repository  string            `json:"repository"`
	Base        string            `json:"base"`
	Mode        string            `json:"mode"`
	Reason      string            `json:"reason,omitempty"`
	Files       map[string]string `json:"files"`
	modes       map[string]string
	local       string
	mergeMethod string
}

type Change struct {
	Repository string            `json:"repository"`
	Base       string            `json:"base"`
	Files      map[string]string `json:"files"`
	Message    string            `json:"message"`
	Merge      bool              `json:"merge"`
}

type Published struct {
	Commit string `json:"commit"`
	Merged bool   `json:"merged"`
	URL    string `json:"url,omitempty"`
	Note   string `json:"note,omitempty"`
}

var commitID = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")
var errStale = errors.New("configuration changed on main. Pull the latest configuration and review your edits")

func Open(root string) (*Documents, error) {
	return openDocuments(root, githubAPI)
}

func openDocuments(root string, api request) (*Documents, error) {
	cfg, err := Load(root)
	if err != nil {
		return nil, err
	}
	if cfg == nil || !commitID.MatchString(cfg.LastCommit) {
		return nil, errors.New("connect a configuration repository and pull main first")
	}
	cache := filepath.Join(root, CacheDir)
	d := &Documents{Base: cfg.LastCommit, Mode: "readonly", Repository: "External repository", Files: map[string]string{}, modes: map[string]string{}}
	// Read exact Git blobs, including whitespace, without following symlinks.
	tree, err := exec.Command("git", "-C", cache, "ls-tree", "-rz", d.Base, "--", "profiles", "agents", "harnesses").Output()
	if err != nil {
		return nil, errors.New("configuration snapshot unavailable. Pull main in Configuration")
	}
	var blobs []string
	var ids bytes.Buffer
	for _, record := range strings.Split(string(tree), "\x00") {
		meta, name, ok := strings.Cut(record, "\t")
		parts := strings.Fields(meta)
		if !ok || len(parts) != 3 || (parts[0] != "100644" && parts[0] != "100755") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if _, err := filepath.Localize(name); err != nil || strings.Contains(name, "\\") {
			return nil, errors.New("invalid configuration path")
		}
		d.modes[name] = parts[0]
		blobs = append(blobs, name)
		fmt.Fprintln(&ids, parts[2])
	}
	cmd := exec.Command("git", "-C", cache, "cat-file", "--batch")
	cmd.Stdin = &ids
	data, err := cmd.Output()
	if err != nil {
		return nil, errors.New("could not read configuration snapshot")
	}
	for _, name := range blobs {
		line, rest, ok := bytes.Cut(data, []byte("\n"))
		var size int
		var id string
		if !ok {
			return nil, errStale
		}
		if _, err := fmt.Sscanf(string(line), "%s blob %d", &id, &size); err != nil || size < 0 || size >= len(rest) || !utf8.Valid(rest[:size]) {
			return nil, fmt.Errorf("cannot read %s as UTF-8", name)
		}
		d.Files[name] = string(rest[:size])
		data = rest[size+1:]
	}
	if local := localRepo(cfg.URL); local != "" {
		d.Repository = local
		d.local = local
		if err := d.checkLocal(); err != nil {
			d.Reason = err.Error()
		} else {
			d.Mode = "local"
		}
	} else if repo := githubRepo(cfg.URL); repo != "" {
		d.Repository = repo
		d.checkGitHub(api)
	} else {
		d.Reason = "Desktop publishing requires a writable GitHub repository or a local Git repository."
	}
	return d, nil
}

func localRepo(url string) string {
	if strings.HasPrefix(url, "file://") {
		url = strings.TrimPrefix(url, "file://")
	}
	if !filepath.IsAbs(url) {
		return ""
	}
	return filepath.Clean(url)
}

func (d *Documents) checkLocal() error {
	bare, err := gitOut(d.local, "rev-parse", "--is-bare-repository")
	if err != nil {
		return errors.New("The local repository is unavailable.")
	}
	if bare == "false" {
		prefix, err := gitOut(d.local, "rev-parse", "--show-prefix")
		branch, _ := gitOut(d.local, "symbolic-ref", "--short", "HEAD")
		status, statusErr := gitOut(d.local, "status", "--porcelain")
		if err != nil || prefix != "" || branch != "main" || statusErr != nil || status != "" {
			return errors.New("Open a clean local main branch. Commit or stash local changes first.")
		}
	}
	head, err := gitOut(d.local, "rev-parse", "refs/heads/main")
	if err != nil || head != d.Base {
		return errStale
	}
	return nil
}

func Publish(root string, c Change) (Published, error) {
	return publish(root, c, githubAPI)
}

func publish(root string, c Change, api request) (Published, error) {
	d, err := openDocuments(root, api)
	if err != nil {
		return Published{}, err
	}
	if c.Base != d.Base || c.Repository != d.Repository {
		return Published{}, errStale
	}
	if d.Mode == "readonly" {
		return Published{}, errors.New(d.Reason)
	}
	c.Message = strings.TrimSpace(c.Message)
	if c.Message == "" || len(c.Message) > 240 || strings.ContainsAny(c.Message, "\r\n\x00") {
		return Published{}, errors.New("enter a single-line commit message of up to 240 bytes")
	}
	if len(c.Files) == 0 {
		return Published{}, errors.New("no edits to commit")
	}
	for path, body := range c.Files {
		old, ok := d.Files[path]
		if !ok || old == body {
			return Published{}, fmt.Errorf("expected an edited configuration file: %s", path)
		}
		if !json.Valid([]byte(body)) {
			return Published{}, fmt.Errorf("invalid JSON in %s", path)
		}
		d.Files[path] = body
	}
	if err := d.validate(c); err != nil {
		return Published{}, err
	}
	if d.Mode == "local" {
		return d.commitLocal(c)
	}
	return d.commitGitHub(filepath.Join(root, CacheDir), c, api)
}

// Run the same manifest validators used by asb against the proposed files,
// including paired profile.json and ports.json changes in the same commit.
func (d *Documents) validate(c Change) error {
	dir, err := os.MkdirTemp("", "asb-validate-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for name, body := range d.Files {
		dest := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(dest, []byte(body), 0600); err != nil {
			return err
		}
	}
	for path := range c.Files {
		p := strings.Split(path, "/")
		if len(p) != 3 {
			continue
		}
		switch p[0] + "/" + p[2] {
		case "agents/agent.json":
			_, _, err = agents.Load(dir, p[1])
		case "harnesses/harness.json":
			_, _, err = harnesses.Load(dir, p[1])
		case "profiles/profile.json", "profiles/ports.json":
			var profile *config.Profile
			profile, err = config.Load(dir, p[1])
			if err == nil {
				var entries []string
				entries, err = config.EffectiveAllowlist(profile, gateway.HostServicesHostname)
				if err == nil {
					_, err = gateway.RenderHTTPPolicy(entries, profile.WebSocketAllow, profile.TailscaleRelays)
				}
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

// Build a commit in a private index. A failed validation or commit cannot
// leave edits staged in the user's checkout.
func (d *Documents) commitLocal(c Change) (Published, error) {
	tmp, err := os.MkdirTemp("", "asb-index-*")
	if err != nil {
		return Published{}, err
	}
	defer os.RemoveAll(tmp)
	run := func(stdin string, args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", d.local}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
		cmd.Stdin = strings.NewReader(stdin)
		data, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s failed. Check local write access and Git author settings", args[0])
		}
		return strings.TrimSpace(string(data)), nil
	}
	if _, err := run("", "read-tree", d.Base); err != nil {
		return Published{}, err
	}
	for name, body := range c.Files {
		id, err := run(body, "hash-object", "-w", "--stdin")
		if err != nil {
			return Published{}, err
		}
		if _, err := run("", "update-index", "--cacheinfo", d.modes[name], id, name); err != nil {
			return Published{}, err
		}
	}
	tree, err := run("", "write-tree")
	if err != nil {
		return Published{}, err
	}
	head, err := run(c.Message+"\n", "commit-tree", tree, "-p", d.Base)
	if err != nil {
		return Published{}, err
	}
	if err := d.checkLocal(); err != nil {
		return Published{}, err
	}
	if bare, _ := gitOut(d.local, "rev-parse", "--is-bare-repository"); bare == "true" {
		_, err = gitOut(d.local, "update-ref", "refs/heads/main", head, d.Base)
	} else {
		_, err = gitOut(d.local, "merge", "--ff-only", head)
	}
	if err != nil {
		return Published{}, err
	}
	return Published{Merged: true, Commit: head}, nil
}

// PullForApply binds the follow-up to the selected repository. An explicit
// pull accepts current main, an automatic pull expects the confirmed merge.
func PullForApply(root, repository, expected string) (string, error) {
	cfg, err := Load(root)
	if err != nil {
		return "", err
	}
	if cfg == nil || repository != sourceLabel(cfg.URL) {
		return "", errors.New("configuration repository changed. Reopen the editor")
	}
	if expected != "" {
		head, err := HeadSHA(cfg.URL)
		if err != nil || head != expected {
			return "", errors.New("main does not match the confirmed commit yet. Check main and retry the pull")
		}
	}
	_, commit, _, err := Sync(root, cfg.URL, "", true)
	if err != nil {
		return "", errors.New("could not pull main. Check configuration repository access")
	}
	actual, err := gitOut(filepath.Join(root, CacheDir), "rev-parse", "HEAD")
	if err != nil || actual != commit || expected != "" && expected != commit {
		return "", errStale
	}
	return commit, nil
}

func sourceLabel(url string) string {
	if path := localRepo(url); path != "" {
		return path
	}
	if repo := githubRepo(url); repo != "" {
		return repo
	}
	return "External repository"
}
