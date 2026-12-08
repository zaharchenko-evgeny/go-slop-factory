package local

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
)

func TestNewDecodesEveryConfigKey(t *testing.T) {
	var sc core.SurfaceConfig
	if err := yaml.Unmarshal([]byte(`
type: local
executor: sbx
harness: codex
max_parallel: 3
poll_interval: 1m
worktree_root: /tmp/worktrees
journal: memory
extra: {listen_addr: "127.0.0.1:0"}
project_id: not-read
`), &sc); err != nil {
		t.Fatal(err)
	}
	s, err := New("local-sbx", sc, core.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	got := s.cfg
	got.SurfaceConfig = core.SurfaceConfig{}
	want := Config{Executor: "sbx", Harness: "codex", MaxParallel: 3, PollInterval: "1m",
		WorktreeRoot: "/tmp/worktrees", Extra: map[string]any{"listen_addr": "127.0.0.1:0"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cfg = %+v, want %+v", got, want)
	}
	if s.cfg.Type != "local" || s.cfg.Journal != "memory" || s.ExecutorName() != "sbx" {
		t.Fatalf("type = %q, journal = %q, executor = %q", s.cfg.Type, s.cfg.Journal, s.ExecutorName())
	}
}

func TestValidateChecksMinIsolationAgainstTheSurfaceExecutor(t *testing.T) {
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{Plugin(), executors.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:      "f",
			Agents:    map[string]core.AgentSpec{"a": {}},
			Executors: map[string]core.ExecutorConfig{"wt": {Type: "worktree"}},
			Surfaces:  map[string]core.SurfaceConfig{"local": {Type: Type, Config: map[string]any{"executor": "wt"}}},
		},
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"n": {Agent: "a", MinIsolation: "microvm"}}},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(core.ValidateAgainstRegistry(cw, reg, "local")...)
	if err == nil || !strings.Contains(err.Error(), `node "n" requires isolation "microvm", but executor "wt" provides "host"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateChecksMinIsolationAgainstDefaultExecutor(t *testing.T) {
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{Plugin(), executors.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:     "f",
			Agents:   map[string]core.AgentSpec{"a": {}},
			Surfaces: map[string]core.SurfaceConfig{"local": {Type: Type}},
		},
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"n": {Agent: "a", MinIsolation: "container"}}},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(core.ValidateAgainstRegistry(cw, reg, "local")...)
	if err == nil || !strings.Contains(err.Error(), `node "n" requires isolation "container", but executor "worktree" provides "host"`) {
		t.Fatalf("err = %v", err)
	}
}
