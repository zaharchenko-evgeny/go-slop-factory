package common

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestAgentProcessLockSurvivesParentDescriptorClose(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	lock, err := LockAgentProcess(ctx, dir, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("/bin/sh", "-c", "read line")
	input, err := child.StdinPipe()
	if err != nil {
		lock.Close()
		t.Fatal(err)
	}
	child.ExtraFiles = []*os.File{lock}
	if err := child.Start(); err != nil {
		lock.Close()
		t.Fatal(err)
	}
	lock.Close()
	second, busy := LockAgentProcess(ctx, dir, "run-1")
	if second != nil {
		second.Close()
	}
	_, writeErr := input.Write([]byte("exit\n"))
	input.Close()
	if err := errors.Join(child.Wait(), writeErr); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(busy, ErrAgentProcessActive) {
		t.Fatalf("lock while child is alive: %v", busy)
	}
	next, err := LockAgentProcess(ctx, dir, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
}
