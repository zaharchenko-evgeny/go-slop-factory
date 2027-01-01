package runtimekit

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// teamDefinition writes a team definition (at the root or in a nested factory/) and returns it.
func teamDefinition(t *testing.T, nested bool, declared Declared) (root string, def core.Definition) {
	t.Helper()
	root = t.TempDir()
	gitIn(t, root, "init", "-b", "main")
	defDir := root
	if nested {
		defDir = filepath.Join(root, DefinitionSubdir)
	}
	write(t, defDir, "factory.yaml", "name: team\n")
	write(t, defDir, "workflow.yaml", "stages:\n  working:\n    in-dev:\n      node: dev\nnodes:\n  dev:\n    agent: dev\n")
	return root, core.Definition{Dir: defDir, Factory: Set(core.FactoryConfig{Name: "team", Environments: map[string]core.EnvironmentSpec{
		"main": {Tools: []string{"envtool"}},
	}}, declared), Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"dev": {Agent: "dev"}}}}
}

func gitIn(t *testing.T, dir string, args ...string) string {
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

func commitAll(t *testing.T, dir, message string) string {
	t.Helper()
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-m", message)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func resolveRegistry(t *testing.T, agent Agent) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	if err := reg.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	if agent != nil {
		RegisterAgent(reg, agent)
	}
	return reg
}

func TestResolveFindsTheRootAndTheNestedDefinition(t *testing.T) {
	for _, nested := range []bool{false, true} {
		root, def := teamDefinition(t, nested, Declared{
			Roles:  map[string]RoleSpec{"dev": {}},
			Agents: map[string]AgentSpec{"dev": {Role: "dev", Harness: "fake"}},
		})
		reg := resolveRegistry(t, stubAgent{name: "fake"})
		got, err := Resolve(t.Context(), def, reg, ResolveInput{Environment: "main", Node: "dev"})
		if err != nil {
			t.Fatalf("nested=%v: %v", nested, err)
		}
		if got.DefinitionDir != def.Dir {
			t.Fatalf("nested=%v: definition dir = %q, want %q", nested, got.DefinitionDir, def.Dir)
		}
		if got.Root != root {
			t.Fatalf("nested=%v: root = %q, want %q", nested, got.Root, root)
		}
		wantSubdir := ""
		if nested {
			wantSubdir = DefinitionSubdir
		}
		if got.DefinitionSubdir != wantSubdir {
			t.Fatalf("nested=%v: subdir = %q, want %q", nested, got.DefinitionSubdir, wantSubdir)
		}
	}
}

func TestResolveRefusesADefinitionInsideTheProjectRoot(t *testing.T) {
	projectRoot := t.TempDir()
	root := filepath.Join(projectRoot, "run-1", "project")
	for _, dir := range []string{root, filepath.Join(root, DefinitionSubdir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "factory.yaml", "name: team\n")
		write(t, dir, "workflow.yaml", "nodes: {}\n")
		def := core.Definition{Dir: dir, Factory: Set(core.FactoryConfig{Name: "team"}, Declared{
			Roles:  map[string]RoleSpec{"dev": {}},
			Agents: map[string]AgentSpec{"dev": {Role: "dev", Harness: "fake"}},
		}), Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"dev": {Agent: "dev"}}}}
		_, err := Resolve(t.Context(), def, resolveRegistry(t, stubAgent{name: "fake"}), ResolveInput{
			Environment: "main", Node: "dev", ProjectRoot: projectRoot,
		})
		if err == nil || !strings.Contains(err.Error(), "project copy") {
			t.Fatalf("definition %q: want a project-copy error, got %v", dir, err)
		}
	}
}

