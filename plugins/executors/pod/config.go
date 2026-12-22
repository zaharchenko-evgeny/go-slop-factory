package pod

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	defaultContainer  = "agent"
	defaultQueueSec   = 3600
	defaultEvictAfter = 30
)

// normalize fills defaults and refuses what this executor cannot honour.
func normalize(c *kubekit.PodConfig) error {
	switch c.Checkout {
	case "":
		c.Checkout = "container"
	case "container":
	case "host":
		return fmt.Errorf("checkout: host is not supported: the cluster cannot mount host worktrees")
	}
	if err := c.ValidateCheckout(); err != nil {
		return err
	}
	if err := checkNetwork(*c, c.Network); err != nil {
		return err
	}
	switch c.Isolation {
	case "":
		c.Isolation = "container"
	case "container", "microvm":
	default:
		return fmt.Errorf("invalid isolation %q (want container or microvm)", c.Isolation)
	}
	if err := c.NormalizeRegistry(); err != nil {
		return err
	}
	if c.Container == "" {
		c.Container = defaultContainer
	}
	if c.QueueTimeoutSec < 0 {
		return fmt.Errorf("queue_timeout %d must not be negative", c.QueueTimeoutSec)
	}
	if c.QueueTimeoutSec == 0 {
		c.QueueTimeoutSec = defaultQueueSec
	}
	if c.EvictAfterSec < 0 {
		return fmt.Errorf("evict_after %d must not be negative", c.EvictAfterSec)
	}
	if c.EvictAfterSec == 0 {
		c.EvictAfterSec = defaultEvictAfter
	}
	if err := c.Resources.Validate(); err != nil {
		return fmt.Errorf("resources: %w", err)
	}
	return nil
}

// queueTimeout bounds how long Start waits for capacity: a rejected create, or a pod without a node.
func queueTimeout(c kubekit.PodConfig) time.Duration {
	return time.Duration(c.QueueTimeoutSec) * time.Second
}

// evictAfter is how long Start waits before it evicts idle task pods to make room.
func evictAfter(c kubekit.PodConfig) time.Duration {
	return time.Duration(c.EvictAfterSec) * time.Second
}

// New builds a pod executor from its executors.<name> block, reading pod_template from disk.
func New(name string, cfg runtimekit.ExecutorConfig) (*Executor, error) {
	var c kubekit.PodConfig
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	var raw []byte
	if c.PodTemplate != "" {
		var err error
		if raw, err = readTemplate(resolvePath(cfg.BaseDir, c.PodTemplate)); err != nil {
			return nil, fmt.Errorf("executor %q: %w", name, err)
		}
	}
	if c.FactoryImage == "" {
		c.FactoryImage = os.Getenv("FACTORY_IMAGE") // set in the orchestrator pod: agent pods get the matching binary
	}
	e, err := NewWithRunner(name, c, raw, kubekit.DefaultRunner)
	if e != nil {
		e.baseDir = cfg.BaseDir
	}
	return e, err
}

func resolvePath(base, p string) string {
	if !filepath.IsAbs(p) && base != "" {
		return filepath.Join(base, p)
	}
	return p
}

func readTemplate(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read pod_template: %w", err)
	}
	return raw, nil
}
