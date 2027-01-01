package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// A container checkout pushes HEAD with the executors' own script; every changed repo is pushed.
func TestPushRunBranchFromAContainerCheckout(t *testing.T) {
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	var repos []core.RepoSpec
	for _, name := range []string{"app", "idle"} {
		bare := filepath.Join(root, name+".git")
		git(root, "init", "-q", "--bare", "-b", "main", bare)
		git(root, "clone", "-q", bare, "work/"+name)
		git(filepath.Join(root, "work", name), "commit", "-q", "--allow-empty", "-m", "base")
		git(filepath.Join(root, "work", name), "push", "-q", "origin", "HEAD:main")
		repos = append(repos, core.RepoSpec{Name: name, URL: bare, Branch: "main", Write: true})
	}
	app := filepath.Join(root, "work", "app")
	git(app, "checkout", "-q", "--detach")
	git(app, "commit", "-q", "--allow-empty", "-m", "change")
	def := core.Definition{
		Factory:  core.FactoryConfig{Environments: map[string]core.EnvironmentSpec{"main": {Repos: repos}}},
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"dev": {Config: map[string]any{"output": "push-to-source"}}}},
	}
	run := runtimekit.RunEnv{Env: "main", Node: "dev", Branch: "factory/1", WorkDir: filepath.Join(root, "work"), Checkout: "container"}
	for range 2 {
		if err := pushRunBranch(t.Context(), nil, def, run); err != nil {
			t.Fatal(err)
		}
	}
	if got := git(repos[0].URL, "rev-parse", "factory/1"); got != git(app, "rev-parse", "HEAD") {
		t.Fatalf("pushed %s", got)
	}
	if got := git(repos[1].URL, "branch", "--list", "factory/*"); got != "" {
		t.Fatalf("the unchanged repo got %q", got)
	}
	// The pushed commit is no longer unpushed, but it is still ahead of the base branch.
	for i, want := range []string{"1", "0"} {
		ws := runtimekit.Workspace{RepoDirs: map[string]string{repos[i].Name: filepath.Join(root, "work", repos[i].Name)}}
		if got, err := runScript(t.Context(), common.ContainerAheadOfBaseScript(ws, repos[i])); err != nil || got != want {
			t.Errorf("%s is %q commits ahead of its base, %v, want %s", repos[i].Name, got, err, want)
		}
	}
}

func TestJSONFieldTakesJSONFilesAndPlainText(t *testing.T) {
	file := filepath.Join(t.TempDir(), "list.json")
	if err := os.WriteFile(file, []byte(`["a"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]any{
		`{"k":1}`: map[string]any{"k": 1.0}, `"quoted"`: "quoted", "12": 12.0, "true": true,
		file: []any{"a"}, "@" + file: []any{"a"},
		"CI red: flaky test": "CI red: flaky test", "12 tests fail": "12 tests fail", "to do": "to do",
	} {
		if got, err := parseJSONValue(raw, false); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %#v, %v, want %#v", raw, got, err, want)
		}
	}
	for _, raw := range []string{`{"k":`, `[a]`, "", "missing.json", "@missing"} {
		if got, err := parseJSONValue(raw, false); err == nil {
			t.Errorf("%q = %#v, want an error", raw, got)
		}
	}
}
