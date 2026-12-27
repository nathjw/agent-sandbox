// Package tailnet manages one foreground AO connection through a publisher.
package tailnet

import (
	"embed"
	"fmt"
	"io"
	"os"
)

//go:generate go run generate.go
//go:embed payload
var payload embed.FS

// Bundle materializes the embedded archive for the existing harness installer.
func Bundle(dir, arch string) (string, error) {
	f, err := payload.Open("payload/publisher-" + arch + ".tar.gz")
	if err != nil {
		return "", fmt.Errorf("this CLI lacks the %s publisher, install an ASB release or run go generate ./internal/tailnet before building", arch)
	}
	defer f.Close()
	out, err := os.CreateTemp(dir, "publisher-*.tar.gz")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, f)
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}