func TestResolveHashIgnoresTheProjectCopyOfTheDefinition(t *testing.T) {
	root, def := teamDefinition(t, true, Declared{
		Roles:  map[string]RoleSpec{"dev": {Skills: []string{"tdd"}}},
		Agents: map[string]AgentSpec{"dev": {Role: "dev", Harness: "fake"}},
	})
	reg := resolveRegistry(t, stubAgent{name: "fake"})
	workspace := t.TempDir()
	in := ResolveInput{Environment: "main", Node: "dev", ProjectRoot: workspace}
	started, err := Resolve(t.Context(), def, reg, in)
	if err != nil {
		t.Fatal(err)
	}

	// A checkout of the project that carries its own copy of the definition is what a pulled
	// request looks like; editing it must change neither the instructions nor the identity.
	write(t, filepath.Join(workspace, "project"), filepath.Join(DefinitionSubdir, "workflow.yaml"), "nodes:\n  dev:\n    agent: other\n")
	after, err := Resolve(t.Context(), def, reg, in)
	if err != nil {
		t.Fatal(err)
	}
	if after.Hash != started.Hash || after.DefinitionDir != started.DefinitionDir || after.Agent != started.Agent {
		t.Fatalf("project copy changed the run: %+v != %+v", after, started)
	}

	// A BPMN file is not one of the hashed files, but its process is part of the loaded workflow.
	process := def
	process.Workflow.Stages.Final = append(slices.Clone(def.Workflow.Stages.Final), "from-a-diagram")
	if got, err := Resolve(t.Context(), process, reg, in); err != nil || got.Hash == started.Hash {
		t.Fatalf("a changed process kept the resolved hash (err %v)", err)
	}

	// Editing the trusted definition does change the identity and, before a commit, the revision.
	write(t, def.Dir, "workflow.yaml", "nodes:\n  dev:\n    agent: dev\n    when: \"true\"\n")
	changed, err := Resolve(t.Context(), def, reg, in)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Hash == started.Hash {
		t.Fatal("an edited definition kept its resolved hash")
	}
	if changed.Revision == started.Revision {
		t.Fatal("an edited definition kept its content-hash revision")
	}
	rev := commitAll(t, root, "edit the definition")
	if changed.Revision == rev {
		t.Fatalf("revision %q was resolved before the commit", rev)
	}
}

// TestResolveHashIgnoresACommitOutsideTheDefinition keeps the run identity when the team repository
// advances anywhere but its definition; the content hash alone says whether a definition changed.
func TestResolveHashIgnoresACommitOutsideTheDefinition(t *testing.T) {
	root, def := teamDefinition(t, true, Declared{
		Roles:  map[string]RoleSpec{"dev": {}},
		Agents: map[string]AgentSpec{"dev": {Role: "dev", Harness: "fake"}},
	})
	reg := resolveRegistry(t, stubAgent{name: "fake"})
	in := ResolveInput{Environment: "main", Node: "dev"}
	started, err := Resolve(t.Context(), def, reg, in)
	if err != nil {
		t.Fatal(err)
	}

	write(t, root, "README.md", "team notes\n")
	commitAll(t, root, "note for the team")
	after, err := Resolve(t.Context(), def, reg, in)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision == started.Revision {
		t.Fatalf("revision %q did not move with the commit", after.Revision)
	}
	if after.Hash != started.Hash {
		t.Fatalf("a commit outside the definition changed the run identity: %s != %s", after.Hash, started.Hash)
	}
}

