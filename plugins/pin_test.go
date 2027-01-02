package plugins_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

const pinnedFactory = `
name: f
trackers:
  tasks: { adapter: markdown, path: tasks }
environments:
  main: { tracker: tasks }
`

func newRegistry(t *testing.T) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	return reg
}

func put(t *testing.T, dir, name, text string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil
}

func pin(t *testing.T, reg *core.Registry, dir string) core.Definition {
	t.Helper()
	def, err := plugins.LoadDefinition(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := plugins.PinDefinition(context.Background(), reg, def)
	if err != nil {
		t.Fatal(err)
	}
	return pinned
}

func TestPinnedDefinitionKeepsItsFilesAndUsesTheDataOfTheOriginal(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	reg := newRegistry(t)
	dir := writeDefinition(t, pinnedFactory)
	put(t, dir, "roles/dev/role.md", "one", 0o644)
	put(t, dir, "scripts/run.sh", "#!/bin/sh\n", 0o755)
	put(t, dir, "tasks/T-1.md", "data", 0o644)
	if err := os.Symlink("roles/dev/role.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "shared.md")
	put(t, filepath.Dir(outside), "shared.md", "shared", 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, "shared.md")); err != nil {
		t.Fatal(err)
	}

	v1 := pin(t, reg, dir)
	put(t, dir, "roles/dev/role.md", "two", 0o644)
	if got := read(t, v1.Dir, "roles/dev/role.md") + read(t, v1.Dir, "link.md") + read(t, v1.Dir, "shared.md"); got != "oneoneshared" {
		t.Fatalf("the copy changed with the original: %q", got)
	}
	if st, err := os.Stat(filepath.Join(v1.Dir, "scripts/run.sh")); err != nil || st.Mode()&0o111 == 0 {
		t.Fatalf("script = %v, %v, want it executable", st, err)
	}
	if exists(v1.Dir, "tasks") {
		t.Fatal("the copy holds the tasks")
	}
	if v1.HomeDir() != dir || v1.Factory.Trackers["tasks"].BaseDir != dir || !strings.HasPrefix(v1.Version, "files-") {
		t.Fatalf("home %q, tracker base %q, version %q", v1.HomeDir(), v1.Factory.Trackers["tasks"].BaseDir, v1.Version)
	}
	v2 := pin(t, reg, dir)
	if v2.Dir == v1.Dir || v2.Version == v1.Version {
		t.Fatalf("a changed definition kept its version %s", v2.Version)
	}
	put(t, dir, "roles/dev/role.md", "one", 0o644)
	put(t, dir, "tasks/T-2.md", "more data", 0o644)
	if again := pin(t, reg, dir); again.Dir != v1.Dir {
		t.Fatalf("the same content has two copies: %s, %s", again.Dir, v1.Dir)
	}
	if same := pin(t, reg, v1.Dir); same.Dir != v1.Dir {
		t.Fatalf("a copy was copied to %s", same.Dir)
	}
	// The command of an agent loads the copy it was started with and works on the same data.
	loaded, err := plugins.LoadDefinition(reg, v1.Dir)
	if err != nil || loaded.HomeDir() != dir || loaded.Version != v1.Version {
		t.Fatalf("loaded = %q %q, %v", loaded.HomeDir(), loaded.Version, err)
	}
}

// gitDefinition is a clone with the definition in factory/ and its origin.
func gitDefinition(t *testing.T) (work, origin string) {
	t.Helper()
	root := t.TempDir()
	origin = kittest.BareRepo(t, root, "team")
	work = filepath.Join(root, "work")
	kittest.Git(t, root, "clone", "-q", origin, work)
	put(t, work, "factory/factory.yaml", pinnedFactory, 0o644)
	put(t, work, "factory/workflow.yaml", "stages: {}\n", 0o644)
	put(t, work, "factory/role.md", "one", 0o644)
	put(t, work, "factory/run.sh", "#!/bin/sh\n", 0o755)
	put(t, work, ".gitignore", "secret.env\n", 0o644)
	commit(t, work, "one")
	return work, origin
}

func commit(t *testing.T, work, msg string) string {
	t.Helper()
	kittest.Git(t, work, "add", "-A")
	kittest.Git(t, work, "commit", "-q", "-m", msg)
	kittest.Git(t, work, "push", "-q", "origin", "HEAD:main")
	return strings.TrimSpace(kittest.Git(t, work, "rev-parse", "--short=12", "HEAD"))
}

func TestPinnedGitDefinitionIsNamedByItsCommit(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	reg := newRegistry(t)
	work, _ := gitDefinition(t)
	head := strings.TrimSpace(kittest.Git(t, work, "rev-parse", "--short=12", "HEAD"))
	put(t, work, "factory/secret.env", "TOKEN=x", 0o600)
	put(t, work, "factory/tasks/T-1.md", "data", 0o644)
	clean := pin(t, reg, filepath.Join(work, "factory"))
	if clean.Version != head || exists(clean.Dir, "secret.env") {
		t.Fatalf("version = %q, want %q without the ignored file", clean.Version, head)
	}
	put(t, work, "README.md", "unrelated", 0o644)
	commit(t, work, "outside the definition")
	if v := pin(t, reg, filepath.Join(work, "factory")).Version; v != head {
		t.Fatalf("version = %q after a commit that leaves the definition alone, want %q", v, head)
	}
	put(t, work, "factory/role.md", "two", 0o644)
	if v := pin(t, reg, filepath.Join(work, "factory")).Version; !strings.HasPrefix(v, head+"-dirty-") {
		t.Fatalf("version of uncommitted changes = %q", v)
	}
}

func TestFollowedDefinitionComesFromTheBranchAndLeavesTheCheckoutAlone(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	ctx, reg := context.Background(), newRegistry(t)
	work, origin := gitDefinition(t)
	other := filepath.Join(t.TempDir(), "other")
	kittest.Git(t, filepath.Dir(other), "clone", "-q", "-b", "main", origin, other)

	def, err := plugins.LoadDefinition(reg, filepath.Join(work, "factory"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, work, "factory/role.md", "local edit", 0o644)
	first, err := plugins.FollowDefinition(ctx, reg, def, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, first.Dir, "role.md"); got != "one" {
		t.Fatalf("role = %q, want the branch's", got)
	}
	put(t, other, "factory/role.md", "merged", 0o644)
	head := commit(t, other, "two")
	next, err := plugins.FollowDefinition(ctx, reg, first, "main") // as the daemon asks: from the copy
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(next.Dir, "run.sh"))
	if next.Version != head || read(t, next.Dir, "role.md") != "merged" || next.HomeDir() != def.Dir || st.Mode()&0o111 == 0 {
		t.Fatalf("followed = %q home %q mode %v", next.Version, next.HomeDir(), st.Mode())
	}
	if got := read(t, work, "factory/role.md"); got != "local edit" {
		t.Fatalf("the checkout changed: %q", got)
	}
	put(t, other, "factory/factory.yaml", "name: [", 0o644)
	commit(t, other, "broken")
	if _, err := plugins.FollowDefinition(ctx, reg, next, "main"); err == nil {
		t.Fatal("a broken definition loaded")
	}
	if _, err := plugins.FollowDefinition(ctx, reg, next, "nope"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("a missing branch = %v", err)
	}
}

func TestOldCopiesAreRemovedButNotTheOneInUse(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	reg := newRegistry(t)
	dir := writeDefinition(t, pinnedFactory)
	var dirs []string
	for _, text := range []string{"ran", "unused", "now"} {
		put(t, dir, "role.md", text, 0o644)
		d := pin(t, reg, dir).Dir
		dirs = append(dirs, d)
		old := time.Now().Add(-30 * 24 * time.Hour)
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
		if text == "ran" {
			sd, err := statekit.NewStateDir("f")
			if err != nil {
				t.Fatal(err)
			}
			if err := sd.WriteVersion(statekit.VersionState{Dir: d}); err != nil {
				t.Fatal(err)
			}
		}
	}
	pin(t, reg, dir)
	if !exists(dirs[0], "") || exists(dirs[1], "") || !exists(dirs[2], "") {
		t.Fatalf("ran %v, unused %v, now %v", exists(dirs[0], ""), exists(dirs[1], ""), exists(dirs[2], ""))
	}
}
