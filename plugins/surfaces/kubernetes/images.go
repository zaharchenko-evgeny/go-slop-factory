package kubernetes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// toolImage is one environment's image that `factory deploy` publishes for the executor.
type toolImage struct {
	env      string
	spec     common.ToolImageSpec
	ref      string
	deployed bool // the deployed definition ConfigMap already names ref: nothing to build or push
}

// toolImages lists the tool images of def's environments, sorted by environment. Plan and Apply
// both call it, so deploy never pushes an image the plan did not list.
func (s *Surface) toolImages(ctx context.Context, def core.Definition) ([]toolImage, error) {
	ec, ok := runtimekit.Config(def).Executors[s.rt.Executor]
	if !ok {
		return nil, fmt.Errorf("surface %q: unknown executor %q", s.name, s.rt.Executor)
	}
	var c kubekit.PodConfig
	if err := ec.Decode(&c); err != nil {
		return nil, fmt.Errorf("surface %q: executor %q: %w", s.name, s.rt.Executor, err)
	}
	if err := c.NormalizeRegistry(); err != nil {
		return nil, fmt.Errorf("surface %q: executor %q: %w", s.name, s.rt.Executor, err)
	}
	var out []toolImage
	for _, env := range slices.Sorted(maps.Keys(def.Factory.Environments)) {
		if spec, ref, ok := c.ToolImage(def, env, s.getenv); ok {
			out = append(out, toolImage{env: env, spec: spec, ref: ref})
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	deployed, err := s.deployedImages(ctx, def)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].deployed = deployed[out[i].env] == out[i].ref
	}
	return out, nil
}

// deployedImages reads the environment-to-image map of the deployed definition ConfigMap.
func (s *Surface) deployedImages(ctx context.Context, def core.Definition) (map[string]string, error) {
	res, err := s.kubectl(ctx, nil, "get", "configmap", kubekit.DefinitionName(def.Factory.Name), "-o", "json")
	if kubekit.IsNotFound(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read deployed tool images: %w", err)
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &cm); err != nil {
		return nil, fmt.Errorf("read deployed tool images: %w", err)
	}
	return kubekit.DecodeImages(cm.Data[kubekit.ImagesKey])
}

// imageMap is the environment-to-image map of imgs.
func imageMap(imgs []toolImage) map[string]string {
	out := map[string]string{}
	for _, img := range imgs {
		out[img.env] = img.ref
	}
	return out
}

// publishImages builds and pushes every image the cluster does not name yet.
func (s *Surface) publishImages(ctx context.Context, def core.Definition, imgs []toolImage) error {
	var builder *common.ToolImageBuilder
	var engine string
	for _, img := range imgs {
		if img.deployed {
			continue
		}
		if builder == nil {
			eng, err := runtimekit.EngineOf(def.Factory)
			if err != nil {
				return fmt.Errorf("surface %q: engine: %w", s.name, err)
			}
			if engine, err = runtimekit.EnsureEngineBinary(ctx, eng, runtime.GOOS, runtime.GOARCH, runtimekit.EngineCacheDir()); err != nil {
				return fmt.Errorf("surface %q: engine binary for tool images: %w", s.name, err)
			}
			builder = common.NewToolImageBuilder(s.docker)
		}
		img.spec.Engine = engine
		tag, err := builder.Build(ctx, img.spec)
		if err != nil {
			return fmt.Errorf("environment %q: %w", img.env, err)
		}
		if _, err := s.docker(ctx, "tag", tag, img.ref); err != nil {
			return fmt.Errorf("environment %q: tag %s: %w", img.env, img.ref, err)
		}
		if _, err := s.docker(ctx, "push", img.ref); err != nil {
			return fmt.Errorf("environment %q: push %s: %w", img.env, img.ref, err)
		}
	}
	return nil
}

// dockerCLI runs the docker CLI for the tool image builder, which reads stdout only.
func dockerCLI(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
