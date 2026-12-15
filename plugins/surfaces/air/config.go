package air

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// Config is the Air surface's surfaces.<name> block.
type Config struct {
	core.SurfaceConfig `yaml:"-"`
	ProjectID          string `yaml:"project_id,omitempty"`
	ReconcileCron      string `yaml:"reconcile_cron,omitempty"`
	ReconcileEnv       string `yaml:"reconcile_env,omitempty"`
	// Heartbeat is a cron that starts every node listing schedule.tick in on: without a schedule: of
	// its own: one Air session per node per tick. Without it such a node cannot deploy on Air.
	Heartbeat        string                    `yaml:"heartbeat,omitempty"`
	HumanAutomations bool                      `yaml:"human_automations,omitempty"`
	OutboundWebhooks []any                     `yaml:"outbound_webhooks,omitempty"`
	Environments     map[string]map[string]any `yaml:"environments,omitempty"`
	Bots             map[string]map[string]any `yaml:"bots,omitempty"`
	Extra            map[string]any            `yaml:"extra,omitempty"`
}
