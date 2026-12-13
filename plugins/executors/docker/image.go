package docker

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// dockerRunner adapts the executor's runner for the tool image builder, which reads stdout only.
func (e *Executor) dockerRunner(ctx context.Context, args ...string) (string, error) {
	res, err := e.run(ctx, args...)
	return res.Stdout, err
}

// baseImage returns cfg.Image, or builds cfg.Dockerfile into a tag of its build context hash so a
// changed Dockerfile never reuses a stale image.
func (e *Executor) baseImage(ctx context.Context) (string, error) {
	if e.cfg.Image != "" {
		return e.cfg.Image, nil
	}
	df, err := filepath.Abs(e.cfg.Dockerfile)
	if err != nil {
		return "", err
	}
	hash, err := common.BuildContextHash(df)
	if err != nil {
		return "", fmt.Errorf("hash dockerfile %s: %w", df, err)
	}
	tag := "factory-" + common.Sanitize(strings.ToLower(e.name)) + ":" + hash
	// one build of a Dockerfile at a time, so two parallel runs of one executor cannot both build it
	e.baseMu.Lock()
	defer e.baseMu.Unlock()
	if e.baseTag == tag {
		return tag, nil
	}
	if _, err := e.run(ctx, "build", "-t", tag, "-f", df, filepath.Dir(df)); err != nil {
		return "", err
	}
	e.baseTag = tag
	return tag, nil
}

// image returns the image to run and whether it carries the environment's tools, so the caller can
// leave the host tools dir unmounted instead of hiding them.
func (e *Executor) image(ctx context.Context, spec runtimekit.WorkspaceSpec) (string, bool, error) {
	base, err := e.baseImage(ctx)
	if err != nil {
		return "", false, err
	}
	toolSpec := common.EnvToolImageSpec(spec, base, e.cfg.Config, e.getenv)
	tag, err := e.tools.Build(ctx, toolSpec)
	if err != nil {
		return "", false, err
	}
	if tag == "" {
		return base, false, nil
	}
	return tag, true, nil
}
