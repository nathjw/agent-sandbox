package harnesses

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"asb/internal/hostexec"
	"asb/internal/state"
	"golang.org/x/mod/semver"
)

// ReleaseSource names GitHub assets for the guest, independent of the host OS.
type ReleaseSource struct {
	Repository string `json:"repository"`
	Access     string `json:"access"`
	Target     string `json:"target"`
	Policy     string `json:"policy"`
	Tag        string `json:"tag,omitempty"`
}

const DaemonTarget = "daemon-linux-x64"
const DaemonARM64Target = "daemon-linux-arm64"

// DaemonPlatform ties each release target to its bundle and Node/tmux names.
func DaemonPlatform(target string) (platform, arch string, ok bool) {
	switch target {
	case DaemonTarget:
		return "linux/amd64", "x64", true
	case DaemonARM64Target:
		return "linux/arm64", "arm64", true
	default:
		return "", "", false
	}
}

// Each Linux architecture has a single-target feed. The x64 feed keeps its original name.
func (s ReleaseSource) component() string {
	if s.Target == DaemonARM64Target {
		return DaemonARM64Target
	}
	return "daemon"
}

func (s ReleaseSource) feedName() string { return "ao-" + s.component() + ".json" }

var (
	repositoryPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
	commitPattern     = regexp.MustCompile(`^[a-f0-9]{40}$`)
	schemaPattern     = regexp.MustCompile(`^ao-sqlite-[a-f0-9]{40}$`)
	digestPattern     = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func validTag(tag string) bool { return tag != "" && len(tag) < 160 && semver.Canonical(tag) == tag }

func (s ReleaseSource) Validate() error {
	_, _, supported := DaemonPlatform(s.Target)
	if !repositoryPattern.MatchString(s.Repository) || (s.Access != "private" && s.Access != "public") || !supported {
		return fmt.Errorf("release requires a GitHub owner/repository, private or public access and target %s or %s", DaemonTarget, DaemonARM64Target)
	}
	if !(s.Policy == "stable" && s.Tag == "" || s.Policy == "exact" && validTag(s.Tag)) {
		return fmt.Errorf("release policy must be stable or exact with a canonical vX.Y.Z tag")
	}
	return nil
}

type assetFetch func(context.Context, string, bool, io.Writer) error

// Only fixed API routes and numeric GitHub asset IDs reach the transport.
// Never forward gh diagnostics or signed redirect URLs into deployment logs.
func (s ReleaseSource) fetch(ctx context.Context, suffix string, asset bool, out io.Writer) error {
	endpoint := "repos/" + s.Repository + "/releases" + suffix
	accept := "application/vnd.github+json"
	if asset {
		accept = "application/octet-stream"
	}
	if s.Access == "private" {
		cmd := hostexec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", endpoint, "-H", "Accept: "+accept)
		cmd.Stdout = out
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("GitHub release request failed for %s (check host gh access)", s.Repository)
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/"+endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	client := http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 8 || req.URL.Scheme != "https" || req.URL.User != nil {
			return fmt.Errorf("invalid release redirect")
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("public GitHub request failed for %s", s.Repository)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("GitHub returned HTTP %d for %s", res.StatusCode, s.Repository)
	}
	_, err = io.Copy(out, res.Body)
	return err
}

type limitedWriter struct {
	w    io.Writer
	left int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, fmt.Errorf("oversized release asset")
	}
	w.left -= int64(len(p))
	return w.w.Write(p)
}

type githubRelease struct {
	ID                int64
	Tag               string `json:"tag_name"`
	Draft, Prerelease *bool
	Immutable         bool
}
type githubAsset struct {
	ID                  int64
	Name, State, Digest string
	Size                int64
}

