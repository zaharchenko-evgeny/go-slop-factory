// Package executors registers the built-in executors: worktree (host), docker (container)
// and docker-sandbox (microVM).
package executors

import (
	_ "embed"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/docker"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/sandbox"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
)

var (
	//go:embed doc_worktree.md
	docWorktree string
	//go:embed doc_docker.md
	docDocker string
	//go:embed doc_docker_sandbox.md
	docSandbox string
)

const configPath = "factory.yaml: executors.<name>"

type plugin struct{}

// Plugin registers the "worktree", "docker" and "docker-sandbox" executors.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "executors" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterExecutor(worktree.Type, func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		return worktree.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: worktree.Type, ConfigPath: configPath,
		Summary: "host process in git worktrees, no isolation",
		Caps:    map[string]any{"isolation": "host", "network_policy": false, "read_only_mount": false},
		Doc:     docWorktree,
	})
	r.RegisterExecutor(docker.Type, func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		return docker.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: docker.Type, ConfigPath: configPath,
		Summary: "Docker container over host worktrees; needs image or dockerfile",
		Caps:    map[string]any{"isolation": "container", "network_policy": true, "read_only_mount": true},
		Doc:     docDocker,
	})
	r.RegisterExecutor(sandbox.Type, func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		return sandbox.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: sandbox.Type, ConfigPath: configPath,
		Summary: "Docker Sandbox microVM via the sbx CLI, with network allowlists",
		Caps:    map[string]any{"isolation": "microvm", "network_policy": true, "read_only_mount": true},
		Doc:     docSandbox,
	})
	return nil
}
