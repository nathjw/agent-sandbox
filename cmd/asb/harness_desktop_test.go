package main

import (
	"io"
	"testing"
	"time"
)

func TestHarnessDesktopDisconnect(t *testing.T) {
	cmd := newHarnessCmd()
	if err := cmd.Flags().Parse([]string{"--desktop", "--no-tunnel"}); err != nil {
		t.Fatal(err)
	}
	if cmd.ValidateFlagGroups() == nil {
		t.Fatal("accepted incompatible tunnel options")
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	ctx, cancel := harnessContext(t.Context(), reader)
	defer cancel()
	if ctx.Err() != nil {
		t.Fatal("cancelled before disconnect")
	}
	writer.Close()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stdin EOF left a running harness")
	}
}
