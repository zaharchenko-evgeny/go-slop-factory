package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// cmdDescribe prints the factory summary (environments, stages, workflow, capabilities),
// or a single node's declared outcomes, effects, guards, and required CLI flags.
func (a *App) cmdDescribe(dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("describe", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	nodeName := fs.String("node", os.Getenv(runtimekit.EnvNode), "workflow node name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	target := *nodeName
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	if target == "" {
		return a.writeFactoryDescription(cw, surfaceOverride, jsonOut)
	}
	return a.writeNodeDescription(cw, target, jsonOut)
}

type cliSurfaceCapabilities struct {
	Halt     bool `json:"halt"`
	Followup bool `json:"followup"`
	Exec     bool `json:"exec"`
	Executor bool `json:"executor"`
	Journal  bool `json:"journal"`
	// Remote: the loop and its state live elsewhere (a cluster); state commands are forwarded there,
	// start and stop scale it, and logs come from `factory logs`.
	Remote bool `json:"remote"`
}

type cliTrackerCapability struct {
	Name        string `json:"name"`
	Adapter     string `json:"adapter"`
	CanCreate   bool   `json:"can_create"`
	CanCLIReply bool   `json:"can_cli_reply"`
	Error       string `json:"error,omitempty"`
}

type cliFactoryDescription struct {
	Name              string                 `json:"name"`
	Description       string                 `json:"description,omitempty"`
	Dir               string                 `json:"dir"`
	Owner             string                 `json:"owner,omitempty"`
	Surface           string                 `json:"surface"`
	SurfaceType       string                 `json:"surface_type"`
	Surfaces          []string               `json:"surfaces"`
	DefaultEntryStage string                 `json:"default_entry_stage,omitempty"`
	Capabilities      cliSurfaceCapabilities `json:"capabilities"`
	Trackers          []cliTrackerCapability `json:"trackers"`
	OperatorRole      string                 `json:"operator_role,omitempty"` // the prompt of the role runtimekit.RoleOperator
	Environments      []ui.EnvInfo           `json:"environments"`
	Stages            []ui.StageInfo         `json:"stages"`
	Workflow          ui.WorkflowInfo        `json:"workflow"`
}

func (a *App) buildFactoryDescription(cw *core.CompiledWorkflow, surfaceOverride string) (cliFactoryDescription, error) {
	def := cw.Definition
	surfName, surfCfg := resolveSurfaceConfig(def, surfaceOverride)
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return cliFactoryDescription{}, err
	}
	info := ui.BuildFactoryInfo(cw)
	rec := factoryRecordFromDef(def)
	var operatorRole string
	if _, ok := runtimekit.Config(def).Roles[runtimekit.RoleOperator]; ok {
		if operatorRole, err = runtimekit.LoadRolePrompt(def, runtimekit.RoleOperator); err != nil {
			return cliFactoryDescription{}, err
		}
	}
	return cliFactoryDescription{
		Name:              info.Name,
		Description:       info.Description,
		Dir:               def.Dir,
		Owner:             info.Owner,
		Surface:           surfName,
		SurfaceType:       surfCfg.Type,
		Surfaces:          rec.Surfaces,
		DefaultEntryStage: defaultEntryStage(def.Workflow),
		Capabilities:      surfaceCapabilities(surf, surfCfg),
		Trackers:          a.trackerCapabilities(def),
		OperatorRole:      strings.TrimSpace(operatorRole),
		Environments:      info.Environments,
		Stages:            info.Stages,
		Workflow:          info.Workflow,
	}, nil
}

func surfaceCapabilities(surf core.Surface, surfCfg core.SurfaceConfig) cliSurfaceCapabilities {
	caps := cliSurfaceCapabilities{}
	_, caps.Halt = surf.(core.HaltSurface)
	_, caps.Remote = surf.(runtimekit.RemoteSurface)
	_, hasTaskWork := surf.(runtimekit.TaskWorkSurface)
	caps.Followup = hasTaskWork
	caps.Exec = hasTaskWork
	_, caps.Executor = surf.(runtimekit.ExecutorSurface)
	kind := surfCfg.Journal
	if kind == "" {
		if js, ok := surf.(core.JournalSurface); ok {
			kind = js.DefaultJournal()
		}
	}
	caps.Journal = kind != "" && kind != "none"
	return caps
}

func (a *App) trackerCapabilities(def core.Definition) []cliTrackerCapability {
	names := make([]string, 0, len(def.Factory.Trackers))
	for n := range def.Factory.Trackers {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]cliTrackerCapability, 0, len(names))
	for _, n := range names {
		pc := def.Factory.Trackers[n]
		capEntry := cliTrackerCapability{Name: n, Adapter: pc.Adapter}
		tr, err := a.Reg.NewTracker(n, pc)
		if err != nil {
			capEntry.Error = err.Error()
		} else {
			_, capEntry.CanCreate = tr.(core.TaskCreator)
			capEntry.CanCLIReply = trackerkit.CanReply(tr)
			if closer, ok := tr.(io.Closer); ok {
				_ = closer.Close()
			}
		}
		out = append(out, capEntry)
	}
	return out
}

