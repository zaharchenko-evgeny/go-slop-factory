// Package executors registers the built-in executors: worktree (host), docker (container)
// and docker-sandbox (microVM).
package executors

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/docker"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/sandbox"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
)

type plugin struct{}

// Plugin registers the "worktree", "docker" and "docker-sandbox" executors.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "executors" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterExecutor(worktree.Type, func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		return worktree.New(name, cfg)
	})
	r.RegisterExecutor(docker.Type, func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		return docker.New(name, cfg)
	})
	r.RegisterExecutor(sandbox.Type, func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		return sandbox.New(name, cfg)
	})
	return nil
}
