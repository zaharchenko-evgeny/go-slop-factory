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
