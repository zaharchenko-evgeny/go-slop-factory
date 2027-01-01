package workspacekit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// makeRemote creates a bare "remote" with one commit on main.
func makeRemote(t *testing.T, name string) string {
	t.Helper()
	base := t.TempDir()
	remote := filepath.Join(base, name+".git")
	work := filepath.Join(base, "seed")
	run(t, base, "init", "--bare", "-b", "main", remote)
	run(t, base, "clone", remote, work)
	os.WriteFile(filepath.Join(work, "README.md"), []byte(name), 0o644)
	run(t, work, "add", ".")
	run(t, work, "commit", "-m", "init")
	run(t, work, "push", "origin", "HEAD:main")
	return remote
}

func fixture(t *testing.T) (*Manager, runtimekit.WorkspaceSpec, map[string]string) {
	t.Helper()
	sd := statekit.NewStateDirAt(filepath.Join(t.TempDir(), "state"), "f")
	if err := sd.Init("owner"); err != nil {
		t.Fatal(err)
	}
	remotes := map[string]string{"app": makeRemote(t, "app"), "lib": makeRemote(t, "lib"), "docs": makeRemote(t, "docs")}
	spec := runtimekit.WorkspaceSpec{
		FactoryName: "f", RunID: "run1", Branch: "factory/1-x",
		Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{
			{Name: "app", URL: remotes["app"], Write: true},
			{Name: "lib", URL: remotes["lib"]},
			{Name: "docs", URL: remotes["docs"]},
		}},
	}
	return New(sd, filepath.Join(t.TempDir(), "wt")), spec, remotes
}

func TestPrepareLayout(t *testing.T) {
	ctx := context.Background()
	m, spec, remotes := fixture(t)
	ws, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if ws.WriteRepo != "app" || ws.WorkDir != filepath.Join(ws.RootDir, "app") {
		t.Fatalf("%+v", ws)
	}
	if !ws.ReadOnlySet["lib"] || !ws.ReadOnlySet["docs"] || ws.ReadOnlySet["app"] {
		t.Fatalf("%v", ws.ReadOnlySet)
	}
	// Siblings resolve as ../<repo> from the work dir.
	for _, n := range []string{"lib", "docs"} {
		if _, err := os.Stat(filepath.Join(ws.WorkDir, "..", n, "README.md")); err != nil {
			t.Fatalf("sibling %s: %v", n, err)
		}
	}
	if b := run(t, ws.WorkDir, "rev-parse", "--abbrev-ref", "HEAD"); b != "factory/1-x" {
		t.Fatalf("branch %q", b)
	}
	if b := run(t, ws.RepoDirs["lib"], "rev-parse", "--abbrev-ref", "HEAD"); b != "HEAD" {
		t.Fatalf("lib must be detached, got %q", b)
	}
	if ws.Meta["ro_head:lib"] != run(t, remotes["lib"], "rev-parse", "main") {
		t.Fatal("ro head not recorded")
	}
	// Mirrors live in the state dir.
	ms, _ := filepath.Glob(filepath.Join(m.state.MirrorsDir(), "*.git"))
	if len(ms) != 3 {
		t.Fatalf("mirrors: %v", ms)
	}
	if err := m.VerifyHygiene(ctx, ws); err != nil {
		t.Fatalf("fresh workspace must be clean: %v", err)
	}
}

func TestPrepareIdempotentAndExistingRemoteBranch(t *testing.T) {
	ctx := context.Background()
	m, spec, remotes := fixture(t)
	// Remote already has the branch with an extra commit.
	w := filepath.Join(t.TempDir(), "w")
	run(t, "", "clone", remotes["app"], w)
	run(t, w, "checkout", "-b", spec.Branch)
	os.WriteFile(filepath.Join(w, "feature.txt"), []byte("x"), 0o644)
	run(t, w, "add", ".")
	run(t, w, "commit", "-m", "feat")
	run(t, w, "push", "origin", spec.Branch)

	ws, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.WorkDir, "feature.txt")); err != nil {
		t.Fatalf("existing remote branch not used: %v", err)
	}
	// Local uncommitted work survives a second Prepare.
	os.WriteFile(filepath.Join(ws.WorkDir, "wip.txt"), []byte("y"), 0o644)
	ws2, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if ws2.RootDir != ws.RootDir || ws2.WorkDir != ws.WorkDir || ws2.Meta["ro_head:lib"] != ws.Meta["ro_head:lib"] {
		t.Fatalf("%+v vs %+v", ws2, ws)
	}
	if _, err := os.Stat(filepath.Join(ws.WorkDir, "wip.txt")); err != nil {
		t.Fatal("re-Prepare destroyed work")
	}
}

func TestMirrorFetchOnReuse(t *testing.T) {
	ctx := context.Background()
	m, spec, remotes := fixture(t)
	ws1, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	// Remote advances; a new run sees the new tip in read-only siblings.
	w := filepath.Join(t.TempDir(), "w")
	run(t, "", "clone", remotes["lib"], w)
	os.WriteFile(filepath.Join(w, "new.txt"), []byte("n"), 0o644)
	run(t, w, "add", ".")
	run(t, w, "commit", "-m", "more")
	run(t, w, "push", "origin", "HEAD:main")
	spec.RunID = "run2"
	spec.Branch = "factory/2-y"
	ws2, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws2.RepoDirs["lib"], "new.txt")); err != nil {
		t.Fatal("mirror not refreshed")
	}
	if ws1.Meta["ro_head:lib"] == ws2.Meta["ro_head:lib"] {
		t.Fatal("expected different base")
	}
}

