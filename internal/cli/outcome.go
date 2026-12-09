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
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// cmdOutcome writes FACTORY_OUT in orchestrated mode or submits a verified transition to the
// surface when --apply (or --task + --node without FACTORY_OUT) is given.
func (a *App) cmdOutcome(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	o, err := parseOutcomeFlags(a, args)
	if err != nil {
		return err
	}
	noteText, err := readMaybeFile(o.note)
	if err != nil {
		return err
	}
	rep := core.OutcomeReport{
		Node:        o.nodeName,
		Outcome:     o.outcome,
		LaunchStage: o.launchStage,
		Note:        noteText,
	}
	data, err := outcomeData(o)
	if err != nil {
		return err
	}
	if len(data) > 0 {
		rep.Data = data
	}

	shouldApply := o.applyNow || (o.outDir == "" && o.taskArg != "")
	if o.outDir != "" {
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

// outcomeOpts holds the flags of `factory outcome`.
type outcomeOpts struct {
	outcome, nodeName, note, summary, reason, verdict, questions, walkthrough, message string
	failingCheck, reviewers, childrenFile, outDir, envName, taskArg, trackerName       string
	launchStage                                                                        string
	sizeEstimate                                                                       int
	applyNow, dryRun                                                                   bool
	lessons                                                                            stringSliceFlag
}

func parseOutcomeFlags(a *App, args []string) (*outcomeOpts, error) {
	o := &outcomeOpts{}
	fs := flag.NewFlagSet("outcome", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.StringVar(&o.nodeName, "node", os.Getenv("FACTORY_NODE"), "node name")
	fs.StringVar(&o.note, "note", "", "note text (or @path to file)")
	fs.StringVar(&o.summary, "summary", "", "summary text")
	fs.StringVar(&o.reason, "reason", "", "reason text")
	fs.StringVar(&o.verdict, "verdict", "", "verdict text")
	fs.StringVar(&o.questions, "questions", "", "questions text")
	fs.StringVar(&o.walkthrough, "walkthrough", "", "walkthrough text")
	fs.StringVar(&o.message, "message", "", "message text")
	fs.StringVar(&o.failingCheck, "failing-check", "", "failing check name")
	fs.IntVar(&o.sizeEstimate, "size-estimate", 0, "estimated changed lines")
	fs.StringVar(&o.reviewers, "reviewers", "", "comma-separated reviewer logins")
	fs.StringVar(&o.childrenFile, "children-file", "", "path to JSON file of child issues ([]ChildIssueSpec)")
	fs.StringVar(&o.childrenFile, "children", "", "alias for --children-file")
	fs.StringVar(&o.outDir, "out", os.Getenv("FACTORY_OUT"), "FACTORY_OUT directory")
	fs.BoolVar(&o.applyNow, "apply", false, "submit the verified transition to the surface (agent-driven CLI mode)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "preview --apply effects without writing")
	fs.StringVar(&o.envName, "env", "", "environment name (for --apply)")
	fs.StringVar(&o.taskArg, "task", "", "task ID (for --apply)")
	fs.StringVar(&o.trackerName, "tracker", "", "tracker name (for --apply)")
	fs.StringVar(&o.launchStage, "launch-stage", os.Getenv("FACTORY_STAGE"), "stage the run launched in (guards against stale late outcomes)")
	fs.Var(&o.lessons, "lesson", "repeatable lesson as scope:target:text")
	fs.Var(&o.lessons, "lessons", "alias for --lesson")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return nil, &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return nil, &ExitError{Code: 2, Err: errors.New("usage: factory outcome <outcome> [--note ...] [--apply --task ID --node N]")}
	}
	o.outcome = fs.Arg(0)
	return o, nil
}

// outcomeData collects the optional report fields that the flags set.
func outcomeData(o *outcomeOpts) (map[string]any, error) {
	data := map[string]any{}
	for k, v := range map[string]string{
		"summary": o.summary, "reason": o.reason, "verdict": o.verdict, "questions": o.questions,
		"walkthrough": o.walkthrough, "message": o.message, "failing_check": o.failingCheck,
	} {
		if v != "" {
			data[k] = v
		}
	}
	if o.sizeEstimate != 0 {
		data["size_estimate"] = o.sizeEstimate
	}
	var reviewerList []string
	for _, r := range strings.Split(o.reviewers, ",") {
		if r = strings.TrimSpace(r); r != "" {
			reviewerList = append(reviewerList, r)
		}
	}
	if len(reviewerList) > 0 {
		data["reviewers"] = reviewerList
	}
	if o.childrenFile != "" {
		raw, err := os.ReadFile(o.childrenFile)
		if err != nil {
			return nil, fmt.Errorf("read --children-file: %w", err)
		}
		var children []trackerkit.ChildIssueSpec
		if err := json.Unmarshal(raw, &children); err != nil {
			return nil, fmt.Errorf("parse --children-file: %w", err)
		}
		if len(children) > 0 {
			data["children"] = children
		}
	}
	var lessons []trackerkit.Lesson
	for _, raw := range o.lessons {
		parts := strings.SplitN(raw, ":", 3)
		if len(parts) == 3 {
			lessons = append(lessons, trackerkit.Lesson{Scope: parts[0], Target: parts[1], Text: parts[2]})
		} else {
			lessons = append(lessons, trackerkit.Lesson{Scope: "project", Text: raw})
		}
	}
	if len(lessons) > 0 {
		data["lessons"] = lessons
	}
	return data, nil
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