func (a *App) writeFactoryDescription(cw *core.CompiledWorkflow, surfaceOverride string, jsonOut bool) error {
	desc, err := a.buildFactoryDescription(cw, surfaceOverride)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, desc)
	}
	fmt.Fprintf(a.Stdout, "factory=%s surface=%s (%s) dir=%s\n", desc.Name, desc.Surface, desc.SurfaceType, desc.Dir)
	if desc.Description != "" {
		fmt.Fprintf(a.Stdout, "description: %s\n", desc.Description)
	}
	if desc.DefaultEntryStage != "" {
		fmt.Fprintf(a.Stdout, "entry_stage: %s\n", desc.DefaultEntryStage)
	}
	if len(desc.Environments) > 0 {
		envs := make([]string, 0, len(desc.Environments))
		for _, e := range desc.Environments {
			envs = append(envs, fmt.Sprintf("%s(tracker=%s)", e.Name, e.Tracker))
		}
		fmt.Fprintf(a.Stdout, "environments: %s\n", strings.Join(envs, ", "))
	}
	if len(desc.Stages) > 0 {
		stages := make([]string, 0, len(desc.Stages))
		for _, s := range desc.Stages {
			stages = append(stages, fmt.Sprintf("%s(%s)", s.Name, s.Kind))
		}
		fmt.Fprintf(a.Stdout, "stages: %s\n", strings.Join(stages, ", "))
	}
	nodeNames := make([]string, 0, len(desc.Workflow.Nodes))
	for _, n := range desc.Workflow.Nodes {
		nodeNames = append(nodeNames, n.Name)
	}
	fmt.Fprintf(a.Stdout, "nodes: %s\n", strings.Join(nodeNames, ", "))
	return nil
}

func (a *App) writeNodeDescription(cw *core.CompiledWorkflow, target string, jsonOut bool) error {
	desc, err := core.DescribeNode(cw, target)
	if err != nil {
		return err
	}
	// Inside a run, FACTORY_ENV and FACTORY_STAGE make the instructions match the run prompt.
	run := runtimekit.ReadRunEnv(os.Getenv)
	cliDesc := formatNodeDescription(cw, desc, run.Stage, askkit.NodeAsk(cw.Definition, run.Env, target))
	if jsonOut {
		return writeJSON(a.Stdout, cliDesc)
	}
	fmt.Fprintf(a.Stdout, "node=%s agent=%s output=%s envs=%s\n",
		cliDesc.Node, cliDesc.Agent, cliDesc.Output, strings.Join(cliDesc.Environments, ","))
	if cliDesc.When != "" {
		fmt.Fprintf(a.Stdout, "when: %s\n", cliDesc.When)
	}
	a.writeReports("outcomes", cliDesc.Outcomes)
	if len(cliDesc.Actions) > 0 {
		a.writeReports("actions", cliDesc.Actions)
	}
	return nil
}

// writeReports prints the outcomes or the actions of a node.
func (a *App) writeReports(title string, list []core.OutcomeDescription) {
	fmt.Fprintf(a.Stdout, "%s:\n", title)
	for _, o := range list {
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
		fmt.Fprintf(a.Stdout, "    cmd:    %s\n", o.Command)
	}
}

// cliNodeDescription is the `factory --json describe --node` answer: core.DescribeNode plus the node's
// output mode and the instructions generated from it.
type cliNodeDescription struct {
	Node         string                    `json:"node"`
	Agent        string                    `json:"agent"`
	Output       vcs.OutputMode            `json:"output,omitempty"`
	When         string                    `json:"when,omitempty"`
	Environments []string                  `json:"environments,omitempty"`
	Settings     map[string]any            `json:"settings,omitempty"`
	Outcomes     []core.OutcomeDescription `json:"outcomes"`
	Actions      []core.OutcomeDescription `json:"actions,omitempty"`
	Instructions string                    `json:"instructions"`
}

func formatNodeDescription(cw *core.CompiledWorkflow, desc core.NodeDescription, launchStage string, ask *runtimekit.NodeAsk) cliNodeDescription {
	return cliNodeDescription{
		Node:         desc.Node,
		Agent:        desc.Agent,
		Output:       vcs.NodeOutput(cw.Definition.Workflow.Nodes[desc.Node]),
		When:         desc.When,
		Environments: desc.Environments,
		Settings:     desc.Settings,
		Outcomes:     desc.Outcomes,
		Actions:      desc.Actions,
		Instructions: runtimekit.RenderNodeInstructions(desc, launchStage, ask),
	}
}
