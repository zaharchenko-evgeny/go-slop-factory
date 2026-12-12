package kubernetes

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Validate adds the pod contract to the runtime's checks. The surface grants the orchestrator
// pod a Role in its own namespace only, and the pod runs with the service account's credentials,
// so the executor must be a pod executor that stays in that namespace and picks no kube context.
func (s *Surface) Validate(def core.Definition) (*core.CompiledWorkflow, error) {
	cw, err := s.Runtime.Validate(def)
	if err != nil {
		return nil, err
	}
	if err := s.checkExecutor(runtimekit.Config(def)); err != nil {
		return nil, err
	}
	if _, err := s.orchestratorImage(def); err != nil {
		return nil, err
	}
	return cw, nil
}

func (s *Surface) checkExecutor(d runtimekit.Declared) error {
	ec, ok := d.Executors[s.rt.Executor]
	if !ok {
		return nil // the runtime's default executor type is pod, with no namespace or context
	}
	return checkPodContract(s.name, s.rt.Executor, s.cfg.Namespace, s.DefaultExecutorType(), ec)
}

func checkPodContract(surface, name, namespace, defaultType string, ec runtimekit.ExecutorConfig) error {
	typ := ec.Type
	if typ == "" {
		typ = defaultType
	}
	if typ != "pod" {
		return fmt.Errorf("surface %q: executor %q has type %q; the kubernetes surface runs agents only through a pod executor", surface, name, typ)
	}
	var c struct {
		Namespace string `yaml:"namespace"`
		Context   string `yaml:"context"`
	}
	if err := ec.Decode(&c); err != nil {
		return fmt.Errorf("surface %q: executor %q: %w", surface, name, err)
	}
	if c.Namespace != "" && c.Namespace != namespace {
		return fmt.Errorf("surface %q: executor %q namespace %q differs from the surface namespace %q; the orchestrator's Role covers only %q, so leave the executor namespace empty", surface, name, c.Namespace, namespace, namespace)
	}
	if c.Context != "" {
		return fmt.Errorf("surface %q: executor %q sets context %q; inside the cluster kubectl uses the service account, so remove it", surface, name, c.Context)
	}
	return nil
}
