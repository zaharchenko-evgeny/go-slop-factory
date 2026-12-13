package common

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestConfigReusesSpec(t *testing.T) {
	rwEnv := core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "app", URL: "https://example.com/app.git", Write: true}}}
	roEnv := core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "docs", URL: "https://example.com/docs.git"}}}

	cases := []struct {
		name string
		cfg  Config
		spec runtimekit.WorkspaceSpec
		want bool
	}{
		{"reuse_writable_with_task", Config{Reuse: true}, runtimekit.WorkspaceSpec{TaskKey: "app-T-1", Environment: rwEnv}, true},
		{"reuse_readonly_skipped", Config{Reuse: true}, runtimekit.WorkspaceSpec{TaskKey: "intake-T-1", Environment: roEnv}, false},
		{"reuse_disabled", Config{Reuse: false}, runtimekit.WorkspaceSpec{TaskKey: "app-T-1", Environment: rwEnv}, false},
		{"missing_task_key", Config{Reuse: true}, runtimekit.WorkspaceSpec{Environment: rwEnv}, false},
	}
	for _, tc := range cases {
		if got := tc.cfg.ReusesSpec(tc.spec); got != tc.want {
			t.Errorf("%s: ReusesSpec = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The idle scan must fail closed: a git error leaves the script nonzero, so the target keeps the
// work it could not prove pushed, and a dot-named repository counts like any other.
func TestIdleUnpushedScriptFailsClosed(t *testing.T) {
	for _, unwanted := range []string{"|| printf 0", "2>/dev/null"} {
		if strings.Contains(IdleUnpushedScript, unwanted) {
			t.Errorf("IdleUnpushedScript swallows an inspection failure with %q", unwanted)
		}
	}
	for _, want := range []string{"set -eu", "/workspace/*/", "/workspace/.[!.]*/"} {
		if !strings.Contains(IdleUnpushedScript, want) {
			t.Errorf("IdleUnpushedScript missing %q", want)
		}
	}
}

func TestContainerWorkspaceSparseValidation(t *testing.T) {
	validSpec := runtimekit.WorkspaceSpec{
		FactoryName: "fx",
		RunID:       "r-1",
		Environment: core.EnvironmentSpec{
			Repos: []core.RepoSpec{{
				Name:   "corpus",
				URL:    "https://example.com/corpus.git",
				Sparse: []string{"core", "docs/sub"},
			}},
		},
	}
	if _, err := ContainerWorkspace(validSpec); err != nil {
		t.Fatalf("valid sparse paths rejected: %v", err)
	}

	invalidPaths := [][]string{
		{""},
		{"/abs/path"},
		{`\win\path`},
		{"../escape"},
		{"a/../b"},
		{"line1\nline2"},
		{"null\x00byte"},
	}
	for _, bad := range invalidPaths {
		sp := validSpec
		sp.Environment.Repos = []core.RepoSpec{{Name: "corpus", URL: "https://example.com/corpus.git", Sparse: bad}}
		if _, err := ContainerWorkspace(sp); err == nil {
			t.Errorf("expected error for invalid sparse path %q, got nil", bad)
		}
	}
}

func TestContainerPrepareAndEnvBakeScripts(t *testing.T) {
	spec := runtimekit.WorkspaceSpec{
		FactoryName:     "fx",
		RunID:           "r-1",
		EnvironmentName: "intake",
		Branch:          "ez/T-1",
		ConfigDir:       "/tmp/cfg",
		Environment: core.EnvironmentSpec{
			Setup: "cd /workspace/app && go mod download",
			Repos: []core.RepoSpec{
				{Name: "app", URL: "https://example.com/app.git", Branch: "main", Write: true},
				{Name: "corpus", URL: "https://example.com/corpus.git", Branch: "main", Sparse: []string{"core", "docs"}},
			},
		},
	}
	ws, err := ContainerWorkspace(spec)
	if err != nil {
		t.Fatalf("ContainerWorkspace: %v", err)
	}

	prep := ContainerPrepareScript(spec, ws)
	for _, want := range []string{
		"--depth 1 --filter=blob:none --sparse",
		`sparse-checkout set --cone 'core' 'docs'`,
		`fetch --quiet --depth 1 origin '+refs/heads/main:refs/remotes/origin/main'`,
		`rev-parse --verify --quiet HEAD || true`,
		`fetch --quiet --prune origin`,
	} {
		if !strings.Contains(prep, want) {
			t.Errorf("ContainerPrepareScript missing %q\nscript:\n%s", want, prep)
		}
	}

	bake := ContainerEnvBakeScript(spec, ws)
	for _, want := range []string{
		`trap 'rm -f "$_askpass"' EXIT`,
		"--depth 1 --filter=blob:none --sparse",
		`sparse-checkout set --cone 'core' 'docs'`,
		`(cd '/workspace' && sh -ec 'cd /workspace/app && go mod download')`,
	} {
		if !strings.Contains(bake, want) {
			t.Errorf("ContainerEnvBakeScript missing %q\nscript:\n%s", want, bake)
		}
	}
}

func TestContainerMultiWritableRepos(t *testing.T) {
	spec := runtimekit.WorkspaceSpec{
		FactoryName: "fx",
		RunID:       "r-multi",
		Branch:      "ez/T-2",
		ConfigDir:   "/tmp/cfg",
		Environment: core.EnvironmentSpec{
			Repos: []core.RepoSpec{
				{Name: "a", URL: "https://example.com/a.git", Branch: "main", Write: true},
				{Name: "b", URL: "https://example.com/b.git", Branch: "main", Write: true},
				{Name: "ro", URL: "https://example.com/ro.git", Branch: "main"},
			},
		},
	}
	ws, err := ContainerWorkspace(spec)
	if err != nil {
		t.Fatalf("ContainerWorkspace: %v", err)
	}
	if ws.WorkDir != ContainerWorkspaceRoot {
		t.Fatalf("WorkDir = %q, want %q", ws.WorkDir, ContainerWorkspaceRoot)
	}
	if got := ws.WritableRepos(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("WritableRepos = %v, want [a b]", got)
	}

	prep := ContainerPrepareScript(spec, ws)
	for _, want := range []string{".pre_write_head_a", ".pre_write_head_b", ".pre_ro_ro"} {
		if !strings.Contains(prep, want) {
			t.Errorf("ContainerPrepareScript missing %q", want)
		}
	}
	hygiene := ContainerHygieneScript(ws, true)
	for _, want := range []string{".pre_write_head_a", ".pre_write_head_b", ".pre_ro_ro"} {
		if !strings.Contains(hygiene, want) {
			t.Errorf("ContainerHygieneScript missing %q", want)
		}
	}
	headScript := ContainerHeadSHAScript(ws)
	for _, want := range []string{"'/workspace/a'", "'/workspace/b'"} {
		if !strings.Contains(headScript, want) {
			t.Errorf("ContainerHeadSHAScript missing %q", want)
		}
	}
	unpushed := ContainerHasUnpushedScript(ws)
	for _, want := range []string{"_total=0", "'/workspace/a'", "'/workspace/b'"} {
		if !strings.Contains(unpushed, want) {
			t.Errorf("ContainerHasUnpushedScript missing %q", want)
		}
	}
	push := ContainerPushScript(ws, "ez/T-2")
	for _, want := range []string{`rev-list --count HEAD --not --remotes`, "'/workspace/a'", "'/workspace/b'"} {
		if !strings.Contains(push, want) {
			t.Errorf("ContainerPushScript missing %q", want)
		}
	}
}