func TestResolvedCarriesTheRunInputs(t *testing.T) {
	root, def := teamDefinition(t, false, Declared{
		Defaults: DefaultsConfig{Skills: []string{"shared"}, Tools: []string{"basetool"}},
		Skills:   map[string]SkillSpec{"shared": {Path: "."}, "tdd": {Path: "."}},
		Tools:    map[string]ToolSpec{"basetool": {Script: "base.sh"}, "envtool": {Script: "env.sh"}, "agenttool": {Script: "agent.sh"}},
		Roles:    map[string]RoleSpec{"dev": {Skills: []string{"tdd"}}},
		Agents:   map[string]AgentSpec{"dev": {Role: "dev", Harness: "fake", Model: "big", Tools: []string{"agenttool"}}},
		Models:   map[string]string{"big": "vendor/model-1"},
	})
	rev := commitAll(t, root, "team definition")
	gitIn(t, root, "remote", "add", "origin", "git@example.invalid:acme/team.git")

	got, err := Resolve(t.Context(), def, resolveRegistry(t, toolAgent{pkg: "@example/cli@1.0.0"}), ResolveInput{
		Environment: "main", Node: "dev", Executor: "host",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Repository != "git@example.invalid:acme/team.git" || got.Revision != rev {
		t.Fatalf("definition identity = %q@%s, want the team repo at %s", got.Repository, got.Revision, rev)
	}
	for _, want := range [][2]string{
		{"environment", got.Environment}, {"agent", got.Agent}, {"role", got.Role},
		{"model", got.Model}, {"harness", got.Harness}, {"executor", got.Executor},
	} {
		wantValue, ok := map[string]string{
			"environment": "main", "agent": "dev", "role": "dev", "model": "vendor/model-1",
			"harness": "fake", "executor": "host",
		}[want[0]]
		if !ok || want[1] != wantValue {
			t.Fatalf("%s = %q, want %q", want[0], want[1], wantValue)
		}
	}
	if names := toolNames(got.Tools); !slices.Equal(names, []string{"basetool", "envtool", "agenttool", "fake"}) {
		t.Fatalf("tools = %v", names)
	}
	for _, tool := range got.Tools {
		if tool.Dir != def.Dir {
			t.Fatalf("tool %q dir = %q, want %q", tool.Name, tool.Dir, def.Dir)
		}
	}
	if !slices.Equal(got.Skills, []string{"shared", "tdd"}) {
		t.Fatalf("skills = %v", got.Skills)
	}
}

func TestResolveFailsBeforeALaunch(t *testing.T) {
	declared := Declared{
		Roles:  map[string]RoleSpec{"dev": {}},
		Agents: map[string]AgentSpec{"dev": {Role: "dev", Harness: "fake"}},
	}
	root, def := teamDefinition(t, false, declared)
	reg := resolveRegistry(t, stubAgent{name: "fake"})

	if _, err := Resolve(t.Context(), core.Definition{Dir: filepath.Join(root, "gone"), Factory: def.Factory}, reg, ResolveInput{Environment: "main", Node: "dev"}); err == nil || !strings.Contains(err.Error(), "trusted revision") {
		t.Fatalf("missing revision: %v", err)
	}
	noHarness := Set(def.Factory, Declared{Roles: declared.Roles, Agents: map[string]AgentSpec{"dev": {Role: "dev"}}})
	if _, err := Resolve(t.Context(), core.Definition{Dir: def.Dir, Factory: noHarness, Workflow: def.Workflow}, reg, ResolveInput{Environment: "main", Node: "dev", Harness: "unregistered"}); err == nil || !strings.Contains(err.Error(), "unknown harness") {
		t.Fatalf("unknown harness: %v", err)
	}
	human := Set(def.Factory, Declared{Roles: declared.Roles, Agents: map[string]AgentSpec{"dev": {Role: "dev", Harness: HarnessHuman}}})
	if _, err := Resolve(t.Context(), core.Definition{Dir: def.Dir, Factory: human, Workflow: def.Workflow}, reg, ResolveInput{Environment: "main", Node: "dev"}); err == nil || !strings.Contains(err.Error(), "runs no agent here") {
		t.Fatalf("human harness: %v", err)
	}
	if _, err := Resolve(t.Context(), def, reg, ResolveInput{Environment: "nope", Node: "dev"}); err == nil || !strings.Contains(err.Error(), "unknown environment") {
		t.Fatalf("unknown environment: %v", err)
	}
	if _, err := Resolve(t.Context(), def, reg, ResolveInput{Environment: "main", Node: "nope"}); err == nil || !strings.Contains(err.Error(), "unknown node") {
		t.Fatalf("unknown node: %v", err)
	}
}
