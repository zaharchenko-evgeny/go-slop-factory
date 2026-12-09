package workspacekit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func TestLocalRunID(t *testing.T) {
	m, _, _ := fixture(t)
	if got := m.LocalRunID("ABC-12"); got != core.RunID("local-"+vcs.Slugify("ABC-12", 48)) || !strings.HasPrefix(string(got), "local-") {
		t.Fatalf("run id = %q", got)
	}
}

func TestPrepareLocalReusesAndPushes(t *testing.T) {
	ctx := context.Background()
	m, spec, remotes := fixture(t)
	const branch = "factory/7-local"

	ws, err := m.PrepareLocal(ctx, "f", spec.Environment, "T-7", branch)
	if err != nil {
		t.Fatal(err)
	}
	if ws.RunID != m.LocalRunID("T-7") || ws.RootDir != m.RunRoot("f", m.LocalRunID("T-7")) {
		t.Fatalf("ws = %+v", ws)
	}
	os.WriteFile(filepath.Join(ws.WorkDir, "feature.txt"), []byte("x"), 0o644)
	run(t, ws.WorkDir, "add", ".")
	run(t, ws.WorkDir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-m", "feat: local")
	os.WriteFile(filepath.Join(ws.WorkDir, "wip.txt"), []byte("y"), 0o644)

	// A second prepare reuses the checkout: commit and uncommitted work survive.
	ws2, err := m.PrepareLocal(ctx, "f", spec.Environment, "T-7", branch)
	if err != nil {
		t.Fatal(err)
	}
	if ws2.RootDir != ws.RootDir {
		t.Fatalf("root changed: %s vs %s", ws2.RootDir, ws.RootDir)
	}
	if _, err := os.Stat(filepath.Join(ws2.WorkDir, "wip.txt")); err != nil {
		t.Fatalf("uncommitted work lost: %v", err)
	}

	sha, err := m.PushLocal(ctx, ws2, branch)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, remotes["app"], "rev-parse", branch); got != sha || sha != run(t, ws2.WorkDir, "rev-parse", "HEAD") {
		t.Fatalf("remote %s = %s, pushed %s", branch, got, sha)
	}
	if _, err := os.Stat(ws2.RootDir); err != nil {
		t.Fatalf("push must not tear down the checkout: %v", err)
	}
}

func TestPushLocalRefusesDirtyWorkspace(t *testing.T) {
	ctx := context.Background()
	m, spec, remotes := fixture(t)
	const branch = "factory/8-dirty"
	ws, err := m.PrepareLocal(ctx, "f", spec.Environment, "T-8", branch)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(ws.RepoDirs["lib"], "README.md"), []byte("hacked"), 0o644)
	if _, err := m.PushLocal(ctx, ws, branch); err == nil || !strings.Contains(err.Error(), "hygiene") {
		t.Fatalf("err = %v", err)
	}
	if out := run(t, remotes["app"], "branch", "--list", branch); out != "" {
		t.Fatalf("branch pushed despite hygiene failure: %s", out)
	}

	readOnly := spec.Environment
	readOnly.Repos = readOnly.Repos[1:]
	ro, err := m.PrepareLocal(ctx, "f", readOnly, "T-9", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PushLocal(ctx, ro, branch); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("err = %v", err)
	}
}

func TestReleaseLocalPreservesUnpushedCommitsAndReattachesBranch(t *testing.T) {
	ctx := context.Background()
	m, spec, _ := fixture(t)
	const branch = "factory/10-unpushed"

	ws, err := m.PrepareLocal(ctx, "f", spec.Environment, "T-10", branch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.WorkDir, "local.txt"), []byte("unpushed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, ws.WorkDir, "add", "local.txt")
	run(t, ws.WorkDir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-m", "unpushed work")
	wantSHA := run(t, ws.WorkDir, "rev-parse", "HEAD")

	// ReleaseLocal with a clean tree but unpushed commit must detach HEAD instead of tearing down.
	if err := m.ReleaseLocal(ctx, ws); err != nil {
		t.Fatalf("ReleaseLocal: %v", err)
	}
	if _, err := os.Stat(ws.WorkDir); err != nil {
		t.Fatalf("checkout was removed despite unpushed commit: %v", err)
	}

	// Daemon Prepare on the same branch must succeed because HEAD is detached.
	daemonWS, err := m.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName: "f",
		RunID:       "run-daemon-10",
		Environment: spec.Environment,
		Branch:      branch,
	})
	if err != nil {
		t.Fatalf("daemon Prepare failed after ReleaseLocal: %v", err)
	}
	_ = m.Teardown(ctx, daemonWS)

	// Reopening via PrepareLocal preserves the unpushed commit AND re-attaches HEAD to branch.
	ws2, err := m.PrepareLocal(ctx, "f", spec.Environment, "T-10", branch)
	if err != nil {
		t.Fatalf("reopen PrepareLocal: %v", err)
	}
	if gotSHA := run(t, ws2.WorkDir, "rev-parse", "HEAD"); gotSHA != wantSHA {
		t.Fatalf("unpushed commit lost on reopen: got %s, want %s", gotSHA, wantSHA)
	}
	if sym := run(t, ws2.WorkDir, "symbolic-ref", "--short", "HEAD"); sym != branch {
		t.Fatalf("expected HEAD re-attached to %s, got %q", branch, sym)
	}

	// Once pushed and clean, ReleaseLocal tears down the checkout cleanly.
	if _, err := m.PushLocal(ctx, ws2, branch); err != nil {
		t.Fatalf("PushLocal: %v", err)
	}
	if err := m.ReleaseLocal(ctx, ws2); err != nil {
		t.Fatalf("ReleaseLocal after push: %v", err)
	}
	if _, err := os.Stat(ws2.RootDir); !os.IsNotExist(err) {
		t.Fatalf("expected clean pushed checkout to be torn down, stat err=%v", err)
	}
}
