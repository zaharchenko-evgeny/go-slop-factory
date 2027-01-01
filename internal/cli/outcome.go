package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// cmdOutcome validates an outcome and applies it at once: inside an agent run straight to the
// tracker, outside one through the surface.
func (a *App) cmdOutcome(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	dir = resolveRunDir(dir)
	o, cw, err := parseOutcomeFlags(a, dir, args)
	if err != nil {
		return err
	}
	noteText, err := readMaybeFile(o.note)
	if err != nil {
		return err
	}
	return a.reportOutcome(ctx, dir, surfaceOverride, cw, o, noteText, jsonOut)
}

// reportOutcome validates the outcome of o and applies it; `factory outcome` and the MCP tool share it.
func (a *App) reportOutcome(ctx context.Context, dir, surfaceOverride string, cw *core.CompiledWorkflow, o *outcomeOpts, noteText string, jsonOut bool) error {
	if noteText != "" && cw != nil && o.nodeName != "" {
		if _, ok := o.data["summary"]; !ok && outcomeExpectsField(cw, o.nodeName, o.outcome, "summary") {
			o.data["summary"] = noteText
		}
	}
	rep := core.OutcomeReport{
		Node:        o.nodeName,
		Outcome:     o.outcome,
		LaunchStage: o.launchStage,
		Note:        noteText,
	}
	if len(o.data) > 0 {
		rep.Data = o.data
	}
	run := runtimekit.ReadRunEnv(os.Getenv)
	taskless := o.taskArg == "" && rep.Node != "" && (run.RunID != "" || cw != nil && cw.NodeTaskless(rep.Node))
	if taskless && cw != nil && len(cw.Definition.Workflow.Nodes[rep.Node].Outcomes) == 0 {
		// The node declares no outcomes, so there is nothing to apply: exiting 0 finishes the run.
		if jsonOut {
			return writeJSON(a.Stdout, map[string]any{"node": rep.Node, "outcome": rep.Outcome, "applied": 0})
		}
		fmt.Fprintf(a.Stdout, "node=%s outcome=%s: the node declares no outcomes, nothing to apply\n", rep.Node, rep.Outcome)
		return nil
	}
	if cw != nil && rep.Node != "" {
		if err := core.ValidateOutcomeInputs(cw, rep.Node, rep.Outcome, rep.Note, rep.Data); err != nil {
			return &ExitError{Code: 2, Err: err}
		}
	}
	if !taskless && (o.taskArg == "" || rep.Node == "") {
		return &ExitError{Code: 2, Err: errors.New("outside an agent run, factory outcome needs --task ID and --node NODE")}
	}
	return a.applyOutcome(ctx, dir, firstNonEmpty(surfaceOverride, run.Surface), o, rep, run.RunID, jsonOut)
}

func outcomeExpectsField(cw *core.CompiledWorkflow, nodeName, outcome, field string) bool {
	desc, err := core.DescribeNode(cw, nodeName)
	if err != nil {
		return false
	}
	for _, o := range desc.Outcomes {
		if o.Name != outcome {
			continue
		}
		for _, in := range o.Inputs {
			if in.Field == field {
				return true
			}
		}
	}
	return false
}

// outcomeOpts holds the core flags and dynamically generated payload fields of `factory outcome`.
type outcomeOpts struct {
	outcome, nodeName, note, envName, taskArg, trackerName, launchStage string
	dryRun                                                              bool
	fields                                                              stringSliceFlag
	data                                                                map[string]any
}

type dynFlag struct {
	set    func(string) error
	isBool bool
}

func (f *dynFlag) String() string     { return "" }
func (f *dynFlag) Set(s string) error { return f.set(s) }
func (f *dynFlag) IsBoolFlag() bool   { return f.isBool }

func (a *App) tryCompileWorkflow(dir string) (*core.CompiledWorkflow, bool) {
	candidates := []string{dir}
	if envDir := runtimekit.ReadRunEnv(os.Getenv).Dir; envDir != "" && envDir != dir {
		candidates = append(candidates, envDir)
	}
	for _, d := range candidates {
		if d == "" {
			continue
		}
		def, err := plugins.LoadDefinition(a.Reg, d)
		if err != nil {
			continue
		}
		cw, err := core.Compile(def, a.Reg)
		if err != nil {
			continue
		}
		return cw, true
	}
	return nil, false
}

