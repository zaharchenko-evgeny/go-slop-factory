// Package executors registers the built-in executors: worktree (host), docker (container)
// docker-sandbox (microVM) and pod (Kubernetes).
package executors

import (
	_ "embed"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/docker"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/pod"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/sandbox"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var (
	//go:embed doc_worktree.md
	docWorktree string
	//go:embed doc_docker.md
	docDocker string
	//go:embed doc_docker_sandbox.md
	docSandbox string
	//go:embed doc_pod.md
	docPod string
)

const configPath = "factory.yaml: executors.<name>"

type plugin struct{}

// Plugin registers the "worktree", "docker", "docker-sandbox" and "pod" executors.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "executors" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(common.Domain())
	r.RegisterDomain(pod.Domain())
	runtimekit.RegisterExecutor(r, worktree.Type, func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		return worktree.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: worktree.Type, ConfigPath: configPath,
		Summary: "host process in git worktrees, no isolation",
		Caps:    runtimekit.CapsMap((&worktree.Executor{}).Caps()),
		Doc:     docWorktree,
	})
	runtimekit.RegisterExecutor(r, docker.Type, func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		return docker.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: docker.Type, ConfigPath: configPath,
		Summary: "Docker container over host worktrees; needs image or dockerfile",
		Caps:    runtimekit.CapsMap((&docker.Executor{}).Caps()),
		Doc:     docDocker,
	})
	runtimekit.RegisterExecutor(r, sandbox.Type, func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		return sandbox.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: sandbox.Type, ConfigPath: configPath,
		Summary: "Docker Sandbox microVM via the sbx CLI, with network allowlists",
		Caps:    runtimekit.CapsMap((&sandbox.Executor{}).Caps()),
		Doc:     docSandbox,
	})
	runtimekit.RegisterExecutor(r, pod.Type, func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		return pod.New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindExecutor, Name: pod.Type, ConfigPath: configPath,
		Summary: "Kubernetes pod per run (or per task), shaped by a plain pod template; checkout inside the pod",
		Caps:    runtimekit.CapsMap((&pod.Executor{}).Caps()),
		Doc:     docPod,
	})
	return nil
}
