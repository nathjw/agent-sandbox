// General artifact accessor: every embedded script (guest *.sh, hyperv *.ps1,
// windows *.ps1) loads through here, cached per logical name. The loader is
// provider-neutral and lives OUTSIDE any backend, so guest scripts never
// ride a hypervisor package.
package artifacts

import (
	"fmt"
	"io/fs"
	"sync"
)

// Script returns the embedded script under logical name (e.g.
// "scripts/hyperv/create-vm.ps1", "scripts/guest/finalize-template.sh").
// Missing name → loud error, never silently empty.
func Script(name string) (string, error) {
	scriptCacheMu.Lock()
	defer scriptCacheMu.Unlock()
	if s, ok := scriptCache[name]; ok {
		return s, nil
	}
	fsMu.RLock()
	root := artifactFS
	fsMu.RUnlock()
	if root == nil {
		return "", fmt.Errorf("embedded script %q: no artifact loader wired (call artifacts.SetFS)", name)
	}
	b, err := fs.ReadFile(root, name)
	if err != nil {
		return "", fmt.Errorf("embedded script %q not found: %w", name, err)
	}
	s := string(b)
	scriptCache[name] = s
	return s, nil
}

// script cache: embedded name → bytes. Errors are NOT
// cached — a wired FS can still miss a name, and the retry must re-read.
var (
	scriptCacheMu sync.Mutex
	scriptCache   = map[string]string{}
)

// artifactFS is wired via SetFS before first use (app wires asb.ArtifactFS);
// nil FS → loud error.
var (
	fsMu       sync.RWMutex
	artifactFS fs.FS
)

// SetFS wires the embedded artifact tree (rooted at artifacts/; logical
// names like "scripts/hyperv/create-vm.ps1"). Re-wiring is allowed (the CLI
// is single-invocation); a nil FS makes Script fail loudly.
func SetFS(root fs.FS) {
	fsMu.Lock()
	defer fsMu.Unlock()
	artifactFS = root
}
