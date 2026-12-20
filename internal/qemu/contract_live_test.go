//go:build darwin && arm64

package qemu

import (
	"context"
	"os"
	"testing"

	"asb/internal/virt/virttest"
)

func TestProviderContractLive(t *testing.T) {
	if os.Getenv(virttest.EnvGate) != "1" {
		t.Skip("set ASB_CONTRACT_TEST=1")
	}
	s := New(t.TempDir())
	if err := s.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	virttest.Run(t, s, virttest.Config{SourceDisk: os.Getenv("ASB_CONTRACT_SOURCE_DISK"), Networks: []string{s.MgmtNetworkName()}})
}
