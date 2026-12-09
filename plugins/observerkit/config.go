package observerkit

import (
	"fmt"
	"maps"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Section is the factory.yaml key this kit owns.
const Section = "observers"

// Spec configures one optional telemetry observer:
// `observers: [otel, jsonl]` or `observers: [{name: otel, adapter: otel, enabled: true, endpoint: ...}]`.
// Enabled defaults to true when omitted.
type Spec struct {
	Name    string         `yaml:"name" json:"name"`
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Enabled *bool          `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Config  map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// EffectiveAdapter returns Adapter when set, else Name.
func (o Spec) EffectiveAdapter() string {
	if o.Adapter != "" {
		return o.Adapter
	}
	return o.Name
}

// IsEnabled reports whether the observer is enabled (true when omitted).
func (o Spec) IsEnabled() bool {
	return o.Enabled == nil || *o.Enabled
}

// UnmarshalYAML accepts the shorthand string and the mapping form.
func (o *Spec) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*o = Spec{Name: n.Value}
		return nil
	}
	var m map[string]any
	if err := n.Decode(&m); err != nil {
		return fmt.Errorf("observer: want a name or a mapping with a name: %w", err)
	}
	name, _ := m["name"].(string)
	if name == "" {
		return fmt.Errorf("line %d: observer needs a name", n.Line)
	}
	adapter, _ := m["adapter"].(string)
	var enabled *bool
	if raw, ok := m["enabled"]; ok {
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("line %d: observer %q enabled must be a boolean", n.Line, name)
		}
		enabled = &b
	}
	delete(m, "name")
	delete(m, "adapter")
	delete(m, "enabled")
	*o = Spec{Name: name, Adapter: adapter, Enabled: enabled, Config: m}
	return nil
}

// MarshalYAML writes the mapping form, so a Spec stored in FactoryConfig.Config decodes back unchanged.
func (o Spec) MarshalYAML() (any, error) {
	m := maps.Clone(o.Config)
	if m == nil {
		m = map[string]any{}
	}
	m["name"] = o.Name
	if o.Adapter != "" {
		m["adapter"] = o.Adapter
	}
	if o.Enabled != nil {
		m["enabled"] = *o.Enabled
	}
	return m, nil
}

// Observers decodes the observers section of fc.
func Observers(fc core.FactoryConfig) ([]Spec, error) {
	var specs []Spec
	_, err := fc.Section(Section, &specs)
	return specs, err
}
