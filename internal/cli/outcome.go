package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// cmdReport validates an outcome or an action, as what says, and applies it at once: inside an agent run
// straight to the tracker, outside one through the surface.
func (a *App) cmdReport(ctx context.Context, dir, surfaceOverride, what string, args []string, jsonOut bool) error {
	dir = resolveRunDir(dir)
	o, cw, err := parseReportFlags(a, dir, what, args)
	if err != nil {
		return err
	}
	noteText, err := readMaybeFile(o.note)
	if err != nil {
		return err
	}
	_, err = a.report(ctx, dir, surfaceOverride, cw, o, noteText, jsonOut)
	return err
}

// report validates o and applies it; the commands and the MCP tools share it. answer says what came of
// it in one sentence.
func (a *App) report(ctx context.Context, dir, surfaceOverride string, cw *core.CompiledWorkflow, o *reportOpts, noteText string, jsonOut bool) (answer string, err error) {
	if noteText != "" && cw != nil && o.nodeName != "" {
		if _, ok := o.data["summary"]; !ok && reportExpectsField(cw, o, "summary") {
			o.data["summary"] = noteText
		}
	}
	rep := core.OutcomeReport{Node: o.nodeName, LaunchStage: o.launchStage, Note: noteText}
	if o.what == reportOutcome {
		rep.Outcome = o.name
	}
	if len(o.data) > 0 {
		rep.Data = o.data
	}
	run := runtimekit.ReadRunEnv(os.Getenv)
	taskless := o.taskArg == "" && rep.Node != "" && (run.RunID != "" || cw != nil && cw.NodeTaskless(rep.Node))
	if o.what == reportOutcome && taskless && cw != nil && len(cw.Definition.Workflow.Nodes[rep.Node].Outcomes) == 0 {
		// The node declares no outcomes, so there is nothing to apply: exiting 0 finishes the run.
		answer = "the node declares no outcomes, nothing to apply"
		if jsonOut {
			return answer, writeJSON(a.Stdout, map[string]any{"node": rep.Node, "outcome": rep.Outcome, "applied": 0})
		}
		fmt.Fprintf(a.Stdout, "node=%s outcome=%s: %s\n", rep.Node, rep.Outcome, answer)
		return answer, nil
	}
	if cw != nil && rep.Node != "" {
		validate := core.ValidateOutcomeInputs
		if o.what == reportAction {
			validate = core.ValidateActionInputs
		}
		if err := validate(cw, rep.Node, o.name, rep.Note, rep.Data); err != nil {
			return "", &ExitError{Code: 2, Err: err}
		}
	}
	if !taskless && (o.taskArg == "" || rep.Node == "") {
		return "", &ExitError{Code: 2, Err: fmt.Errorf("outside an agent run, factory %s needs --task ID and --node NODE", o.command())}
	}
	return a.applyReport(ctx, dir, firstNonEmpty(surfaceOverride, run.Surface), o, rep, run.RunID, jsonOut)
}

func reportExpectsField(cw *core.CompiledWorkflow, o *reportOpts, field string) bool {
	desc, err := core.DescribeNode(cw, o.nodeName)
	if err != nil {
		return false
	}
	list := desc.Outcomes
	if o.what == reportAction {
		list = desc.Actions
	}
	return slices.ContainsFunc(list, func(d core.OutcomeDescription) bool {
		return d.Name == o.name && slices.ContainsFunc(d.Inputs, func(in core.InputSpec) bool { return in.Field == field })
	})
}

// delivery is the event of o for a task.
func (o *reportOpts) delivery(envName string, ref core.TaskRef, rep core.OutcomeReport) core.Delivery {
	if o.what == reportAction {
		return core.ActionDelivery(envName, ref, o.name, rep, time.Now().UTC())
	}
	return core.OutcomeDelivery(envName, ref, rep, time.Now().UTC())
}

