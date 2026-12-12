package pod

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	defaultContainer = "agent"
	defaultReadySec  = 300
)

// Config is the pod executor's executors.<name> block.
type Config struct {
	common.Config   `yaml:",inline"`
	Namespace       string `yaml:"namespace,omitempty"`
	Context         string `yaml:"context,omitempty"`
	Image           string `yaml:"image,omitempty"`
	PodTemplate     string `yaml:"pod_template,omitempty"`
	Container       string `yaml:"container,omitempty"`
	Isolation       string `yaml:"isolation,omitempty"`
	FactoryImage    string `yaml:"factory_image,omitempty"`
	ReadyTimeoutSec int    `yaml:"ready_timeout,omitempty"`
	NetworkEnforced bool   `yaml:"network_enforced,omitempty"`
}

// normalize fills defaults and refuses what this executor cannot honour.
func (c *Config) normalize() error {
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
	if err := c.checkNetwork(c.Network); err != nil {
		return err
	}
	switch c.Isolation {
	case "":
		c.Isolation = "container"
	case "container", "microvm":
	default:
		return fmt.Errorf("invalid isolation %q (want container or microvm)", c.Isolation)
	}
	if c.Container == "" {
		c.Container = defaultContainer
	}
	if c.ReadyTimeoutSec < 0 {
		return fmt.Errorf("ready_timeout %d must not be negative", c.ReadyTimeoutSec)
	}
	if c.ReadyTimeoutSec == 0 {
		c.ReadyTimeoutSec = defaultReadySec
	}
	return nil
}

// New builds a pod executor from its executors.<name> block, reading pod_template from disk.
func New(name string, cfg runtimekit.ExecutorConfig) (*Executor, error) {
	var c Config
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
