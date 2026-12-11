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

func TestMultiWritableReposPreparePushRelease(t *testing.T) {
	ctx := context.Background()
	m, spec, remotes := fixture(t)
	env := spec.Environment
	// Make the first two repos writable (app, docs) and leave the third read-only.
	env.Repos[1].Write = true
	repoA, repoB := env.Repos[0].Name, env.Repos[1].Name
	repoRO := env.Repos[2].Name
	branch := "ez/T-multi"

	ws, err := m.PrepareLocal(ctx, "f", env, "T-multi", branch)
	if err != nil {
		t.Fatalf("PrepareLocal: %v", err)
	}
	if ws.WorkDir != ws.RootDir {
		t.Fatalf("WorkDir = %q, want RootDir %q", ws.WorkDir, ws.RootDir)
	}
	if got := ws.WritableRepos(); len(got) != 2 || got[0] != repoA || got[1] != repoB {
		t.Fatalf("WritableRepos = %v, want [%s %s]", got, repoA, repoB)
	}
	if !ws.ReadOnlySet[repoRO] || ws.ReadOnlySet[repoA] || ws.ReadOnlySet[repoB] {
		t.Fatalf("ReadOnlySet = %v", ws.ReadOnlySet)
	}

	// Commit only in repoB; repoA stays untouched.
	dirB := ws.RepoDirs[repoB]
	if err := os.WriteFile(filepath.Join(dirB, "change.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dirB, "add", "change.txt")
	run(t, dirB, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-m", "change in second repo")
	wantB := run(t, dirB, "rev-parse", "HEAD")

	// ReleaseLocal with unpushed commit in repoB detaches BOTH writable repos so daemon can use branch.
	if err := m.ReleaseLocal(ctx, ws); err != nil {
		t.Fatalf("ReleaseLocal: %v", err)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatalf("expected checkout preserved for unpushed commit: %v", err)
	}
	daemonWS, err := m.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName: "f",
		RunID:       "run-daemon-multi",
		Environment: env,
		Branch:      branch,
	})
	if err != nil {
		t.Fatalf("daemon Prepare failed after ReleaseLocal: %v", err)
	}
	_ = m.Teardown(ctx, daemonWS)

	// Reopen re-attaches both writable repos to branch and PushLocal pushes ONLY repoB (not untouched repoA).
	ws2, err := m.PrepareLocal(ctx, "f", env, "T-multi", branch)
	if err != nil {
		t.Fatalf("reopen PrepareLocal: %v", err)
	}
	for _, name := range []string{repoA, repoB} {
		if sym := run(t, ws2.RepoDirs[name], "symbolic-ref", "--short", "HEAD"); sym != branch {
			t.Fatalf("repo %s HEAD = %q, want %q", name, sym, branch)
		}
	}
	sha, err := m.PushLocal(ctx, ws2, branch)
	if err != nil || sha != wantB {
		t.Fatalf("PushLocal = (%q, %v), want %q", sha, err, wantB)
	}
	if got := run(t, remotes[repoB], "rev-parse", "refs/heads/"+branch); got != wantB {
		t.Fatalf("origin %s %s = %q, want %q", repoB, branch, got, wantB)
	}
	if branches := run(t, remotes[repoA], "branch", "--list", branch); branches != "" {
		t.Fatalf("untouched origin %s should not have branch %s, got %q", repoA, branch, branches)
	}

	// Once pushed and clean, ReleaseLocal tears down cleanly.
	if err := m.ReleaseLocal(ctx, ws2); err != nil {
		t.Fatalf("ReleaseLocal after push: %v", err)
	}
	if _, err := os.Stat(ws2.RootDir); !os.IsNotExist(err) {
		t.Fatalf("expected clean pushed checkout to be torn down, stat err=%v", err)
	}
}
