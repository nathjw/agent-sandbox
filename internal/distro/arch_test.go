package distro

import "testing"

func TestNativeImage(t *testing.T) {
	d, err := ImageForArch(Ubuntu, "arm64")
	if err != nil || d.SumsEntry != "noble-server-cloudimg-arm64.img" || d.Stem == Ubuntu.Stem || Ubuntu.SumsEntry != "noble-server-cloudimg-amd64.img" {
		t.Fatalf("ARM image: %+v %v", d, err)
	}
	if _, err := ImageForArch(Kali, "arm64"); err == nil {
		t.Fatal("unsupported guest must not select x86")
	}
}
