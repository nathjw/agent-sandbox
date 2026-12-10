// Package asb embeds the runtime scripts, templates and cloud-init fragments
// in assets/. Template include resolution reads the same tree.
package asb

import (
	"embed"
	"io/fs"
)

//go:embed all:assets
var embeddedArtifacts embed.FS

// ArtifactFS returns the artifact tree rooted at assets/ (logical names
// like "scripts/hyperv/create-vm.ps1", "sandbox-template.user-data.yaml.template").
func ArtifactFS() fs.FS {
	sub, err := fs.Sub(embeddedArtifacts, "assets")
	if err != nil {
		panic(err) // embed pattern guarantees the subdir exists
	}
	return sub
}