func peekFlag(args []string, name string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "--"), "-")
		if trimmed == arg {
			continue
		}
		if k, v, ok := strings.Cut(trimmed, "="); ok {
			if k == name {
				return v
			}
			continue
		}
		if trimmed == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func parseOutcomeFlags(a *App, dir string, args []string) (*outcomeOpts, *core.CompiledWorkflow, error) {
	o := &outcomeOpts{data: map[string]any{}}
	run := runtimekit.ReadRunEnv(os.Getenv)
	fs := flag.NewFlagSet("outcome", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.StringVar(&o.nodeName, "node", run.Node, "node name")
	fs.StringVar(&o.note, "note", "", "note text (or @path to file)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "preview the effects without writing")
	fs.StringVar(&o.envName, "env", run.Env, "environment name")
	fs.StringVar(&o.taskArg, "task", run.Task, "task ID")
	fs.StringVar(&o.trackerName, "tracker", run.Tracker, "tracker name")
	fs.StringVar(&o.launchStage, "launch-stage", run.Stage, "stage the run launched in (guards against stale late outcomes)")
	fs.Var(&o.fields, "field", "repeatable extra payload field as key=value")

	nodeHint := peekFlag(args, "node")
	if nodeHint == "" {
		nodeHint = run.Node
	}
	cw, _ := a.tryCompileWorkflow(dir)
	inputs := core.DescribeInputs(cw, nodeHint)
	byField := registerInputFlags(fs, inputs, o.data)

	if err := parseFlagsFlexible(fs, args); err != nil {
		return nil, nil, &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return nil, nil, &ExitError{Code: 2, Err: errors.New("usage: factory outcome <outcome> [--summary ...] [--task ID --node N]")}
	}
	o.outcome = fs.Arg(0)
	for _, raw := range o.fields {
		k, v, ok := strings.Cut(raw, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, nil, &ExitError{Code: 2, Err: fmt.Errorf("invalid --field %q: want key=value", raw)}
		}
		k = strings.TrimSpace(k)
		parsed, err := parseOutcomeValue(byField[k].Type, v, false)
		if err != nil {
			return nil, nil, &ExitError{Code: 2, Err: fmt.Errorf("--field %s: %w", k, err)}
		}
		o.data[k] = parsed
	}
	return o, cw, nil
}

func registerInputFlags(fs *flag.FlagSet, inputs []core.InputSpec, data map[string]any) map[string]core.InputSpec {
	byField := make(map[string]core.InputSpec, len(inputs))
	for _, in := range inputs {
		byField[in.Field] = in
		fl := strings.ReplaceAll(in.Field, "_", "-")
		if fs.Lookup(fl) != nil {
			continue
		}
		usage := in.Description
		if usage == "" {
			usage = fmt.Sprintf("value for %s", in.Var)
		}
		field, typ := in.Field, in.Type
		fs.Var(&dynFlag{
			isBool: typ == core.ArgBool,
			set: func(raw string) error {
				v, err := parseOutcomeValue(typ, raw, false)
				if err != nil {
					return err
				}
				data[field] = v
				return nil
			},
		}, fl, usage)
		if typ == core.ArgJSON && fs.Lookup(fl+"-file") == nil {
			fs.Var(&dynFlag{
				set: func(raw string) error {
					v, err := parseOutcomeValue(core.ArgJSON, raw, true)
					if err != nil {
						return err
					}
					data[field] = v
					return nil
				},
			}, fl+"-file", fmt.Sprintf("path to JSON file for %s", in.Var))
		}
	}
	return byField
}

func parseOutcomeValue(typ core.ArgType, raw string, fileOnly bool) (any, error) {
	switch typ {
	case core.ArgInt:
		return strconv.Atoi(strings.TrimSpace(raw))
	case core.ArgBool:
		return strconv.ParseBool(strings.TrimSpace(raw))
	case core.ArgStringList:
		var out []string
		for _, item := range strings.Split(raw, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out, nil
	case core.ArgJSON:
		var b []byte
		var err error
		if fileOnly {
			b, err = os.ReadFile(raw)
		} else if path, ok := strings.CutPrefix(raw, "@"); ok {
			b, err = os.ReadFile(path)
		} else if trimmed := strings.TrimSpace(raw); len(trimmed) > 0 && strings.ContainsAny(trimmed[:1], `{["-0123456789tfn`) {
			b = []byte(trimmed)
		} else {
			b, err = os.ReadFile(raw)
		}
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, fmt.Errorf("parse JSON: %w", err)
		}
		return v, nil
	default:
		return readMaybeFile(raw)
	}
}

// applyOutcome applies the outcome in the run or submits it to the surface, or previews it with --dry-run.
func (a *App) applyOutcome(ctx context.Context, dir, surfaceOverride string, o *outcomeOpts, rep core.OutcomeReport, runID string, jsonOut bool) error {
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	if err := core.ValidateOutcome(cw, rep.Node, rep.Outcome); err != nil {
		return err
	}
	ref := parseTaskRef(o.taskArg, o.trackerName)
	if o.dryRun {
		return a.previewOutcome(ctx, cw, surfaceOverride, o.envName, ref, rep, jsonOut)
	}
	if runID != "" {
		return a.applyOutcomeInRun(ctx, cw, surfaceOverride, o.envName, ref, rep, runID, jsonOut)
	}
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	d := core.OutcomeDelivery(o.envName, ref, rep, time.Now().UTC())
	res, err := surf.Submit(ctx, def, d)
	if err != nil {
		return err
	}
	if !res.Queued {
		a.observeCLIOutcome(ctx, def, surfaceOverride, o.envName, ref, &rep, res.Tick)
	}
	return a.printSubmit(d.Event.Key, res, jsonOut)
}

// applyOutcomeInRun applies the running agent's outcome at once: to the tracker and VCS, and for a run
// without a task to whatever its effects target (a notification, a webhook). run.start effects are left
// to the driver, which starts the next nodes when this run ends (core.DataApplied). The surface
// drives the task while it waits for this run, so a Submit would only queue the outcome; the
// launch_stage guard of the outcome rules drops one the task already moved past. The driver owns the
// run's observer session, so this path records none.
func (a *App) applyOutcomeInRun(ctx context.Context, cw *core.CompiledWorkflow, surfaceOverride, envName string, ref core.TaskRef, rep core.OutcomeReport, runID string, jsonOut bool) error {
	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	envResolved, ref, err := bindTask(ctx, f.Engine, envName, ref)
	if err != nil {
		return err
	}
	// Whoever reacts to the effects must find the commits, so the branch goes first.
	if err := pushRunBranch(ctx, f.Engine, cw.Definition, runtimekit.ReadRunEnv(os.Getenv)); err != nil {
		return fmt.Errorf("outcome %s was not applied: %w; fix it and report the outcome again", rep.Outcome, err)
	}
	d := core.OutcomeDelivery(envResolved, ref, rep, time.Now().UTC())
	d.Run.ActiveRunID = runID
	// The run has no journal, so the driver, which has one, decides what follows from the outcome.
	opts := core.ProcessOpts{LeaveFollowUps: true}
	if tws, ok := f.Surface.(runtimekit.TaskWorkSurface); ok {
		opts.Runs = cliRunControl{def: cw.Definition, surf: tws}
	}
	pr, err := f.Engine.ProcessEvent(ctx, d.Event, d.Run, opts)
	if err != nil {
		return fmt.Errorf("apply outcome %s of %s: %w", rep.Outcome, rep.Node, err)
	}
	if jsonOut {
		return writeJSON(a.Stdout, pr.Tick)
	}
	if pr.Tick != nil {
		printTickResult(a.Stdout, pr.Tick)
	}
	return nil
}

// cliRunControl stops sibling runs through the surface; a run.start is left to the driver.
type cliRunControl struct {
	def  core.Definition
	surf runtimekit.TaskWorkSurface
}

func (cliRunControl) StartRun(context.Context, core.Effect, core.Facts) error { return nil }

func (c cliRunControl) CancelRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	return c.surf.CancelTaskRuns(ctx, c.def, eff, facts)
}

// previewOutcome runs the outcome through the engine as a dry run and prints the tick.
func (a *App) previewOutcome(ctx context.Context, cw *core.CompiledWorkflow, surfaceOverride, envName string, ref core.TaskRef, rep core.OutcomeReport, jsonOut bool) error {
	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	eng := f.Engine
	envResolved, ref, err := bindTask(ctx, eng, envName, ref)
	if err != nil {
		return err
	}
	d := core.OutcomeDelivery(envResolved, ref, rep, time.Now().UTC())
	pr, err := eng.ProcessEvent(ctx, d.Event, d.Run, core.ProcessOpts{DryRun: true})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, pr.Tick)
	}
	printTickResult(a.Stdout, pr.Tick)
	return nil
}

