// Package asb pins the go:embed of the spec artifact tree (ASB-SPEC §overview):
// templates/, scripts/guest/*, scripts/hyperv/*, scripts/windows/*, shared/* —
// rooted at spec/artifacts. Template include resolution reads the same tree.
package asb

import (
	"embed"
	"io/fs"
)

//go:embed all:spec/artifacts
var embeddedArtifacts embed.FS

// ArtifactFS returns the artifact tree rooted at artifacts/ (logical names
// like "scripts/hyperv/create-vm.ps1", "sandbox-template.user-data.yaml.template").
func ArtifactFS() fs.FS {
	sub, err := fs.Sub(embeddedArtifacts, "spec/artifacts")
	if err != nil {
		panic(err) // embed pattern guarantees the subdir exists
	}
	return sub
}
