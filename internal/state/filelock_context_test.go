package state

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestFileLockContextContentionAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.lock")
	release, err := TryAcquireFileLock(path)
	if err != nil || release == nil {
		t.Fatalf("first lock: %v", err)
	}
	defer release()
	other, err := TryAcquireFileLock(path)
	if err != nil || other != nil {
		if other != nil {
			other()
		}
		t.Fatalf("contended lock: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if held, err := AcquireFileLockContext(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		if held != nil {
			held()
		}
		t.Fatalf("cancellation: %v", err)
	}
}

func TestFileLockContextAcquiresAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.lock")
	release, err := TryAcquireFileLock(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() {
		next, err := AcquireFileLockContext(ctx, path)
		if err == nil {
			next()
		}
		done <- err
	}()
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
