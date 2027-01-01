package kubernetes

import (
	"fmt"
	"net"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	defaultNamespace   = "default"
	defaultStorageSize = "1Gi"
	defaultGrace       = 10 * time.Minute
	defaultWebhookPort = 8080
)

var (
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	quantity     = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$`)
)

// Config is the kubernetes-specific keys of a surfaces.<name> block. The runtime keys (executor,
// harness, max_parallel, poll_interval, reconcile_interval, extra) belong to orchestratorkit.Config.
type Config struct {
	Context     string                      `yaml:"context,omitempty"`
	Namespace   string                      `yaml:"namespace,omitempty"`
	Image       string                      `yaml:"image,omitempty"`
	Storage     Storage                     `yaml:"storage,omitempty"`
	GracePeriod string                      `yaml:"grace_period,omitempty"`
	EnvFrom     []string                    `yaml:"env_from,omitempty"`
	Manifests   []string                    `yaml:"manifests,omitempty"`
	Webhooks    Webhooks                    `yaml:"webhooks,omitempty"`
	Resources   *kubekit.ContainerResources `yaml:"resources,omitempty"`

	grace time.Duration
}

// Storage sizes the PVC that holds the state directory.
type Storage struct {
	Size  string `yaml:"size,omitempty"`
	Class string `yaml:"class,omitempty"`
}

// Webhooks exposes the webhook event source of the orchestrator pod.
type Webhooks struct {
	Service bool    `yaml:"service,omitempty"`
	Ingress Ingress `yaml:"ingress,omitempty"`
}

// Ingress routes a host to the webhook Service.
type Ingress struct {
	Host string `yaml:"host,omitempty"`
}

// knownKeys are the keys of a surfaces.<name> block besides type, journal and run_stats: this
// surface's own and the runtime keys of orchestratorkit.Config that apply in a cluster.
var knownKeys = []string{
	"context", "namespace", "image", "storage", "grace_period", "env_from", "manifests", "webhooks", "resources",
	"executor", "harness", "max_parallel", "poll_interval", "reconcile_interval", "extra",
}

// decodeConfig validates the surface block at the boundary: unknown keys, value shapes and defaults.
func decodeConfig(name string, sc core.SurfaceConfig) (Config, orchestratorkit.Config, error) {
	fail := func(format string, args ...any) (Config, orchestratorkit.Config, error) {
		return Config{}, orchestratorkit.Config{}, fmt.Errorf("surface %q: %s", name, fmt.Sprintf(format, args...))
	}
	var c Config
	if err := sc.Decode(&c); err != nil {
		return fail("%v", err)
	}
	for k := range sc.Config {
		if !slices.Contains(knownKeys, k) {
			return fail("unknown key %q (known: %s)", k, strings.Join(knownKeys, ", "))
		}
	}
	var rt orchestratorkit.Config
	rt.SurfaceConfig = sc
	if err := sc.Decode(&rt); err != nil {
		return fail("%v", err)
	}

	if rt.Executor == "" {
		return fail("executor is required: a key in executors, with type pod and an image")
	}
	if err := c.validateFields(); err != nil {
		return fail("%v", err)
	}
	if h := c.Webhooks.Ingress.Host; h != "" {
		if !dnsSubdomain.MatchString(h) || len(h) > 253 {
			return fail("webhooks.ingress.host %q is not a valid host name", h)
		}
		c.Webhooks.Service = true
	}
	if c.Webhooks.Service {
		addr, _ := rt.Extra["listen_addr"].(string)
		if addr == "" {
			rt.Extra = withListenAddr(rt.Extra, "0.0.0.0:"+strconv.Itoa(defaultWebhookPort))
		} else if _, err := webhookPort(addr); err != nil {
			return fail("extra.listen_addr %q: %v", addr, err)
		}
	}
	return c, rt, nil
}

func (c *Config) validateFields() error {
	if c.Namespace == "" {
		c.Namespace = defaultNamespace
	}
	if !dnsLabel.MatchString(c.Namespace) || len(c.Namespace) > 63 {
		return fmt.Errorf("namespace %q is not a valid DNS label", c.Namespace)
	}
	if strings.ContainsAny(c.Image, " \t\n") {
		return fmt.Errorf("invalid image %q", c.Image)
	}
	if strings.ContainsAny(c.Context, " \t\n") {
		return fmt.Errorf("invalid context %q", c.Context)
	}
	if c.Storage.Size == "" {
		c.Storage.Size = defaultStorageSize
	}
	if !quantity.MatchString(c.Storage.Size) {
		return fmt.Errorf("storage.size %q is not a Kubernetes quantity (for example 10Gi)", c.Storage.Size)
	}
	if c.Storage.Class != "" && !dnsSubdomain.MatchString(c.Storage.Class) {
		return fmt.Errorf("storage.class %q is not a valid StorageClass name", c.Storage.Class)
	}
	c.grace = defaultGrace
	if c.GracePeriod != "" {
		d, err := time.ParseDuration(c.GracePeriod)
		if err != nil || d < 0 {
			return fmt.Errorf("invalid grace_period %q", c.GracePeriod)
		}
		c.grace = d
	}
	for _, s := range c.EnvFrom {
		if !dnsSubdomain.MatchString(s) || len(s) > 253 {
			return fmt.Errorf("env_from %q is not a valid Secret name", s)
		}
	}
	for _, m := range c.Manifests {
		if clean := path.Clean(m); m == "" || path.IsAbs(m) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("manifests entry %q must be a directory inside the definition directory", m)
		}
	}
	if err := c.Resources.Validate(); err != nil {
		return fmt.Errorf("resources: %w", err)
	}
	return nil
}

// orchestratorImage is the configured image, else the release image of the pinned engine.
func (s *Surface) orchestratorImage(def core.Definition) (string, error) {
	if s.cfg.Image != "" {
		return s.cfg.Image, nil
	}
	eng, err := runtimekit.EngineOf(def.Factory)
	if err != nil {
		return "", fmt.Errorf("surface %q: engine: %w", s.name, err)
	}
	if img := eng.Image(); img != "" {
		return img, nil
	}
	return "", fmt.Errorf("surface %q: image is required: set image, or engine.version to default to ghcr.io/<owner>/factory:<version>", s.name)
}

func withListenAddr(extra map[string]any, addr string) map[string]any {
	out := map[string]any{}
	for k, v := range extra {
		out[k] = v
	}
	out["listen_addr"] = addr
	return out
}

// webhookPort is the port of the webhook source's listen address.
func webhookPort(addr string) (int, error) {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("invalid port %q", p)
	}
	return n, nil
}
