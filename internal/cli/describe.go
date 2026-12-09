package cli

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// cmdDescribe prints a node's declared outcomes, effects, guards, and required CLI flags.
func (a *App) cmdDescribe(dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("describe", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	nodeName := fs.String("node", os.Getenv("FACTORY_NODE"), "workflow node name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	target := *nodeName
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	if target == "" {
		names := make([]string, 0, len(def.Workflow.Nodes))
		for k := range def.Workflow.Nodes {
			names = append(names, k)
		}
		sort.Strings(names)
		if jsonOut {
			return writeJSON(a.Stdout, map[string]any{"nodes": names})
		}
		fmt.Fprintf(a.Stdout, "nodes: %s\n", strings.Join(names, ", "))
		return nil
	}
	desc, err := core.DescribeNode(cw, target)
	if err != nil {
		return err
	}
	cliDesc := formatNodeDescription(cw, desc)
	if jsonOut {
		return writeJSON(a.Stdout, cliDesc)
	}
	fmt.Fprintf(a.Stdout, "node=%s agent=%s output=%s envs=%s\n",
		cliDesc.Node, cliDesc.Agent, cliDesc.Output, strings.Join(cliDesc.Environments, ","))
	if cliDesc.When != "" {
		fmt.Fprintf(a.Stdout, "when: %s\n", cliDesc.When)
	}
	fmt.Fprintln(a.Stdout, "outcomes:")
	for _, o := range cliDesc.Outcomes {
		guard := ""
		if o.If != "" {
			guard = fmt.Sprintf(" (if: %s", o.If)
			if o.Else != "" {
				guard += ", else: " + o.Else
			}
			guard += ")"
		}
		fmt.Fprintf(a.Stdout, "  %s%s\n", o.Name, guard)
		for _, ef := range o.Effects {
			tgt := ""
			if ef.Target != "" {
				tgt = " on=" + ef.Target
			}
			fmt.Fprintf(a.Stdout, "    effect: %s%s args=%v\n", ef.Kind, tgt, ef.Args)
		}
		if len(o.Inputs) > 0 {
			flags := make([]string, 0, len(o.Inputs))
			for _, in := range o.Inputs {
				flags = append(flags, in.Flag)
			}
			fmt.Fprintf(a.Stdout, "    inputs: %s\n", strings.Join(flags, ", "))
		}
		fmt.Fprintf(a.Stdout, "    cmd:    %s\n", o.ExampleCmd)
	}
	return nil
}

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
	Output       vcs.OutputMode          `json:"output,omitempty"`
	When         string                  `json:"when,omitempty"`
	Environments []string                `json:"environments,omitempty"`
	Settings     map[string]any          `json:"settings,omitempty"`
	Outcomes     []cliOutcomeDescription `json:"outcomes"`
}

func formatNodeDescription(cw *core.CompiledWorkflow, desc core.NodeDescription) cliNodeDescription {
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
		Output:       vcs.NodeOutput(cw.Definition.Workflow.Nodes[desc.Node]),
		When:         desc.When,
		Environments: desc.Environments,
		Settings:     desc.Settings,
		Outcomes:     outcomes,
	}
}
