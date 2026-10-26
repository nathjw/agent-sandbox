package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Image keys: one template each.
const (
	ImageKeySandbox = "sandbox"
	ImageKeyGateway = "gateway"
)

// TemplateBuildInfo is one per-image entry in .build-info.json.
type TemplateBuildInfo struct {
	TemplateVmName string    `json:"templateVmName"`
	ContentHash    string    `json:"contentHash"`
	BuiltAt        time.Time `json:"builtAt"`
	AsbVersion     string    `json:"asbVersion"`
	// BaseImageHash is the upstream digest of the base image this template was
	// built from ("" for entries written before base images were tracked).
	// It is part of the build-if-changed gate: a newly acquired base rebuilds
	// the templates even when the rendered cloud-init is unchanged.
	BaseImageHash string `json:"baseImageHash,omitempty"`
}

// RemoteImageInfo is the last upstream base-image observation: the digest the
// Ubuntu image server listed when the check last succeeded, and when that was.
// The run-time advisory compares it against the templates' BaseImageHash.
type RemoteImageInfo struct {
	SHA256    string    `json:"sha256"`
	CheckedAt time.Time `json:"checkedAt"`
}

// BuildInfo is the ~/.asb/.build-info.json document.
type BuildInfo struct {
	Images map[string]*TemplateBuildInfo `json:"images"`
	// Remote is the cached upstream digest (nil = never checked).
	Remote *RemoteImageInfo `json:"remote,omitempty"`
}

// BuildInfoStore persists .build-info.json at the state root (same atomic
// write; no lock contention expected).
type BuildInfoStore struct {
	path string
}

// NewBuildInfoStore returns the store at <stateRoot>/.build-info.json.
func NewBuildInfoStore(stateRoot string) *BuildInfoStore {
	return &BuildInfoStore{path: filepath.Join(stateRoot, ".build-info.json")}
}

// Load reads build-info (missing → empty document).
func (s *BuildInfoStore) Load() (*BuildInfo, error) {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return &BuildInfo{Images: map[string]*TemplateBuildInfo{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var bi BuildInfo
	if err := json.Unmarshal(raw, &bi); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.path, err)
	}
	if bi.Images == nil {
		bi.Images = map[string]*TemplateBuildInfo{}
	}
	return &bi, nil
}

// Save writes build-info atomically (tmp→replace, no .bak needed).
func (s *BuildInfoStore) Save(bi *BuildInfo) error {
	raw, err := json.MarshalIndent(bi, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Set records one image entry (fresh suffixed live name + hash + version).
func (bi *BuildInfo) Set(key string, info *TemplateBuildInfo) {
	if bi.Images == nil {
		bi.Images = map[string]*TemplateBuildInfo{}
	}
	bi.Images[key] = info
}

// Get returns the entry or nil.
func (bi *BuildInfo) Get(key string) *TemplateBuildInfo { return bi.Images[key] }

// BaseImageStale reports whether the current sandbox template was built from a
// base image other than the one upstream listed at the last check. Both sides
// must be known: an untracked template or a never-checked host says nothing.
func (bi *BuildInfo) BaseImageStale() bool {
	if bi.Remote == nil || bi.Remote.SHA256 == "" {
		return false
	}
	entry := bi.Get(ImageKeySandbox)
	if entry == nil || entry.BaseImageHash == "" {
		return false
	}
	return !strings.EqualFold(entry.BaseImageHash, bi.Remote.SHA256)
}

// RemoteCheckDue reports whether the cached upstream observation is older than
// the given age (or absent). Pure: the caller owns the fetch + save.
func (bi *BuildInfo) RemoteCheckDue(age time.Duration) bool {
	if bi.Remote == nil || bi.Remote.CheckedAt.IsZero() {
		return true
	}
	return time.Since(bi.Remote.CheckedAt) >= age
}

// ContentHashInput is the EXACT hash input:
// "imageKey=<key>\n" + <expanded template>. CPUs/memory/disk/CLI version are
// NOT inputs (a CLI upgrade must not force a rebuild).
func ContentHashInput(imageKey, expandedTemplate string) []byte {
	return []byte("imageKey=" + imageKey + "\n" + expandedTemplate)
}

// ContentHash computes the template content hash over ContentHashInput.
func ContentHash(imageKey, expandedTemplate string) string {
	sum := sha256.Sum256(ContentHashInput(imageKey, expandedTemplate))
	return hex.EncodeToString(sum[:])
}
