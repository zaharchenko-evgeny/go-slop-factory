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
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// cmdOutcome writes FACTORY_OUT in orchestrated mode or submits a verified transition to the
// surface when --apply (or --task + --node without FACTORY_OUT) is given.
func (a *App) cmdOutcome(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	o, cw, err := parseOutcomeFlags(a, dir, args)
	if err != nil {
		return err
	}
	noteText, err := readMaybeFile(o.note)
	if err != nil {
		return err
	}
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
	if cw != nil && rep.Node != "" {
		if err := core.ValidateOutcomeInputs(cw, rep.Node, rep.Outcome, rep.Note, rep.Data); err != nil {
			return &ExitError{Code: 2, Err: err}
		}
	}

	shouldApply := o.applyNow || (o.outDir == "" && o.taskArg != "")
	if o.outDir != "" && !o.applyNow {
		if err := runtimekit.WriteOutcome(o.outDir, rep); err != nil {
			return err
		}
		if !shouldApply {
			if jsonOut {
				return writeJSON(a.Stdout, rep)
			}
			fmt.Fprintf(a.Stdout, "recorded outcome %q in %s\n", rep.Outcome, filepath.Join(o.outDir, "outcome.json"))
			return nil
		}
	}
	if !shouldApply {
		return errors.New("FACTORY_OUT is not set; pass --out DIR or --apply --task ID --node NODE")
	}
	if o.taskArg == "" || rep.Node == "" {
		return errors.New("--apply requires --task ID and --node NODE")
	}
	return a.applyOutcome(ctx, dir, surfaceOverride, o, rep, jsonOut)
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
	outcome, nodeName, note, outDir, envName, taskArg, trackerName, launchStage string
	applyNow, dryRun                                                            bool
	fields                                                                      stringSliceFlag
	data                                                                        map[string]any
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
	if envDir := os.Getenv("FACTORY_DIR"); envDir != "" && envDir != dir {
		candidates = append(candidates, envDir)
	}
	for _, d := range candidates {
		if d == "" {
			continue
		}
		def, err := plugins.LoadDefinition(d)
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
	fs := flag.NewFlagSet("outcome", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.StringVar(&o.nodeName, "node", os.Getenv("FACTORY_NODE"), "node name")
	fs.StringVar(&o.note, "note", "", "note text (or @path to file)")
	fs.StringVar(&o.outDir, "out", os.Getenv("FACTORY_OUT"), "FACTORY_OUT directory")
	fs.BoolVar(&o.applyNow, "apply", false, "submit the verified transition to the surface (agent-driven CLI mode)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "preview --apply effects without writing")
	fs.StringVar(&o.envName, "env", os.Getenv("FACTORY_ENV"), "environment name (for --apply)")
	fs.StringVar(&o.taskArg, "task", os.Getenv("FACTORY_TASK"), "task ID (for --apply)")
	fs.StringVar(&o.trackerName, "tracker", os.Getenv("FACTORY_TRACKER"), "tracker name (for --apply)")
	fs.StringVar(&o.launchStage, "launch-stage", os.Getenv("FACTORY_STAGE"), "stage the run launched in (guards against stale late outcomes)")
	fs.Var(&o.fields, "field", "repeatable extra payload field as key=value")

	nodeHint := peekFlag(args, "node")
	if nodeHint == "" {
		nodeHint = os.Getenv("FACTORY_NODE")
	}
	cw, _ := a.tryCompileWorkflow(dir)
	inputs := core.DescribeInputs(cw, nodeHint)
	byField := registerInputFlags(fs, inputs, o.data)

	if err := parseFlagsFlexible(fs, args); err != nil {
		return nil, nil, &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return nil, nil, &ExitError{Code: 2, Err: errors.New("usage: factory outcome <outcome> [--note ...] [--apply --task ID --node N]")}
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

// applyOutcome submits the outcome to the surface, or previews it with --dry-run.
func (a *App) applyOutcome(ctx context.Context, dir, surfaceOverride string, o *outcomeOpts, rep core.OutcomeReport, jsonOut bool) error {
	def, err := plugins.LoadDefinition(dir)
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
	runID := core.RunID(os.Getenv("FACTORY_RUN_ID"))
	if runID == "" {
		var b [4]byte
		_, _ = rand.Read(b[:])
		runID = core.RunID(core.EffectKey("cli", rep.Node, ref.Tracker, ref.ID, hex.EncodeToString(b[:])))
	}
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
