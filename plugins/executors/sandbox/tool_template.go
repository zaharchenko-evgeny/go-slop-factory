package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// ensureBaseTemplate returns the template a sandbox starts from, its pull policy and whether the
// template carries the environment's tools. cfg.Template wins over cfg.Dockerfile; a Dockerfile is
// built into a tag of its build context hash, and the tool image is layered on top of that base,
// saved with `docker image save` and loaded with `sbx template load`.
func (e *Executor) ensureBaseTemplate(ctx context.Context, spec runtimekit.WorkspaceSpec) (tmpl, pull string, tools bool, err error) {
	if e.cfg.Template == "" && e.cfg.Dockerfile == "" {
		// no base image to layer the tools onto, so the run-time preflight installs them
		return "", e.cfg.Pull, false, nil
	}
	fromDockerfile := e.cfg.Template == ""
	e.baseMu.Lock()
	defer e.baseMu.Unlock()

	base, pull := e.cfg.Template, e.cfg.Pull
	if fromDockerfile {
		if base, err = e.dockerfileTag(); err != nil {
			return "", "", false, err
		}
		if pull == "" {
			pull = "never"
		}
	}
	if common.TeamSetupPath(spec.DefinitionDir) != "" {
		if !fromDockerfile {
			return base, pull, false, nil
		}
		if e.templateLoaded(ctx, base) {
			return base, "never", false, nil
		}
		if !e.tools.Has(ctx, base) {
			if err := e.buildBase(ctx, base); err != nil {
				return "", "", false, err
			}
		}
		tmpl, err = e.publishTemplate(ctx, base)
		return tmpl, "never", false, err
	}
	toolSpec := common.EnvToolImageSpec(spec, base, e.cfg.Config, e.getenv)
	tag := common.ToolImageTag(toolSpec)
	if tag == "" {
		if !fromDockerfile {
			return base, pull, false, nil
		}
		// the Dockerfile's own image is the template when no tool is baked into it
		tag = base
	}
	if e.templateLoaded(ctx, tag) {
		return tag, "never", tag != base, nil
	}
	if fromDockerfile && !e.tools.Has(ctx, tag) {
		if err := e.buildBase(ctx, base); err != nil {
			return "", "", false, err
		}
	}
	if tag != base {
		if tag, err = e.tools.Build(ctx, toolSpec); err != nil {
			return "", "", false, err
		}
	}
	tmpl, err = e.publishTemplate(ctx, tag)
	return tmpl, "never", tag != base, err
}

// dockerfileTag is the content-addressed tag a cfg.Dockerfile image is built into.
func (e *Executor) dockerfileTag() (string, error) {
	df, err := filepath.Abs(e.cfg.Dockerfile)
	if err != nil {
		return "", err
	}
	hash12, err := common.BuildContextHash(df)
	if err != nil {
		return "", fmt.Errorf("hash sandbox dockerfile %s: %w", df, err)
	}
	return "factory-" + common.Sanitize(strings.ToLower(e.name)) + ":" + hash12, nil
}

// buildBase builds cfg.Dockerfile into tag once per tag and process.
func (e *Executor) buildBase(ctx context.Context, tag string) error {
	e.mu.Lock()
	built := e.baseTag
	e.mu.Unlock()
	if built == tag {
		return nil
	}
	df, err := filepath.Abs(e.cfg.Dockerfile)
	if err != nil {
		return err
	}
	if _, err := e.docker(ctx, "build", "-t", tag, "-f", df, filepath.Dir(df)); err != nil {
		return fmt.Errorf("build sandbox dockerfile %s: %w", df, err)
	}
	e.mu.Lock()
	e.baseTag = tag
	e.mu.Unlock()
	return nil
}

// templateLoaded reports whether tag is already an sbx template, so the sandbox skips building it.
func (e *Executor) templateLoaded(ctx context.Context, tag string) bool {
	repo, hash, _ := strings.Cut(tag, ":")
	e.mu.Lock()
	built := e.builtTag
	e.mu.Unlock()
	if built == tag {
		return true
	}
	templates, ok := e.listTemplates(ctx)
	if !ok {
		return false
	}
	for _, t := range templates {
		if repoMatches(t.Repository, repo) && t.Tag == hash {
			e.mu.Lock()
			e.builtTag = tag
			e.mu.Unlock()
			return true
		}
	}
	return false
}

// publishTemplate saves a docker image tag and loads it into sbx as a template.
func (e *Executor) publishTemplate(ctx context.Context, tag string) (string, error) {
	repo, hash, _ := strings.Cut(tag, ":")
	tmp, err := os.CreateTemp("", "factory-sbx-template-*.tar")
	if err != nil {
		return "", fmt.Errorf("create template tar: %w", err)
	}
	tarPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tarPath)
	if _, err := e.docker(ctx, "image", "save", "-o", tarPath, tag); err != nil {
		return "", fmt.Errorf("save sandbox image %s: %w", tag, err)
	}
	if _, err := e.sbx(ctx, "template", "load", tarPath); err != nil {
		return "", fmt.Errorf("load sandbox template %s: %w", tag, err)
	}
	e.mu.Lock()
	e.builtTag = tag
	e.mu.Unlock()
	e.pruneOldTemplates(ctx, repo, hash)
	return tag, nil
}
