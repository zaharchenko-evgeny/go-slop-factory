package orchestratorkit

import (
	"context"
	"fmt"
	"runtime"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// runPaths returns the host paths every run carries into its workspace spec: the definition, which
// a container mounts read-only at its host path, and for an executor that mounts it, the linux
// engine binary the container puts first on PATH.
func (d *driver) runPaths(ctx context.Context) (defDir, engineBin string, err error) {
	defDir = d.def.Dir
	m, ok := d.ex.(runtimekit.EngineMountExecutor)
	if !ok || !m.MountsEngineBinary() {
		return defDir, "", nil
	}
	engine, err := runtimekit.EngineOf(d.def.Factory)
	if err != nil {
		return "", "", err
	}
	engineBin, err = runtimekit.EnsureEngineBinary(ctx, engine, runtime.GOOS, runtime.GOARCH, runtimekit.EngineCacheDir())
	if err != nil {
		return "", "", fmt.Errorf("engine binary: %w", err)
	}
	return defDir, engineBin, nil
}
