// Package kubernetes is the surface that runs the factory in a Kubernetes cluster. The
// orchestrator is a one-replica StatefulSet that runs the orchestratorkit loop with its state on a
// PVC and spawns agent runs as pods through the pod executor. deploy, start, stop and status are
// kubectl calls from anywhere; the loop itself only runs inside its own pod.
package kubernetes

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// Type is the surface type name in factory.yaml.
const Type = "kubernetes"

//go:embed doc.md
var doc string

type plugin struct{}

// Plugin registers the "kubernetes" surface.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "surface-kubernetes" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, cfg core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		return New(name, cfg, reg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindSurface, Name: Type, ConfigPath: "factory.yaml: surfaces.<name>",
		Summary: "runs the factory in a Kubernetes cluster: one-pod StatefulSet orchestrator, agent runs as pods", Doc: doc,
	})
	return nil
}

// Surface is the kubernetes surface: the orchestrator runtime, hosted in a StatefulSet pod whose
// state directory is a PVC.
type Surface struct {
	*orchestratorkit.Runtime
	name   string
	cfg    Config
	rt     orchestratorkit.Config
	reg    *core.Registry
	kube   Runner
	getenv func(string) string
}

var (
	_ runtimekit.ExecutorSurface = (*Surface)(nil)
	_ runtimekit.TaskWorkSurface = (*Surface)(nil)
)

// New builds a kubernetes surface bound to the registry that supplies trackers, VCS, executors and agents.
func New(name string, sc core.SurfaceConfig, reg *core.Registry) (*Surface, error) {
	return NewWithRunner(name, sc, reg, DefaultRunner, os.Getenv)
}

// NewWithRunner builds the surface with a custom kubectl runner and environment, for tests.
func NewWithRunner(name string, sc core.SurfaceConfig, reg *core.Registry, kube Runner, getenv func(string) string) (*Surface, error) {
	if reg == nil {
		return nil, errors.New("kubernetes surface needs a registry")
	}
	cfg, rt, err := decodeConfig(name, sc)
	if err != nil {
		return nil, err
	}
	run, err := orchestratorkit.New(orchestratorkit.Options{
		Name: name, Config: rt, Registry: reg,
		StateDir: stateDir, DefaultExecutorType: "pod",
	})
	if err != nil {
		return nil, err
	}
	return &Surface{Runtime: run, name: name, cfg: cfg, rt: rt, reg: reg, kube: kube, getenv: getenv}, nil
}

func (s *Surface) Name() string { return s.name }

// stateDir is the factory's state directory inside the orchestrator pod.
func stateDir(factory string) (*statekit.StateDir, error) {
	if err := validFactoryName(factory); err != nil {
		return nil, err
	}
	return statekit.NewStateDirAt(filepath.Join(StateBase, factory), factory), nil
}

// inOwnPod reports whether this process is the orchestrator pod of def's factory. The downward API
// sets POD_NAME and POD_NAMESPACE there; nothing else does.
func (s *Surface) inOwnPod(def core.Definition) bool {
	return s.getenv("POD_NAME") == PodName(def.Factory.Name) && s.getenv("POD_NAMESPACE") == s.cfg.Namespace
}

// errNotHere refuses a kit method that would open the journal or workspaces in this machine's own
// state dir. The CLI forwards every command that reaches these (Forward), so this guards a caller
// that skipped it.
func (s *Surface) errNotHere(what string) error {
	return fmt.Errorf("surface %q: %s needs the journal in the orchestrator pod, not this machine; run it through the factory CLI, which forwards it there", s.name, what)
}

// Submit applies one event next to the journal, in the orchestrator pod.
func (s *Surface) Submit(ctx context.Context, def core.Definition, d core.Delivery) (core.SubmitResult, error) {
	if !s.inOwnPod(def) {
		return core.SubmitResult{}, s.errNotHere("submit")
	}
	return s.Runtime.Submit(ctx, def, d)
}

// RunTask drives one task next to the journal, in the orchestrator pod.
func (s *Surface) RunTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts core.RunOpts) (*core.TickResult, error) {
	if !s.inOwnPod(def) {
		return nil, s.errNotHere("run")
	}
	return s.Runtime.RunTask(ctx, def, ref, opts)
}

// Halt writes the kill switch into the state directory, in the orchestrator pod.
func (s *Surface) Halt(ctx context.Context, def core.Definition, st core.HaltState) (core.HaltState, error) {
	if !s.inOwnPod(def) {
		return core.HaltState{}, s.errNotHere("halt")
	}
	return s.Runtime.Halt(ctx, def, st)
}

// Resume clears the kill switch, in the orchestrator pod.
func (s *Surface) Resume(ctx context.Context, def core.Definition) error {
	if !s.inOwnPod(def) {
		return s.errNotHere("resume")
	}
	return s.Runtime.Resume(ctx, def)
}

// FollowupTask runs an agent turn through the pod executor and the journal, in the orchestrator pod.
func (s *Surface) FollowupTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts runtimekit.FollowupOpts) (runtimekit.FollowupResult, error) {
	if !s.inOwnPod(def) {
		return runtimekit.FollowupResult{}, s.errNotHere("followup")
	}
	return s.Runtime.FollowupTask(ctx, def, ref, opts)
}

// ExecTask runs a command in the task's pod workspace, from the orchestrator pod.
func (s *Surface) ExecTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts runtimekit.ExecOpts) (runtimekit.ExecResult, error) {
	if !s.inOwnPod(def) {
		return runtimekit.ExecResult{}, s.errNotHere("exec")
	}
	return s.Runtime.ExecTask(ctx, def, ref, opts)
}

// ReadHalt reads the kill switch; outside the pod there is none to read, and status reports the
// pod's own view.
func (s *Surface) ReadHalt(ctx context.Context, def core.Definition) (core.HaltState, error) {
	if !s.inOwnPod(def) {
		return core.HaltState{}, nil
	}
	return s.Runtime.ReadHalt(ctx, def)
}

func stageNames(cw *core.CompiledWorkflow) []string {
	names := make([]string, 0, len(cw.Stages))
	for n := range cw.Stages {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ensureStages creates the stage labels on every tracker. It runs in the pod, where tracker paths
// and tokens are the ones the loop uses.
func (s *Surface) ensureStages(ctx context.Context, cw *core.CompiledWorkflow) error {
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return err
	}
	defer eng.Close()
	for _, n := range eng.TrackerNames() {
		tr, _ := eng.Tracker(n)
		if err := tr.EnsureStages(ctx, stageNames(cw)); err != nil {
			return fmt.Errorf("ensure stages on tracker %q: %w", n, err)
		}
	}
	return nil
}

// kubeScope is the kubectl context and namespace flags, with a leading space, for messages.
func (s *Surface) kubeScope() string {
	return " " + strings.Join(s.scope(), " ")
}
