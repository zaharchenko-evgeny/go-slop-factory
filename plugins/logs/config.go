package logs

import (
	"fmt"
	"maps"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Section is the factory.yaml key this kit owns.
const Section = "logs"

// Sink binds one log sink: `logs: [air, jsonl]` or `logs: [{name: jsonl, path: /tmp/run.jsonl}]`.
// Name picks the registered effect handler; every other key of the mapping form is its Config.
type Sink struct {
	Name   string         `yaml:"name" json:"name"`
	Config map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// UnmarshalYAML accepts the shorthand string and the mapping form.
func (s *Sink) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*s = Sink{Name: n.Value}
		return nil
	}
	var m map[string]any
	if err := n.Decode(&m); err != nil {
		return fmt.Errorf("log sink: want a name or a mapping with a name: %w", err)
	}
	name, _ := m["name"].(string)
	if name == "" {
		return fmt.Errorf("line %d: log sink needs a name", n.Line)
	}
	delete(m, "name")
	*s = Sink{Name: name, Config: m}
	return nil
}

// MarshalYAML writes the mapping form, so a Sink stored in FactoryConfig.Config decodes back unchanged.
func (s Sink) MarshalYAML() (any, error) {
	m := maps.Clone(s.Config)
	if m == nil {
		m = map[string]any{}
	}
	m["name"] = s.Name
	return m, nil
}

// Sinks decodes the logs section of fc.
func Sinks(fc core.FactoryConfig) ([]Sink, error) {
	var sinks []Sink
	_, err := fc.Section(Section, &sinks)
	return sinks, err
}
