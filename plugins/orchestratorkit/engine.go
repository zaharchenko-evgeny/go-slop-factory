package orchestratorkit

import (
	"context"
	"fmt"
	"runtime"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// prepare fills the host paths every run carries into its workspace spec, then prepares the
// workspace: the definition, which a container mounts read-only at its host path, and for an
// executor that mounts it, the linux engine binary the container puts first on PATH.
// resolveRun resolves the run's inputs once, before anything is prepared: the trusted definition,
// the environment, agent, role, harness, tools and declared skills. A resume reuses the inputs its
// run started with instead of rereading the working tree.
func (d *driver) resolveRun(ctx context.Context, meta runtimekit.RunMeta, recovery *runtimekit.RunRecovery) (runtimekit.Resolved, error) {
	if recovery != nil && recovery.Resolved != nil {
		return recovery.Resolved.WithDefinitionDir(d.def.Dir), nil
	}
	return runtimekit.Resolve(ctx, d.def, d.s.reg, runtimekit.ResolveInput{
		Environment: meta.Environment, Node: meta.Node, Harness: d.s.cfg.Harness,
		Executor: d.exName, WorkspaceRoot: d.wm.RunRoot(d.def.Factory.Name, meta.RunID),
	})
}

func (d *driver) prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	spec.DefinitionDir = d.def.Dir
	if spec.Resolved != nil {
		spec.DefinitionDir = spec.Resolved.DefinitionDir
	}
	if m, ok := d.ex.(runtimekit.EngineMountExecutor); ok && m.MountsEngineBinary() {
		engine, err := runtimekit.EngineOf(d.def.Factory)
		if err != nil {
			return runtimekit.Workspace{}, fmt.Errorf("%w: engine: %w", errInfraLaunch, err)
		}
		if spec.EngineBinary, err = runtimekit.EnsureEngineBinary(ctx, engine, runtime.GOOS, runtime.GOARCH, runtimekit.EngineCacheDir()); err != nil {
			return runtimekit.Workspace{}, fmt.Errorf("%w: engine binary: %w", errInfraLaunch, err)
		}
	}
	ws, err := d.ex.Prepare(ctx, spec)
	if err != nil {
		return ws, fmt.Errorf("%w: prepare workspace: %w", errInfraLaunch, err)
	}
	return ws, nil
}