// applyReport applies o in the run or submits it to the surface, or previews it with --dry-run.
func (a *App) applyReport(ctx context.Context, dir, surfaceOverride string, o *reportOpts, rep core.OutcomeReport, runID string, jsonOut bool) (string, error) {
	def, err := a.loadRunning(dir)
	if err != nil {
		return "", err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return "", err
	}
	ref := parseTaskRef(o.taskArg, o.trackerName)
	if o.dryRun {
		return "previewed", a.previewReport(ctx, cw, surfaceOverride, o, ref, rep, jsonOut)
	}
	if runID != "" {
		answer, tick, err := a.applyReportInRun(ctx, cw, surfaceOverride, o, ref, rep, runID, jsonOut)
		a.recordReport(ctx, o, rep, answer, tick, err)
		return answer, err
	}
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return "", err
	}
	d := o.delivery(o.envName, ref, rep)
	res, err := surf.Submit(ctx, def, d)
	if err != nil {
		return "", err
	}
	if !res.Queued && o.what == reportOutcome {
		a.observeCLIOutcome(ctx, def, surfaceOverride, o.envName, ref, &rep, res.Tick)
	}
	if err := a.printSubmit(d.Event.Key, res, jsonOut); err != nil || res.Queued {
		return "queued", err
	}
	return a.concludeReport(cw, o, res.Tick, jsonOut)
}

// applyReportInRun applies the outcome or the action of the running agent at once: to the tracker and
// VCS, and for a run without a task to whatever its effects target (a notification, a webhook). run.start
// effects are left to the driver, which starts the next nodes when this run ends (core.DataApplied). The
// surface drives the task while it waits for this run, so a Submit would only queue the report; the
// launch_stage guard of its rules drops one the task already moved past. The driver owns the run's
// observer session, so this path records none.
func (a *App) applyReportInRun(ctx context.Context, cw *core.CompiledWorkflow, surfaceOverride string, o *reportOpts, ref core.TaskRef, rep core.OutcomeReport, runID string, jsonOut bool) (answer string, _ *core.TickResult, err error) {
	run := runtimekit.ReadRunEnv(os.Getenv)
	if run.ReportSocket != "" {
		return a.sendReport(ctx, cw, run, o, rep, jsonOut)
	}
	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return "", nil, err
	}
	defer f.Close(ctx)
	envResolved, ref, err := bindTask(ctx, f.Engine, o.envName, ref)
	if err != nil {
		return "", nil, err
	}
	// An action publishes nothing: the work it interrupts may be half done.
	if o.what == reportOutcome {
		if err := orchestratorkit.PushForOutcome(ctx, f.Engine, cw.Definition, run, o.name); err != nil {
			return "", nil, err
		}
	}
	d := o.delivery(envResolved, ref, rep)
	d.Run.ActiveRunID = runID
	d.Event.Data[runtimekit.DataSeen] = run.Seen
	// The run has no journal, so the driver, which has one, decides what follows from the report.
	opts := core.ProcessOpts{LeaveFollowUps: true}
	if tws, ok := f.Surface.(runtimekit.TaskWorkSurface); ok {
		opts.Runs = cliRunControl{def: cw.Definition, surf: tws}
	}
	pr, err := f.Engine.ProcessEvent(ctx, d.Event, d.Run, opts)
	if err != nil {
		return "", nil, fmt.Errorf("apply %s %s of %s: %w", o.what, o.name, rep.Node, err)
	}
	return a.answerReport(cw, o, pr.Tick, jsonOut)
}

// sendReport is applyReportInRun where the agent reaches neither the tracker nor its token: the driver
// applies the report. The commits of a container checkout exist only here, so they go from here.
func (a *App) sendReport(ctx context.Context, cw *core.CompiledWorkflow, run runtimekit.RunEnv, o *reportOpts, rep core.OutcomeReport, jsonOut bool) (string, *core.TickResult, error) {
	if o.what == reportOutcome && run.Checkout == "container" {
		if err := orchestratorkit.PushForOutcome(ctx, nil, cw.Definition, run, o.name); err != nil {
			return "", nil, err
		}
	}
	tick, err := runtimekit.SendReport(ctx, run.ReportSocket, runtimekit.RunReport{Kind: o.what, Name: o.name, Note: rep.Note, Data: rep.Data})
	if err != nil {
		return "", nil, fmt.Errorf("apply %s %s of %s: %w", o.what, o.name, rep.Node, err)
	}
	return a.answerReport(cw, o, tick, jsonOut)
}