func listPages[T any](ctx context.Context, fetch assetFetch, path string) ([]T, error) {
	var all []T
	for page := 1; page <= 100; page++ {
		var buf bytes.Buffer
		if err := fetch(ctx, fmt.Sprintf("%s?per_page=100&page=%d", path, page), false, &limitedWriter{&buf, 16 << 20}); err != nil {
			return nil, err
		}
		var rows []T
		if json.Unmarshal(buf.Bytes(), &rows) != nil || rows == nil || len(rows) > 100 {
			return nil, fmt.Errorf("invalid GitHub release inventory")
		}
		all = append(all, rows...)
		if len(rows) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("too many GitHub release pages")
}

type BuildInfo struct {
	FormatVersion       int    `json:"formatVersion"`
	Target              string `json:"target"`
	Tag                 string `json:"tag"`
	Version             string `json:"version"`
	SourceCommit        string `json:"sourceCommit"`
	SourceDate          string `json:"sourceDate"`
	SchemaCompatibility string `json:"schemaCompatibility"`
}
type archiveInfo struct {
	Archive, SHA256 string
	Size            int64
}
type daemonFeed struct {
	FormatVersion                                   int
	Publisher, Component, Tag, Version, Channel     string
	SourceCommit, SchemaCompatibility, ReleaseNotes string
	APICompatibility                                struct{ Min, Max int }
	Targets                                         []struct {
		Target string
		archiveInfo
	}
}

// Offer carries an immutable selection and the validated feed for the idle coordinator.
type Offer struct {
	Release state.HarnessRelease
	Feed    json.RawMessage
	fetch   assetFetch
	assetID int64
}

func (o Offer) Download(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	hash := sha256.New()
	w := limitedWriter{io.MultiWriter(out, hash), o.Release.Size}
	if err := o.fetch(ctx, fmt.Sprintf("/assets/%d", o.assetID), true, &w); err != nil {
		return err
	}
	if w.left != 0 {
		return fmt.Errorf("truncated daemon archive")
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != o.Release.SHA256 {
		return fmt.Errorf("daemon archive digest mismatch")
	}
	return nil
}

func (s ReleaseSource) Resolve(ctx context.Context) (*Offer, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return s.resolve(ctx, s.fetch)
}

func (s ReleaseSource) resolve(ctx context.Context, fetch assetFetch) (*Offer, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	feedName := s.feedName()
	releases, err := listPages[githubRelease](ctx, fetch, "")
	if err != nil {
		return nil, err
	}
	slices.SortFunc(releases, func(a, b githubRelease) int { return semver.Compare(b.Tag, a.Tag) })
	for i, r := range releases {
		if !r.Immutable || !validTag(r.Tag) || r.Draft == nil || *r.Draft || r.Prerelease == nil || r.ID <= 0 {
			continue
		}
		preview := semver.Prerelease(r.Tag) != ""
		if preview != *r.Prerelease || s.Policy == "stable" && preview || s.Policy == "exact" && r.Tag != s.Tag {
			continue
		}
		if i+1 < len(releases) && releases[i+1].Tag == r.Tag {
			return nil, fmt.Errorf("ambiguous release tag %s", r.Tag)
		}
		assets, err := listPages[githubAsset](ctx, fetch, fmt.Sprintf("/%d/assets", r.ID))
		if err != nil {
			return nil, err
		}
		files := map[string]githubAsset{}
		for _, a := range assets {
			if a.Name != feedName && !strings.HasPrefix(a.Name, "ao-daemon-") {
				continue
			}
			if a.ID <= 0 || a.State != "uploaded" || files[a.Name].ID != 0 {
				return nil, fmt.Errorf("invalid daemon asset inventory")
			}
			files[a.Name] = a
		}
		if files[feedName].ID == 0 {
			continue
		}
		return s.selectOffer(ctx, fetch, r.Tag, files)
	}
	return nil, fmt.Errorf("no matching %s daemon release in %s", s.Policy, s.Repository)
}

func (s ReleaseSource) selectOffer(ctx context.Context, fetch assetFetch, tag string, files map[string]githubAsset) (*Offer, error) {
	read := func(name string) ([]byte, error) {
		a := files[name]
		if a.ID == 0 || a.Size <= 0 || a.Size > 1<<20 {
			return nil, fmt.Errorf("missing or invalid %s", name)
		}
		var b bytes.Buffer
		if err := fetch(ctx, fmt.Sprintf("/assets/%d", a.ID), true, &limitedWriter{&b, a.Size}); err != nil {
			return nil, err
		}
		if a.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(b.Bytes())) {
			return nil, fmt.Errorf("GitHub digest mismatch for %s", name)
		}
		if int64(b.Len()) != a.Size {
			return nil, fmt.Errorf("truncated %s", name)
		}
		return b.Bytes(), nil
	}
	data, err := read(s.feedName())
	if err != nil {
		return nil, err
	}
	var f daemonFeed
	channel := "stable"
	if semver.Prerelease(tag) != "" {
		channel = "prerelease"
	}
	if json.Unmarshal(data, &f) != nil || f.FormatVersion != 1 || f.Publisher != s.Repository || f.Component != s.component() || f.Tag != tag || f.Version != tag[1:] || f.Channel != channel ||
		!commitPattern.MatchString(f.SourceCommit) || !schemaPattern.MatchString(f.SchemaCompatibility) || len(f.Targets) != 1 || strings.TrimSpace(f.ReleaseNotes) == "" || f.APICompatibility.Min != 1 || f.APICompatibility.Max < 1 {
		return nil, fmt.Errorf("invalid or incompatible daemon feed for %s", tag)
	}
	t := f.Targets[0]
	stem := "ao-daemon-" + tag + "-" + strings.TrimPrefix(s.Target, "daemon-")
	if t.Target != s.Target || t.Archive != stem+".tar.gz" || t.Size <= 0 || t.Size > 1<<30 || t.Size != files[t.Archive].Size || !digestPattern.MatchString(t.SHA256) || files[t.Archive].Digest != "sha256:"+t.SHA256 {
		return nil, fmt.Errorf("invalid %s archive metadata", s.Target)
	}
	manifest, err := read(stem + ".manifest.json")
	if err != nil {
		return nil, err
	}
	checksum, err := read(t.Archive + ".sha256")
	if err != nil {
		return nil, err
	}
	var m struct {
		BuildInfo
		archiveInfo
	}
	if json.Unmarshal(manifest, &m) != nil || m.archiveInfo != t.archiveInfo || m.FormatVersion != 1 || m.Tag != f.Tag || m.Version != f.Version || m.Target != t.Target || m.SourceCommit != f.SourceCommit || m.SchemaCompatibility != f.SchemaCompatibility || m.SourceDate == "" ||
		!slices.Equal(strings.Fields(string(checksum)), []string{t.SHA256, t.Archive}) {
		return nil, fmt.Errorf("daemon manifest or checksum mismatch")
	}
	return &Offer{Feed: data, fetch: fetch, assetID: files[t.Archive].ID, Release: state.HarnessRelease{
		Repository: s.Repository, Target: t.Target, Tag: tag, SourceCommit: f.SourceCommit, SourceDate: m.SourceDate, Schema: f.SchemaCompatibility, SHA256: t.SHA256, Size: t.Size,
	}}, nil
}
