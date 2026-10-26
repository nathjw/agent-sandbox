// Per-distro template keys: one sandbox template per guest distribution, all
// rendered from the same template file with distro-scoped fragments. The
// gateway is not selectable — it is asb's own Squid/dnsmasq stack and always
// uses Ubuntu.
package vmfactory

import (
	"fmt"
	"strings"

	"asb/internal/distro"
	"asb/internal/state"
)

// SandboxImageKey is the build-info image key for a distro's sandbox template.
// Ubuntu keeps the historical "sandbox" key, so existing build-info entries,
// template VM names and clone references stay valid across the upgrade; other
// distros get "sandbox-<id>".
func SandboxImageKey(distroID string) string {
	if distroID == "" || distroID == distro.UbuntuID {
		return state.ImageKeySandbox
	}
	return state.ImageKeySandbox + "-" + distroID
}

// DistroForImageKey resolves the distro a build-info image key belongs to.
// The gateway key maps to Ubuntu (its base image is the Ubuntu one).
func DistroForImageKey(key string) (distro.Distro, error) {
	if key == state.ImageKeyGateway || key == state.ImageKeySandbox {
		return distro.Ubuntu, nil
	}
	id, ok := strings.CutPrefix(key, state.ImageKeySandbox+"-")
	if !ok {
		return distro.Distro{}, fmt.Errorf("unknown image key %q", key)
	}
	return distro.Get(id)
}

// templateFileFor maps an image key to its cloud-init template file. Every
// distro's sandbox template renders the same file; the distro token selects
// the fragments inside it.
func templateFileFor(key string) (string, bool) {
	if file, ok := imageTemplates[key]; ok {
		return file, true
	}
	if _, ok := strings.CutPrefix(key, state.ImageKeySandbox+"-"); ok {
		return imageTemplates[state.ImageKeySandbox], true
	}
	return "", false
}

// TemplateBaseNameFor is the VM/VHDX base name for an image key:
// asb-sbx-template (ubuntu sandbox), asb-sbx-<id>-template (other distros),
// asb-gw-template (gateway). The build appends a fresh 6-char suffix.
func TemplateBaseNameFor(key string) (string, bool) {
	switch key {
	case state.ImageKeyGateway:
		return TemplateGatewayBaseName, true
	case state.ImageKeySandbox:
		return TemplateSandboxBaseName, true
	}
	id, ok := strings.CutPrefix(key, state.ImageKeySandbox+"-")
	if !ok {
		return "", false
	}
	return TemplateSandboxBaseName + "-" + id, true
}

// templateBaseNames lists every base name the sweep must recognise as a
// template (stale-VM detection).
func templateBaseNames() []string {
	names := []string{TemplateSandboxBaseName, TemplateGatewayBaseName}
	for _, id := range distro.IDs() {
		if id == distro.UbuntuID {
			continue
		}
		if base, ok := TemplateBaseNameFor(SandboxImageKey(id)); ok {
			names = append(names, base)
		}
	}
	return names
}

// KnownImageKeys lists every image key a build can address (gateway + one
// sandbox template per supported distro).
func KnownImageKeys() []string {
	keys := []string{state.ImageKeySandbox, state.ImageKeyGateway}
	for _, id := range distro.IDs() {
		if id == distro.UbuntuID {
			continue
		}
		keys = append(keys, SandboxImageKey(id))
	}
	return keys
}
