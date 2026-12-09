package runtimekit

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Registry slots for the agent runtime providers.
const (
	ExecutorSlot = "executor"
	AgentSlot    = "agent"
)

// RegisterExecutor registers an ExecutorFactory under the executors.<name>.type value kind.
func RegisterExecutor(r *core.Registry, kind string, fn ExecutorFactory) {
	core.ProvideSlot(r, ExecutorSlot, kind, fn)
}

// RegisterAgent registers a harness adapter under its Name.
func RegisterAgent(r *core.Registry, a Agent) {
	if a == nil {
		core.ProvideSlot(r, AgentSlot, "", a)
		return
	}
	core.ProvideSlot(r, AgentSlot, a.Name(), a)
}

// NewExecutor builds the executor of cfg.Type, named name.
func NewExecutor(r *core.Registry, name string, cfg core.ExecutorConfig) (Executor, error) {
	fn, ok := core.LookupSlot[ExecutorFactory](r, ExecutorSlot, cfg.Type)
	if !ok {
		return nil, fmt.Errorf("unknown executor type %q (registered: %v)", cfg.Type, core.ListSlot(r, ExecutorSlot))
	}
	return fn(name, cfg)
}

// HasExecutor reports whether an executor type is registered.
func HasExecutor(r *core.Registry, kind string) bool {
	_, ok := core.LookupSlot[ExecutorFactory](r, ExecutorSlot, kind)
	return ok
}

// LookupAgent returns the harness adapter registered under name.
func LookupAgent(r *core.Registry, name string) (Agent, bool) {
	return core.LookupSlot[Agent](r, AgentSlot, name)
}

// ListExecutors returns the sorted names of the registered executor types.
func ListExecutors(r *core.Registry) []string { return core.ListSlot(r, ExecutorSlot) }

// ListAgents returns the sorted names of the registered harness adapters.
func ListAgents(r *core.Registry) []string { return core.ListSlot(r, AgentSlot) }
