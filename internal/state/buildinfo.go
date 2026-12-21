package state

import (
	"bytes"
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

	// Ubuntu shares one disk slot between standard and nested builds.
	// AlternateContentHash is the other rendering of the same build inputs.
	Nested               bool   `json:"nested,omitempty"`
	AlternateContentHash string `json:"alternateContentHash,omitempty"`
	// A variant-only switch retains the time of the last substantive rebuild.
	EquivalentSince time.Time `json:"equivalentSince,omitzero"`
}

// RemoteImageInfo is the last upstream base-image observation for ONE distro:
// the digest its image server listed when the check last succeeded, and when
// that was. The run-time advisory compares it against the templates'
// BaseImageHash.
type RemoteImageInfo struct {
	SHA256    string    `json:"sha256"`
	CheckedAt time.Time `json:"checkedAt"`
}

// BuildInfo is the ~/.asb/.build-info.json document.
type BuildInfo struct {
	Images map[string]*TemplateBuildInfo `json:"images"`
	// Remote is the cached upstream digest per distro id (absent = never
	// checked). A host with only Ubuntu templates carries only "ubuntu".
	Remote map[string]*RemoteImageInfo `json:"remote,omitempty"`
}

// UnmarshalJSON accepts BOTH `remote` shapes: the distro-keyed map (current)
// and the single-object form written before sandbox distros existed
// ({"sha256": …, "checkedAt": …}), which migrates to the "ubuntu" entry.
//
// build-info is a CACHE, not user configuration: a file written by an earlier
// build must never make every later verb fail to parse it. The next Save
// rewrites it in the current shape.
func (bi *BuildInfo) UnmarshalJSON(data []byte) error {
	var doc struct {
		Images map[string]*TemplateBuildInfo `json:"images"`
		Remote json.RawMessage               `json:"remote"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	bi.Images = doc.Images
	if bi.Images == nil {
		bi.Images = map[string]*TemplateBuildInfo{}
	}
	bi.Remote = nil
	raw := bytes.TrimSpace(doc.Remote)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	// Current shape: distro id → observation.
	var byDistro map[string]*RemoteImageInfo
	if err := json.Unmarshal(raw, &byDistro); err == nil {
		bi.Remote = byDistro
		return nil
	}
	// Legacy shape: ONE observation, implicitly Ubuntu (the only distro then).
	var single RemoteImageInfo
	if err := json.Unmarshal(raw, &single); err != nil {
		return fmt.Errorf("remote: %w", err)
	}
	bi.Remote = map[string]*RemoteImageInfo{"ubuntu": &single}
	return nil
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

// BaseImageStale reports whether the sandbox template for distroID was built
// from a base image other than the one upstream listed at the last check. Both
// sides must be known: an untracked template or a never-checked distro says
// nothing (no false "your base is old" on every run).
func (bi *BuildInfo) BaseImageStale(distroID string) bool {
	if distroID == "" {
		return false
	}
	remote := bi.Remote[distroID]
	if remote == nil || remote.SHA256 == "" {
		return false
	}
	entry := bi.Get(SandboxImageKeyFor(distroID))
	if entry == nil || entry.BaseImageHash == "" {
		return false
	}
	return !strings.EqualFold(entry.BaseImageHash, remote.SHA256)
}

// SandboxImageKeyFor mirrors vmfactory.SandboxImageKey (the state package owns
// the key vocabulary: "sandbox" is Ubuntu, "sandbox-<id>" the others).
func SandboxImageKeyFor(distroID string) string {
	if distroID == "" || distroID == "ubuntu" {
		return ImageKeySandbox
	}
	return ImageKeySandbox + "-" + distroID
}

// RemoteCheckDue reports whether the cached upstream observation for distroID
// is older than the given age (or absent). Pure: the caller owns the fetch +
// save.
func (bi *BuildInfo) RemoteCheckDue(distroID string, age time.Duration) bool {
	remote := bi.Remote[distroID]
	if remote == nil || remote.CheckedAt.IsZero() {
		return true
	}
	return time.Since(remote.CheckedAt) >= age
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