func (a *App) observeCLIOutcome(ctx context.Context, def core.Definition, surfaceOverride, envName string, ref core.TaskRef, rep *core.OutcomeReport, tick *core.TickResult) {
	obs, err := observerkit.Open(ctx, def, a.Reg)
	if err != nil {
		return
	}
	defer core.CloseObserver(ctx, obs)
	_, sc := resolveSurfaceConfig(def, surfaceOverride)
	var sh struct {
		Harness string `yaml:"harness,omitempty"`
	}
	_ = sc.Decode(&sh)
	id := runtimekit.ResolveRunIdentity(def, sh.Harness, rep.Node)
	var b [4]byte
	_, _ = rand.Read(b[:])
	runID := core.RunID(core.EffectKey("cli", rep.Node, ref.Tracker, ref.ID, hex.EncodeToString(b[:])))
	stage := ""
	if tick != nil {
		if tick.Event.Environment != "" {
			envName = tick.Event.Environment
		}
		if tick.Facts.Task.ID != "" {
			ref = core.TaskRef{Tracker: tick.Facts.Task.Tracker, ID: tick.Facts.Task.ID}
		}
		stage = tick.Facts.Task.Stage
	}
	now := time.Now().UTC()
	sess, err := runtimekit.BeginRun(ctx, nil, obs, runtimekit.RunMeta{
		RunID: runID, Factory: def.Factory.Name, Environment: envName, Task: ref,
		Stage: stage, Node: rep.Node, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: "cli", StartedAt: now,
	})
	if err == nil {
		note := rep.Note
		if note == "" {
			note, _ = rep.Data["summary"].(string)
		}
		_ = sess.Finish(ctx, runtimekit.RunResult{
			State: core.RunStateSucceeded, Outcome: rep.Outcome, Note: note, At: now,
		})
	}
}
