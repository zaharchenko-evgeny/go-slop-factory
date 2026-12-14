package statekit

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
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
	if s.RunConfigDir("r1") != "/x/home/.local/state/factory/a/runs/r1/config" || s.WorktreeRoot("/w") != "/w" {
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

func TestHaltWriteReadClearIdempotentAndCorrupt(t *testing.T) {
	s := newDir(t)
	st, err := s.ReadHalt()
	if err != nil || st.Halted {
		t.Fatalf("initial ReadHalt=%+v err=%v", st, err)
	}
	if err := s.ClearHalt(); err != nil {
		t.Fatalf("clear when absent must succeed: %v", err)
	}
	if err := s.WriteHalt(core.HaltState{Reason: "maintenance", By: "ops"}); err != nil {
		t.Fatalf("WriteHalt: %v", err)
	}
	st, err = s.ReadHalt()
	if err != nil || !st.Halted || st.Reason != "maintenance" || st.By != "ops" || st.At.IsZero() {
		t.Fatalf("ReadHalt=%+v err=%v", st, err)
	}
	if err := s.ClearHalt(); err != nil {
		t.Fatalf("ClearHalt: %v", err)
	}
	if st, err := s.ReadHalt(); err != nil || st.Halted {
		t.Fatalf("after clear ReadHalt=%+v err=%v", st, err)
	}
	if err := os.WriteFile(s.HaltPath(), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadHalt(); err == nil {
		t.Fatal("corrupt halt file must return error")
	}
}

func TestConcurrentLockReleaseAndLeaseOps(t *testing.T) {
	s := newDir(t)
	l, err := s.AcquireLock()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = l.Release()
		}()
	}
	wg.Wait()

	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := s.AcquireLease(Lease{Tracker: "tr", TaskID: "T-1", RootDir: "/w/" + strconv.Itoa(idx)}); err != nil {
				t.Errorf("AcquireLease %d: %v", idx, err)
			}
		}(i)
	}
	wg.Wait()
	if !s.IsTaskLeased("tr", "T-1") {
		t.Fatal("expected lease to remain active")
	}
	released, err := s.ReleaseLease("tr", "T-1")
	if err != nil || !released {
		t.Fatalf("ReleaseLease = %v, %v", released, err)
	}
}
