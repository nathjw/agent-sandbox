package main

import (
	"bytes"
	"os"
	"testing"
)

func TestDesktopContractsCurrent(t *testing.T) {
	got, err := os.ReadFile("../../../desktop/src/contracts.generated.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), generate()) {
		t.Fatal("run go generate ./internal/contract to update the desktop contracts")
	}
}