func TestVerifyHygiene(t *testing.T) {
	ctx := context.Background()
	m, spec, _ := fixture(t)
	ws, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	// .factory in the writable repo
	fdir := filepath.Join(ws.WorkDir, "sub", ".factory")
	os.MkdirAll(fdir, 0o755)
	if err := m.VerifyHygiene(ctx, ws); err == nil || !strings.Contains(err.Error(), ".factory") {
		t.Fatalf("want .factory error, got %v", err)
	}
	os.RemoveAll(filepath.Join(ws.WorkDir, "sub"))
	if err := m.VerifyHygiene(ctx, ws); err != nil {
		t.Fatal(err)
	}
	// Edit to a read-only sibling
	lib := ws.RepoDirs["lib"]
	os.WriteFile(filepath.Join(lib, "README.md"), []byte("hacked"), 0o644)
	if err := m.VerifyHygiene(ctx, ws); err == nil || !strings.Contains(err.Error(), "lib") {
		t.Fatalf("want lib dirty error, got %v", err)
	}
	run(t, lib, "checkout", "--", ".")
	// Committed change moves HEAD
	os.WriteFile(filepath.Join(lib, "x.txt"), []byte("x"), 0o644)
	run(t, lib, "add", ".")
	run(t, lib, "commit", "-m", "sneaky")
	if err := m.VerifyHygiene(ctx, ws); err == nil || !strings.Contains(err.Error(), "HEAD moved") {
		t.Fatalf("want HEAD moved, got %v", err)
	}
	// Writes in the writable repo are fine.
	os.WriteFile(filepath.Join(ws.WorkDir, "ok.txt"), []byte("x"), 0o644)
}

func TestTeardown(t *testing.T) {
	ctx := context.Background()
	m, spec, _ := fixture(t)
	ws, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Teardown(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("root remains: %v", err)
	}
	mirrors, _ := filepath.Glob(filepath.Join(m.state.MirrorsDir(), "*.git"))
	for _, mir := range mirrors {
		out := run(t, mir, "worktree", "list", "--porcelain")
		if strings.Count(out, "worktree ") != 1 {
			t.Fatalf("stale worktree registration in %s:\n%s", mir, out)
		}
	}
	// Same run can be prepared again after teardown, branch included.
	if _, err := m.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := m.Teardown(ctx, ws); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyEnvironmentWorkDir(t *testing.T) {
	ctx := context.Background()
	m, spec, _ := fixture(t)
	spec.Branch = ""
	spec.Environment.Repos[0].Write = false
	ws, err := m.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if ws.WriteRepo != "" || ws.WorkDir != ws.RepoDirs["app"] || len(ws.ReadOnlySet) != 3 {
		t.Fatalf("%+v", ws)
	}
	empty := runtimekit.WorkspaceSpec{FactoryName: "f", RunID: "none"}
	ws, err = m.Prepare(ctx, empty)
	if err != nil || ws.WorkDir != ws.RootDir {
		t.Fatalf("%+v %v", ws, err)
	}
}

// Two managers share nothing in memory, like two factory processes on one state dir: the
// mirror lock file alone must serialize their Prepare and Teardown against the same mirror.
// Runs of one factory share a directory. The end of one must not take it away from another that starts.
func TestTeardownDoesNotBreakAnotherPrepare(t *testing.T) {
	m, spec, _ := fixture(t)
	spec.Environment.Repos = nil
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 200 {
				s := spec
				s.RunID = core.RunID(fmt.Sprintf("run-%d-%d", w, i))
				ws, err := m.Prepare(context.Background(), s)
				if err == nil {
					err = m.Teardown(context.Background(), ws)
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestSeparateManagersPrepareAndTeardownSameMirror(t *testing.T) {
	ctx := context.Background()
	sd := statekit.NewStateDirAt(filepath.Join(t.TempDir(), "state"), "f")
	if err := sd.Init("owner"); err != nil {
		t.Fatal(err)
	}
	remote := makeRemote(t, "app")
	wt := filepath.Join(t.TempDir(), "wt")
	managers := []*Manager{New(sd, wt), New(sd, wt)}
	specFor := func(i int) runtimekit.WorkspaceSpec {
		return runtimekit.WorkspaceSpec{
			FactoryName: "f", RunID: core.RunID(fmt.Sprintf("run%d", i)), Branch: fmt.Sprintf("factory/%d-x", i),
			Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "app", URL: remote, Write: true}}},
		}
	}
	const n = 4
	old := make([]runtimekit.Workspace, n)
	for i := range n {
		ws, err := managers[i%2].Prepare(ctx, specFor(i))
		if err != nil {
			t.Fatalf("Prepare %d: %v", i, err)
		}
		old[i] = ws
	}
	var wg sync.WaitGroup
	errs := make([]error, 2*n)
	for i := range n {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errs[i] = managers[i%2].Prepare(ctx, specFor(n+i))
		}()
		go func() {
			defer wg.Done()
			errs[n+i] = managers[(i+1)%2].Teardown(ctx, old[i])
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("op %d: %v", i, err)
		}
	}
	mirrors, _ := filepath.Glob(filepath.Join(sd.MirrorsDir(), "*.git"))
	if len(mirrors) != 1 {
		t.Fatalf("mirrors = %v, want exactly one", mirrors)
	}
	run(t, mirrors[0], "fsck")
	if got := strings.Count(run(t, mirrors[0], "worktree", "list"), "\n") + 1; got != n+1 {
		t.Fatalf("worktree list has %d entries, want the bare mirror plus %d runs", got, n)
	}
	for i := range n {
		if _, err := os.Stat(old[i].RootDir); !os.IsNotExist(err) {
			t.Fatalf("run %d root still present: %v", i, err)
		}
	}
}
