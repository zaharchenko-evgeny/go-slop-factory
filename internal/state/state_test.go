package state

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

func openJ(t *testing.T, s *StateDir) *Journal {
	t.Helper()
	j, err := OpenJournal(s.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestEventDedup(t *testing.T) {
	j := openJ(t, newDir(t))
	defer j.Close()
	ctx := context.Background()
	ev := core.Event{Key: "k1", Kind: core.EventManual, Task: core.TaskRef{Tracker: "t", ID: "1"}}
	if ok, err := j.AcceptEvent(ctx, ev); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.AcceptEvent(ctx, ev); ok || err != nil {
		t.Fatal("duplicate must be rejected", ok, err)
	}
	if _, err := j.AcceptEvent(ctx, core.Event{}); err == nil {
		t.Fatal("empty key")
	}
}

func TestSingleActiveRunPerTask(t *testing.T) {
	j := openJ(t, newDir(t))
	defer j.Close()
	ctx := context.Background()
	a := RunRecord{RunID: "r1", Tracker: "t", TaskID: "1", Node: "implement"}
	b := RunRecord{RunID: "r2", Tracker: "t", TaskID: "1", Node: "review"}
	other := RunRecord{RunID: "r3", Tracker: "t", TaskID: "2"}
	if ok, err := j.ClaimRun(ctx, a); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.ClaimRun(ctx, b); ok || err != nil {
		t.Fatal("second active run for same task must be refused", ok, err)
	}
	if ok, _ := j.ClaimRun(ctx, a); ok {
		t.Fatal("same run id twice")
	}
	if ok, _ := j.ClaimRun(ctx, other); !ok {
		t.Fatal("different task is independent")
	}
	if err := j.UpdateRunState(ctx, "r1", core.RunStateRunning, "ext-9"); err != nil {
		t.Fatal(err)
	}
	if act, _ := j.ListActiveRuns(ctx); len(act) != 2 {
		t.Fatalf("active=%d", len(act))
	}
	if err := j.FinishRun(ctx, "r1", core.RunStateSucceeded, "done", "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := j.GetRun(ctx, "r1")
	if err != nil || got.State != core.RunStateSucceeded || got.ExternalID != "ext-9" || got.Outcome != "done" || got.FinishedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if ok, _ := j.ClaimRun(ctx, b); !ok {
		t.Fatal("claim must work after the previous run finished")
	}
	if runs, _ := j.ListRuns(ctx, 2); len(runs) != 2 {
		t.Fatal("limit")
	}
	if _, err := j.GetRun(ctx, "nope"); err != ErrNotFound {
		t.Fatal(err)
	}
	if err := j.FinishRun(ctx, "nope", core.RunStateFailed, "", ""); err != ErrNotFound {
		t.Fatal(err)
	}
}

func TestOutboxPendingToApplied(t *testing.T) {
	j := openJ(t, newDir(t))
	defer j.Close()
	ctx := context.Background()
	effs := []core.Effect{
		{Key: "e1", Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", ID: "1"}, Args: map[string]any{"stage": "done"}},
		{Key: "e2", Kind: core.EffectNotify},
	}
	if err := j.RecordPending(ctx, effs); err != nil {
		t.Fatal(err)
	}
	if err := j.RecordPending(ctx, effs[:1]); err != nil { // idempotent
		t.Fatal(err)
	}
	p, err := j.PendingEffects(ctx)
	if err != nil || len(p) != 2 || p[0].Key != "e1" || p[0].Args["stage"] != "done" || p[0].Target.ID != "1" {
		t.Fatalf("%+v %v", p, err)
	}
	if err := j.MarkApplied(ctx, "e1"); err != nil {
		t.Fatal(err)
	}
	if p, _ = j.PendingEffects(ctx); len(p) != 1 || p[0].Key != "e2" {
		t.Fatalf("%+v", p)
	}
}

func TestJournalDeletedAndReopened(t *testing.T) {
	s := newDir(t)
	ctx := context.Background()
	j := openJ(t, s)
	j.ClaimRun(ctx, RunRecord{RunID: "r1", Tracker: "t", TaskID: "1"})
	j.AcceptEvent(ctx, core.Event{Key: "k"})
	j.Close()
	for _, suf := range []string{"", "-wal", "-shm"} {
		os.Remove(s.JournalPath() + suf)
	}
	j = openJ(t, s)
	defer j.Close()
	if runs, err := j.ListRuns(ctx, 10); err != nil || len(runs) != 0 {
		t.Fatalf("%v %v", runs, err)
	}
	if ok, _ := j.AcceptEvent(ctx, core.Event{Key: "k"}); !ok {
		t.Fatal("inbox must be empty after reset")
	}
	if ok, _ := j.ClaimRun(ctx, RunRecord{RunID: "r9", Tracker: "t", TaskID: "1"}); !ok {
		t.Fatal("claim after reset")
	}
}
