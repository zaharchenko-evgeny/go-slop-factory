package state

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func newDir(t *testing.T) *StateDir {
	t.Helper()
	s := NewStateDirAt(filepath.Join(t.TempDir(), "f1"), "f1")
	if err := s.Init("/repos/one"); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStateDirResolution(t *testing.T) {
	t.Setenv("FACTORY_STATE", "/x/fs")
	s, _ := NewStateDir("a")
	if s.Root() != "/x/fs/a" {
		t.Fatal(s.Root())
	}
	t.Setenv("FACTORY_STATE", "")
	t.Setenv("XDG_STATE_HOME", "/x/xdg")
	s, _ = NewStateDir("a")
	if s.Root() != "/x/xdg/factory/a" {
		t.Fatal(s.Root())
	}
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/x/home")
	s, _ = NewStateDir("a")
	if s.Root() != "/x/home/.local/state/factory/a" {
		t.Fatal(s.Root())
	}
	if s.RunOutDir("r1") != "/x/home/.local/state/factory/a/runs/r1/out" || s.WorktreeRoot("/w") != "/w" {
		t.Fatal("paths")
	}
}

func TestOwnerCollisionNamesBoth(t *testing.T) {
	s := newDir(t)
	if err := s.Init("/repos/one"); err != nil {
		t.Fatalf("same owner must be ok: %v", err)
	}
	err := s.Init("/repos/two")
	if err == nil || !strings.Contains(err.Error(), "/repos/one") || !strings.Contains(err.Error(), "/repos/two") {
		t.Fatalf("want error naming both owners, got %v", err)
	}
}

func TestLockExclusiveAndPID(t *testing.T) {
	s := newDir(t)
	if _, ok := s.ReadLockPID(); ok {
		t.Fatal("no holder yet")
	}
	l, err := s.AcquireLock()
	if err != nil {
		t.Fatal(err)
	}
	if pid, ok := s.ReadLockPID(); !ok || pid != os.Getpid() {
		t.Fatalf("pid=%d ok=%v", pid, ok)
	}
	if _, err := s.AcquireLock(); err == nil || !strings.Contains(err.Error(), "pid") {
		t.Fatalf("second lock must fail with pid, got %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ReadLockPID(); ok {
		t.Fatal("released")
	}
	l2, err := s.AcquireLock()
	if err != nil {
		t.Fatal(err)
	}
	l2.Release()
}

func TestListFactories(t *testing.T) {
	base := t.TempDir()
	for _, n := range []string{"b", "a"} {
		if err := NewStateDirAt(filepath.Join(base, n), n).Init("o"); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(base, "junk"), 0o755)
	got, err := ListFactories(base)
	if err != nil || strings.Join(got, ",") != "a,b" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := ListFactories(filepath.Join(base, "none")); err != nil || got != nil {
		t.Fatal("missing base")
	}
}

func TestTaskLockIsExclusivePerTask(t *testing.T) {
	s := newDir(t)
	l, err := s.AcquireTaskLock("tasks", "T-1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.AcquireTaskLock("tasks", "T-1")
	if !errors.Is(err, ErrTaskLocked) || !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("second lock: %v", err)
	}
	other, err := s.AcquireTaskLock("tasks", "T-2")
	if err != nil {
		t.Fatalf("another task must lock independently: %v", err)
	}
	other.Release()
	l.Release()
	l, err = s.AcquireTaskLock("tasks", "T-1")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	l.Release()
}
