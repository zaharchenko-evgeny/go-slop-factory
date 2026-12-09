package notifications

import (
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Section is the factory.yaml key this kit owns.
const Section = "notifications"

// Config is the factory.yaml `notifications` section: the channel bindings (e.g. slack, webhook)
// and the one that ask and notify use when none is named.
type Config struct {
	DefaultChannel string                    `yaml:"default_channel,omitempty" json:"default_channel,omitempty"`
	Channels       map[string]map[string]any `yaml:"channels,omitempty" json:"channels,omitempty"`
}

// Of decodes the notifications section of fc. It returns nil when the section is absent.
func Of(fc core.FactoryConfig) (*Config, error) {
	var c Config
	if ok, err := fc.Section(Section, &c); !ok || err != nil {
		return nil, err
	}
	return &c, nil
}

// AdapterOf returns the channel adapter a binding selects: its `type`, else its own name.
func AdapterOf(name string, binding map[string]any) string {
	if t, ok := binding["type"].(string); ok && t != "" {
		return t
	}
	return name
}

// Channel returns the binding of the named channel. It is safe on a nil Config.
func (c *Config) Channel(name string) map[string]any {
	if c == nil {
		return nil
	}
	return c.Channels[name]
}

// ChannelNames returns the configured channel names in order. It is safe on a nil Config.
func (c *Config) ChannelNames() []string {
	if c == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(c.Channels))
}