// answerReport prints what the report applied and concludes it.
func (a *App) answerReport(cw *core.CompiledWorkflow, o *reportOpts, tick *core.TickResult, jsonOut bool) (string, *core.TickResult, error) {
	if jsonOut {
		if err := writeJSON(a.Stdout, tick); err != nil {
			return "", tick, err
		}
	} else if tick != nil {
		printTickResult(a.Stdout, tick)
	}
	answer, err := a.concludeReport(cw, o, tick, jsonOut)
	return answer, tick, err
}

// recordReport adds the report to the record of the run, which the driver keeps and `factory trace`
// shows. The effects are applied already, so a failure only warns.
func (a *App) recordReport(ctx context.Context, o *reportOpts, rep core.OutcomeReport, answer string, tick *core.TickResult, err error) {
	run := runtimekit.ReadRunEnv(os.Getenv)
	if run.Reports == "" && run.ReportSocket == "" {
		return
	}
	r := runtimekit.RunReport{At: time.Now().UTC(), Kind: o.what, Name: o.name, Note: rep.Note, Data: rep.Data, Result: answer}
	if err != nil {
		r.Error = err.Error()
	} else if tick != nil {
		for _, eff := range tick.Effects {
			name := eff.Kind
			// A stage or a label tells what the effect did; a text is in the data of the report already.
			if v := trackerkit.ArgValue(eff); v != "" && !strings.ContainsAny(v, " \n") {
				name += " " + v
			}
			r.Effects = append(r.Effects, name)
		}
	}
	save := func() error { return runtimekit.AppendRunReport(run.Reports, r) }
	if run.ReportSocket != "" {
		save = func() error { return runtimekit.SendRecord(ctx, run.ReportSocket, r) }
	}
	if err := save(); err != nil {
		fmt.Fprintf(a.Stderr, "warning: %v\n", err)
	}
}

// concludeReport tells the agent what came of its report. One that matched no rule of its node applied
// nothing: because its condition is false, which the workflow allows for, or because the task is no
// longer in the stage the run works on, which is an error.
func (a *App) concludeReport(cw *core.CompiledWorkflow, o *reportOpts, tick *core.TickResult, jsonOut bool) (string, error) {
	applied := fmt.Sprintf("%s %s applied", o.what, o.name)
	if tick == nil || tick.Applied > 0 {
		return applied, nil
	}
	id := fmt.Sprintf("node:%s:%s:%s", o.nodeName, o.what, o.name)
	reason := ""
	for _, tr := range tick.Traces {
		if tr.Matched && (tr.RuleID == id || strings.HasPrefix(tr.RuleID, id+":else:")) {
			return applied, nil
		}
		if tr.Reason != "" && (tr.RuleID == id || tr.RuleID == "env:scope") {
			reason = ": " + tr.Reason
		}
	}
	nothing := fmt.Sprintf("%s %s applied nothing", o.what, o.name)
	if stage := tick.Facts.Task.Stage; o.launchStage != "" && stage != o.launchStage {
		return "", &ExitError{Code: ExitIneligible, Err: fmt.Errorf("%s: the task left stage %q, where this run works, and is in %q: stop, its next step has started", nothing, o.launchStage, stage)}
	}
	node := cw.Definition.Workflow.Nodes[o.nodeName]
	guard := node.Outcomes[o.name].If
	if o.what == reportAction {
		guard = node.Actions[o.name].If
	}
	if guard == "" {
		return "", &ExitError{Code: ExitIneligible, Err: errors.New(nothing + reason)}
	}
	answer := fmt.Sprintf("%s: its condition is not met: %s%s", nothing, guard, reason)
	if !jsonOut {
		fmt.Fprintln(a.Stdout, answer)
	}
	return answer, nil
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

// previewReport runs o through the engine as a dry run and prints the tick.
func (a *App) previewReport(ctx context.Context, cw *core.CompiledWorkflow, surfaceOverride string, o *reportOpts, ref core.TaskRef, rep core.OutcomeReport, jsonOut bool) error {
	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	eng := f.Engine
	envResolved, ref, err := bindTask(ctx, eng, o.envName, ref)
	if err != nil {
		return err
	}
	d := o.delivery(envResolved, ref, rep)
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
