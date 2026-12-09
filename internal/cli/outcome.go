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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// cmdOutcome writes FACTORY_OUT in orchestrated mode or submits a verified transition to the
// surface when --apply (or --task + --node without FACTORY_OUT) is given.
func (a *App) cmdOutcome(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("outcome", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	nodeName := fs.String("node", os.Getenv("FACTORY_NODE"), "node name")
	note := fs.String("note", "", "note text (or @path to file)")
	summary := fs.String("summary", "", "summary text")
	reason := fs.String("reason", "", "reason text")
	verdict := fs.String("verdict", "", "verdict text")
	questions := fs.String("questions", "", "questions text")
	walkthrough := fs.String("walkthrough", "", "walkthrough text")
	message := fs.String("message", "", "message text")
	failingCheck := fs.String("failing-check", "", "failing check name")
	sizeEstimate := fs.Int("size-estimate", 0, "estimated changed lines")
	reviewers := fs.String("reviewers", "", "comma-separated reviewer logins")
	childrenFile := fs.String("children-file", "", "path to JSON file of child issues ([]ChildIssueSpec)")
	fs.StringVar(childrenFile, "children", "", "alias for --children-file")
	outDir := fs.String("out", os.Getenv("FACTORY_OUT"), "FACTORY_OUT directory")
	applyNow := fs.Bool("apply", false, "submit the verified transition to the surface (agent-driven CLI mode)")
	dryRun := fs.Bool("dry-run", false, "preview --apply effects without writing")
	envName := fs.String("env", "", "environment name (for --apply)")
	taskArg := fs.String("task", "", "task ID (for --apply)")
	trackerName := fs.String("tracker", "", "tracker name (for --apply)")
	launchStage := fs.String("launch-stage", os.Getenv("FACTORY_STAGE"), "stage the run launched in (guards against stale late outcomes)")
	var lessonsFlag stringSliceFlag
	fs.Var(&lessonsFlag, "lesson", "repeatable lesson as scope:target:text")
	fs.Var(&lessonsFlag, "lessons", "alias for --lesson")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory outcome <outcome> [--note ...] [--apply --task ID --node N]")}
	}
	noteText, err := readMaybeFile(*note)
	if err != nil {
		return err
	}
	rep := core.OutcomeReport{
		Node:        *nodeName,
		Outcome:     fs.Arg(0),
		LaunchStage: *launchStage,
		Note:        noteText,
	}
	data := map[string]any{}
	for k, v := range map[string]string{
		"summary": *summary, "reason": *reason, "verdict": *verdict, "questions": *questions,
		"walkthrough": *walkthrough, "message": *message, "failing_check": *failingCheck,
	} {
		if v != "" {
			data[k] = v
		}
	}
	if *sizeEstimate != 0 {
		data["size_estimate"] = *sizeEstimate
	}
	var reviewerList []string
	for _, r := range strings.Split(*reviewers, ",") {
		if r = strings.TrimSpace(r); r != "" {
			reviewerList = append(reviewerList, r)
		}
	}
	if len(reviewerList) > 0 {
		data["reviewers"] = reviewerList
	}
	if *childrenFile != "" {
		raw, err := os.ReadFile(*childrenFile)
		if err != nil {
			return fmt.Errorf("read --children-file: %w", err)
		}
		var children []trackerkit.ChildIssueSpec
		if err := json.Unmarshal(raw, &children); err != nil {
			return fmt.Errorf("parse --children-file: %w", err)
		}
		if len(children) > 0 {
			data["children"] = children
		}
	}
	var lessons []trackerkit.Lesson
	for _, raw := range lessonsFlag {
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
	if len(data) > 0 {
		rep.Data = data
	}

	shouldApply := *applyNow || (*outDir == "" && *taskArg != "")
	if *outDir != "" {
		if err := runtimekit.WriteOutcome(*outDir, rep); err != nil {
			return err
		}
		if !shouldApply {
			if jsonOut {
				return writeJSON(a.Stdout, rep)
			}
			fmt.Fprintf(a.Stdout, "recorded outcome %q in %s\n", rep.Outcome, filepath.Join(*outDir, "outcome.json"))
			return nil
		}
	}
	if !shouldApply {
		return errors.New("FACTORY_OUT is not set; pass --out DIR or --apply --task ID --node NODE")
	}
	if *taskArg == "" || rep.Node == "" {
		return errors.New("--apply requires --task ID and --node NODE")
	}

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
	ref := parseTaskRef(*taskArg, *trackerName)
	if *dryRun {
		f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
		if err != nil {
			return err
		}
		defer f.Close(ctx)
		eng := f.Engine
		envResolved, ref, err := bindTask(ctx, eng, *envName, ref)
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
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	d := core.OutcomeDelivery(*envName, ref, rep, time.Now().UTC())
	res, err := surf.Submit(ctx, def, d)
	if err != nil {
		return err
	}
	if !res.Queued {
		a.observeCLIOutcome(ctx, def, surfaceOverride, *envName, ref, &rep, res.Tick)
	}
	return a.printSubmit(d.Event.Key, res, jsonOut)
}

func (a *App) observeCLIOutcome(ctx context.Context, def core.Definition, surfaceOverride, envName string, ref core.TaskRef, rep *core.OutcomeReport, tick *core.TickResult) {
	obs, err := core.OpenObserver(ctx, def, a.Reg)
	if err != nil {
		return
	}
	defer core.CloseObserver(ctx, obs)
	_, sc := resolveSurfaceConfig(def, surfaceOverride)
	var sh struct {
		Harness string `yaml:"harness,omitempty"`
	}
	_ = sc.Decode(&sh)
	id := core.ResolveRunIdentity(def, sh.Harness, rep.Node)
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
	sess, err := core.BeginRun(ctx, nil, obs, core.RunMeta{
		RunID: runID, Factory: def.Factory.Name, Environment: envName, Task: ref,
		Stage: stage, Node: rep.Node, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: "cli", StartedAt: now,
	})
	if err == nil {
		note := rep.Note
		if note == "" {
			note, _ = rep.Data["summary"].(string)
		}
		_ = sess.Finish(ctx, core.RunResult{
			State: core.RunStateSucceeded, Outcome: rep.Outcome, Note: note, At: now,
		})
	}
}
