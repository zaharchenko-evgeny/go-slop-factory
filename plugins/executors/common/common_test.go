package common

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, strings.TrimSpace(string(out)))
	}
}

// Several runs prepare worktrees from the same bare mirror at once, through separate books
// (one per executor): the mirror lock must keep the mirror intact.
func TestConcurrentPrepareSharesMirrorLock(t *testing.T) {
	base := t.TempDir()
	remote := filepath.Join(base, "app.git")
	seed := filepath.Join(base, "seed")
	git(t, base, "init", "--bare", "-b", "main", remote)
	git(t, base, "clone", remote, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", ".")
	git(t, seed, "commit", "-m", "init")
	git(t, seed, "push", "origin", "HEAD:main")

	stateDir := filepath.Join(base, "state")
	if err := statekit.NewStateDirAt(stateDir, "f").Init("owner"); err != nil {
		t.Fatal(err)
	}
	const n = 6
	var wg sync.WaitGroup
	errs := make([]error, n)
	wss := make([]runtimekit.Workspace, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var book Book // a fresh book per executor
			wss[i], errs[i] = book.Prepare(context.Background(), runtimekit.WorkspaceSpec{
				FactoryName: "f", RunID: core.RunID(fmt.Sprintf("run%d", i)), Branch: fmt.Sprintf("factory/%d-x", i),
				StateDir: stateDir, WorkDirRoot: filepath.Join(base, "wt"),
				Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "app", URL: remote, Write: true}}},
			})
		}()
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("Prepare %d: %v", i, errs[i])
		}
		if _, err := os.Stat(filepath.Join(wss[i].WorkDir, "README.md")); err != nil {
			t.Fatalf("run %d workspace: %v", i, err)
		}
	}
	mirrors, _ := filepath.Glob(filepath.Join(stateDir, "mirrors", "*.git"))
	if len(mirrors) != 1 {
		t.Fatalf("mirrors = %v, want exactly one", mirrors)
	}
	git(t, mirrors[0], "fsck")
}

func TestValidateCheckoutReuseTTL(t *testing.T) {
	valid := Config{Checkout: "container", Reuse: true, ReuseTTL: "2h"}
	if err := valid.ValidateCheckout(); err != nil {
		t.Fatalf("valid config failed: %v", err)
	}
	if got := valid.ReuseTTLDuration(); got != 2*time.Hour {
		t.Fatalf("ReuseTTLDuration = %v, want 2h", got)
	}
	for name, cfg := range map[string]Config{
		"without reuse": {Checkout: "container", ReuseTTL: "2h"},
		"bad duration":  {Checkout: "container", Reuse: true, ReuseTTL: "soon"},
		"zero":          {Checkout: "container", Reuse: true, ReuseTTL: "0s"},
		"negative":      {Checkout: "container", Reuse: true, ReuseTTL: "-5m"},
	} {
		if err := cfg.ValidateCheckout(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

// A long run must keep both ends of its output: the session id comes first and the result last.
func TestLimitedBufferKeepsBothEnds(t *testing.T) {
	b := &LimitedBuffer{Max: 20}
	for _, s := range []string{"first line\n", strings.Repeat("x", 100), "\nlast line"} {
		if n, err := b.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	got := b.String()
	if !strings.HasPrefix(got, "first line") || !strings.HasSuffix(got, "\nlast line") || len(got) > 60 {
		t.Fatalf("captured %q", got)
	}
	whole := &LimitedBuffer{Max: 20}
	fmt.Fprint(whole, "exactly 20 bytes ok!")
	if whole.String() != "exactly 20 bytes ok!" {
		t.Fatalf("captured %q", whole.String())
	}
}
