package localgit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs/kittest"
)

type env struct {
	t    *testing.T
	v    *VCS
	base string
	work string
	repo core.RepoSpec
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newEnv(t *testing.T) *env {
	base := t.TempDir()
	sh(t, base, "init", "--bare", "-b", "main", "proj.git")
	work := filepath.Join(t.TempDir(), "work")
	sh(t, filepath.Dir(work), "clone", filepath.Join(base, "proj.git"), work)
	sh(t, work, "checkout", "-b", "main")
	writeFile(t, work, "README.md", "hello\n")
	sh(t, work, "add", ".")
	sh(t, work, "commit", "-m", "init")
	sh(t, work, "push", "origin", "main")
	v, err := New("local", vcs.Config{Adapter: adapter, BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, v: v, base: base, work: work, repo: core.RepoSpec{Name: "proj", Branch: "main"}}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commitOn makes a commit on branch (created from main when new) in the worktree and pushes it.
func (e *env) commitOn(branch, file, content string) string {
	e.t.Helper()
	if out, err := exec.Command("git", "-C", e.work, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).CombinedOutput(); err != nil {
		_ = out
		sh(e.t, e.work, "checkout", "-b", branch, "main")
	} else {
		sh(e.t, e.work, "checkout", branch)
	}
	writeFile(e.t, e.work, file, content)
	sh(e.t, e.work, "add", ".")
	sh(e.t, e.work, "commit", "-m", "change "+file)
	sha, err := e.v.PushBranch(context.Background(), e.work, branch)
	if err != nil {
		e.t.Fatal(err)
	}
	return sha
}

func (e *env) eff(kind, branch string, args, expect map[string]any) core.Effect {
	return core.Effect{Key: kind + branch, Kind: kind, Target: vcs.PRTarget("", "proj", branch), Args: args, Expect: expect}
}

func (e *env) apply(eff core.Effect) error { return e.v.Apply(context.Background(), eff) }

func (e *env) mustApply(eff core.Effect) {
	e.t.Helper()
	if err := e.apply(eff); err != nil {
		e.t.Fatalf("%s: %v", eff.Kind, err)
	}
}

func (e *env) read(branch string) *vcs.PRFacts {
	e.t.Helper()
	pr, err := e.v.ReadPR(context.Background(), e.repo, branch)
	if err != nil {
		e.t.Fatal(err)
	}
	return pr
}

func (e *env) open(branch string) {
	e.mustApply(e.eff(vcs.EffectPROpen, branch, map[string]any{"title": "T " + branch, "base": "main"}, nil))
}

func TestPushBranchReturnsRealHeadAndPublishes(t *testing.T) {
	e := newEnv(t)
	sha := e.commitOn("feat", "a.go", "package a\n")
	bare := filepath.Join(e.base, "proj.git")
	if got := sh(t, bare, "rev-parse", "refs/heads/feat"); got != sha {
		t.Fatalf("bare has %s, push returned %s", got, sha)
	}
	if _, err := e.v.PushBranch(context.Background(), e.work, "nope"); err == nil {
		t.Fatal("pushing a missing branch must fail")
	}
}

func TestReadPRNilWithoutPRAndFactsAfterOpen(t *testing.T) {
	e := newEnv(t)
	head := e.commitOn("feat", "a.go", "package a\n")
	if pr := e.read("feat"); pr != nil {
		t.Fatalf("no PR yet, got %+v", pr)
	}
	e.open("feat")
	e.open("feat") // idempotent
	pr := e.read("feat")
	if pr.Number != 1 || pr.Head != head || pr.Base != "main" || pr.Repo != "proj" || pr.CI != "none" ||
		!pr.ProductChanged || pr.Behind || pr.Conflicting || pr.Merged || pr.ApprovedAtHead || pr.ChangesRequestedAtHead {
		t.Fatalf("facts %+v", pr)
	}
	e.commitOn("feat2", "b.go", "package b\n")
	e.open("feat2")
	if n := e.read("feat2").Number; n != 2 {
		t.Fatalf("second PR number %d", n)
	}
	if err := e.apply(e.eff(vcs.EffectPROpen, "ghost", nil, nil)); err == nil {
		t.Fatal("opening a PR for a missing branch must fail")
	}
}

func TestProductChangedIgnoresFactoryFiles(t *testing.T) {
	e := newEnv(t)
	e.commitOn("meta", ".factory/notes.md", "x\n")
	e.open("meta")
	if e.read("meta").ProductChanged {
		t.Fatal(".factory-only change is not a product change")
	}
}

func TestBehindConflictingAndBranchUpdate(t *testing.T) {
	e := newEnv(t)
	e.commitOn("feat", "a.go", "package a\n")
	e.open("feat")

	sh(t, e.work, "checkout", "main")
	writeFile(t, e.work, "other.txt", "x\n")
	sh(t, e.work, "add", ".")
	sh(t, e.work, "commit", "-m", "main moves")
	sh(t, e.work, "push", "origin", "main")

	pr := e.read("feat")
	if !pr.Behind || pr.Conflicting {
		t.Fatalf("want behind only: %+v", pr)
	}
	stale := pr.Head
	e.mustApply(e.eff(vcs.EffectBranchUpdate, "feat", nil, map[string]any{"head": pr.Head}))
	pr = e.read("feat")
	if pr.Behind || pr.Head == stale {
		t.Fatalf("branch not updated: %+v", pr)
	}
	err := e.apply(e.eff(vcs.EffectBranchUpdate, "feat", nil, map[string]any{"head": stale}))
	var pe *core.PreconditionError
	if !errors.As(err, &pe) {
		t.Fatalf("want precondition error, got %v", err)
	}

	// Conflict: both sides edit README.md.
	e.commitOn("clash", "README.md", "mine\n")
	e.open("clash")
	sh(t, e.work, "checkout", "main")
	writeFile(t, e.work, "README.md", "theirs\n")
	sh(t, e.work, "commit", "-am", "main edits readme")
	sh(t, e.work, "push", "origin", "main")
	pr = e.read("clash")
	if !pr.Conflicting || !pr.Behind {
		t.Fatalf("want conflicting: %+v", pr)
	}
	if err := e.apply(e.eff(vcs.EffectBranchUpdate, "clash", nil, map[string]any{"head": pr.Head})); err == nil {
		t.Fatal("conflicting update must fail")
	}
	if err := e.apply(e.eff(vcs.EffectMerge, "clash", nil, map[string]any{"head": pr.Head})); err == nil {
		t.Fatal("conflicting merge must fail")
	}
}

func TestReviewPutDedupesAndApprovalIsPinnedToHead(t *testing.T) {
	e := newEnv(t)
	head := e.commitOn("feat", "a.go", "package a\n")
	e.open("feat")
	put := func(focus, verdict, h string) error {
		return e.apply(e.eff(vcs.EffectReviewPut, "feat", map[string]any{"focus": focus, "verdict": verdict, "body": "b"}, map[string]any{"head": h}))
	}
	if err := put("correctness", "approve", head); err != nil {
		t.Fatal(err)
	}
	if err := put("correctness", "request_changes", head); err != nil { // same focus+head: ignored
		t.Fatal(err)
	}
	pr := e.read("feat")
	if len(pr.Reviews) != 1 || !pr.ApprovedAtHead || pr.ChangesRequestedAtHead || !pr.Reviews[0].IsBot || pr.Reviews[0].Head != head {
		t.Fatalf("facts %+v", pr)
	}
	if err := put("security", "request_changes", head); err != nil {
		t.Fatal(err)
	}
	if pr = e.read("feat"); pr.ApprovedAtHead || !pr.ChangesRequestedAtHead || len(pr.Reviews) != 2 {
		t.Fatalf("facts %+v", pr)
	}
	var pe *core.PreconditionError
	if err := put("x", "approve", "deadbeef"); !errors.As(err, &pe) {
		t.Fatalf("stale head: %v", err)
	}
	if err := put("x", "maybe", head); err == nil {
		t.Fatal("unknown verdict must fail")
	}
	newHead := e.commitOn("feat", "a.go", "package a // v2\n")
	if pr = e.read("feat"); pr.Head != newHead || pr.ApprovedAtHead || pr.ChangesRequestedAtHead || len(pr.Reviews) != 2 {
		t.Fatalf("approval must not carry to new head: %+v", pr)
	}
}

func TestMergeVerifiesHeadAndMergesIntoBaseWithRealGit(t *testing.T) {
	e := newEnv(t)
	head := e.commitOn("feat", "a.go", "package a\n")
	e.open("feat")
	var pe *core.PreconditionError
	if err := e.apply(e.eff(vcs.EffectMerge, "feat", nil, map[string]any{"head": "badsha"})); !errors.As(err, &pe) {
		t.Fatalf("want precondition error, got %v", err)
	}
	if err := e.apply(e.eff(vcs.EffectMerge, "feat", nil, nil)); err == nil {
		t.Fatal("merge without expect.head must fail")
	}
	bare := filepath.Join(e.base, "proj.git")
	if out := sh(t, bare, "ls-tree", "--name-only", "main"); strings.Contains(out, "a.go") {
		t.Fatal("merged too early")
	}
	e.mustApply(e.eff(vcs.EffectMerge, "feat", nil, map[string]any{"head": head}))
	if out := sh(t, bare, "ls-tree", "--name-only", "main"); !strings.Contains(out, "a.go") {
		t.Fatalf("a.go not on main: %s", out)
	}
	if parents := strings.Fields(sh(t, bare, "rev-list", "--parents", "-n", "1", "main")); len(parents) != 3 {
		t.Fatalf("want a merge commit, got %v", parents)
	}
	pr := e.read("feat")
	if !pr.Merged || pr.Head != head {
		t.Fatalf("facts %+v", pr)
	}
	if err := e.apply(e.eff(vcs.EffectMerge, "feat", nil, map[string]any{"head": head})); err == nil {
		t.Fatal("merging a merged PR must fail")
	}
}

func TestRequestReviewersMirrorStageAndRecordFile(t *testing.T) {
	e := newEnv(t)
	e.commitOn("feat", "a.go", "package a\n")
	e.open("feat")
	e.mustApply(e.eff(vcs.EffectPRRequestReviewers, "feat", map[string]any{"reviewers": []any{"alice", "bob"}}, nil))
	e.mustApply(e.eff(vcs.EffectPRRequestReviewers, "feat", map[string]any{"reviewers": []string{"bob", "carol"}}, nil))
	e.mustApply(e.eff(vcs.EffectPRMirrorStage, "feat", map[string]any{"value": "in-review"}, nil))
	f, err := e.v.load("proj")
	if err != nil {
		t.Fatal(err)
	}
	pr := f.find("feat")
	if strings.Join(pr.Reviewers, ",") != "alice,bob,carol" || pr.Stage != "in-review" {
		t.Fatalf("record %+v", pr)
	}
	if _, err := os.Stat(filepath.Join(e.base, "proj.prs.json")); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(e.base, "*.tmp")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	if err := e.apply(e.eff("bogus", "feat", nil, nil)); err == nil {
		t.Fatal("unsupported effect must fail")
	}
	if err := e.apply(e.eff(vcs.EffectReviewPut, "nobranch", nil, nil)); err == nil {
		t.Fatal("no PR must fail")
	}
}

func TestRepoResolvedFromSpecURLAndPlugin(t *testing.T) {
	e := newEnv(t)
	e.commitOn("feat", "a.go", "package a\n")
	e.open("feat")
	// Same adapter instance, repo found only through RepoSpec.URL.
	other := t.TempDir()
	sh(t, other, "clone", "--bare", filepath.Join(e.base, "proj.git"), "elsewhere.git")
	v2, _ := New("l2", vcs.Config{BaseDir: e.base})
	spec := core.RepoSpec{Name: "proj2", URL: filepath.Join(other, "elsewhere.git")}
	data, _ := os.ReadFile(filepath.Join(e.base, "proj.prs.json"))
	_ = os.WriteFile(filepath.Join(e.base, "proj2.prs.json"), data, 0o644)
	pr, err := v2.ReadPR(context.Background(), spec, "feat")
	if err != nil || pr == nil || pr.Repo != "proj2" {
		t.Fatalf("pr=%+v err=%v", pr, err)
	}

	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil || !vcs.HasAdapter(r, "local-git") {
		t.Fatalf("register: %v", err)
	}
	if _, err := New("x", vcs.Config{}); err == nil {
		t.Fatal("base_dir required")
	}
}

func TestLocalGitKittest(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		e := newEnv(t)
		return kittest.Harness{
			VCS:      e.v,
			Repo:     e.repo,
			CommitOn: e.commitOn,
		}
	})
}

func TestValidateRepoNameAndFilenamesWithSpaces(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "../escape"} {
		if _, err := e.v.ReadPR(ctx, core.RepoSpec{Name: bad}, "feat"); err == nil {
			t.Fatalf("expected error for repo name %q", bad)
		}
	}
	e.commitOn("space-feat", "hello world.txt", "content\n")
	e.open("space-feat")
	pr := e.read("space-feat")
	if pr == nil || !pr.ProductChanged {
		t.Fatalf("expected ProductChanged for file with spaces, got %+v", pr)
	}
}

func TestMergeCommitUsesLocalGitConfig(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	globalCfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalCfg, []byte("[user]\n\tname = Local Dev\n\temail = local@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)

	e := newEnv(t)
	head := e.commitOn("feat", "a.go", "package a\n")
	e.open("feat")
	e.mustApply(e.eff(vcs.EffectMerge, "feat", nil, map[string]any{"head": head}))

	got := sh(t, filepath.Join(e.base, "proj.git"), "log", "-1", "--format=%an|%ae|%cn|%ce", "main")
	if want := "Local Dev|local@example.com|Local Dev|local@example.com"; got != want {
		t.Fatalf("merge commit identity = %q, want %q", got, want)
	}
}
