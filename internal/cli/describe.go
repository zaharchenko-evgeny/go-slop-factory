package cli

import (
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type cliInputSpec struct {
	Var   string `json:"var"`
	Field string `json:"field"`
	Flag  string `json:"flag"`
}

type cliOutcomeDescription struct {
	Name       string                   `json:"name"`
	If         string                   `json:"if,omitempty"`
	Else       string                   `json:"else,omitempty"`
	Inputs     []cliInputSpec           `json:"inputs,omitempty"`
	Effects    []core.EffectDescription `json:"effects,omitempty"`
	ExampleCmd string                   `json:"example_cmd"`
}

type cliNodeDescription struct {
	Node         string                  `json:"node"`
	Agent        string                  `json:"agent"`
	Output       core.OutputMode         `json:"output,omitempty"`
	When         string                  `json:"when,omitempty"`
	Environments []string                `json:"environments,omitempty"`
	Settings     map[string]any          `json:"settings,omitempty"`
	Outcomes     []cliOutcomeDescription `json:"outcomes"`
}

func formatNodeDescription(desc core.NodeDescription) cliNodeDescription {
	outcomes := make([]cliOutcomeDescription, 0, len(desc.Outcomes))
	for _, o := range desc.Outcomes {
		inputs := make([]cliInputSpec, 0, len(o.Inputs))
		parts := []string{"factory", "outcome", o.Name}
		for _, in := range o.Inputs {
			fl := "--" + strings.ReplaceAll(in.Field, "_", "-")
			inputs = append(inputs, cliInputSpec{
				Var:   in.Var,
				Field: in.Field,
				Flag:  fl,
			})
			parts = append(parts, fmt.Sprintf("%s <%s>", fl, in.Field))
		}
		outcomes = append(outcomes, cliOutcomeDescription{
			Name:       o.Name,
			If:         o.If,
			Else:       o.Else,
			Inputs:     inputs,
			Effects:    o.Effects,
			ExampleCmd: strings.Join(parts, " "),
		})
	}
	return cliNodeDescription{
		Node:         desc.Node,
		Agent:        desc.Agent,
		Output:       desc.Output,
		When:         desc.When,
		Environments: desc.Environments,
		Settings:     desc.Settings,
		Outcomes:     outcomes,
	}
}
