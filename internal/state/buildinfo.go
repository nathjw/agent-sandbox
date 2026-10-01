package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Image keys (§host-layout): one template each.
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
}

// BuildInfo is the ~/.asb/.build-info.json document.
type BuildInfo struct {
	Images map[string]*TemplateBuildInfo `json:"images"`
}

// BuildInfoStore persists .build-info.json at the state root (same atomic
// write; no lock contention expected, §host-layout).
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

// Save writes build-info atomically (tmp→replace, no .bak needed, §host-layout).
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

// ContentHashInput is the EXACT hash input (§host-layout):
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
