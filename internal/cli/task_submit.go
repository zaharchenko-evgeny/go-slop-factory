package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func defaultEntryStage(wf core.WorkflowConfig) string {
	if _, ok := wf.Stages.Working["triage"]; ok {
		return "triage"
	}
	if _, ok := wf.Stages.Waiting["ready"]; ok {
		return "ready"
	}
	if len(wf.Stages.Working) > 0 {
		names := make([]string, 0, len(wf.Stages.Working))
		for n := range wf.Stages.Working {
			names = append(names, n)
		}
		sort.Strings(names)
		return names[0]
	}
	if len(wf.Stages.Waiting) > 0 {
		names := make([]string, 0, len(wf.Stages.Waiting))
		for n := range wf.Stages.Waiting {
			names = append(names, n)
		}
		sort.Strings(names)
		return names[0]
	}
	return ""
}

func entryStageEnvironment(def core.Definition) string {
	stage := defaultEntryStage(def.Workflow)
	ws, ok := def.Workflow.Stages.Working[stage]
	if !ok || ws.Node == "" {
		return ""
	}
	node, ok := def.Workflow.Nodes[ws.Node]
	if !ok {
		return ""
	}
	if node.Environment != "" {
		return node.Environment
	}
	if len(node.Environments) == 1 {
		return node.Environments[0]
	}
	return ""
}

func pickDefaultEnvironment(def core.Definition, names []string) string {
	if entry := entryStageEnvironment(def); entry != "" {
		for _, n := range names {
			if n == entry {
				return n
			}
		}
	}
	for _, n := range names {
		if len(def.Factory.Environments[n].Scope) == 0 {
			return n
		}
	}
	return names[0]
}

func resolveSubmitTarget(def core.Definition, envName, trackerName string) (string, core.EnvironmentSpec, string, error) {
	if envName != "" {
		env, ok := def.Factory.Environments[envName]
		if !ok {
			return "", core.EnvironmentSpec{}, "", fmt.Errorf("unknown environment %q", envName)
		}
		tr := trackerName
		if tr == "" {
			tr = env.Tracker
		}
		return envName, env, tr, nil
	}
	if trackerName != "" {
		names := make([]string, 0, len(def.Factory.Environments))
		for n, e := range def.Factory.Environments {
			if e.Tracker == trackerName {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			picked := pickDefaultEnvironment(def, names)
			return picked, def.Factory.Environments[picked], trackerName, nil
		}
		return "", core.EnvironmentSpec{}, trackerName, nil
	}
	names := make([]string, 0, len(def.Factory.Environments))
	for n := range def.Factory.Environments {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > 0 {
		picked := pickDefaultEnvironment(def, names)
		env := def.Factory.Environments[picked]
		return picked, env, env.Tracker, nil
	}
	trNames := make([]string, 0, len(def.Factory.Trackers))
	for n := range def.Factory.Trackers {
		trNames = append(trNames, n)
	}
	sort.Strings(trNames)
	if len(trNames) == 0 {
		return "", core.EnvironmentSpec{}, "", errors.New("no trackers configured")
	}
	return "", core.EnvironmentSpec{}, trNames[0], nil
}

func (a *App) cmdTaskSubmit(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task submit", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	title := fs.String("title", "", "task title")
	body := fs.String("body", "", "task body (or @path)")
	stage := fs.String("stage", "", "initial workflow stage")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	labelsFlag := fs.String("labels", "", "comma-separated labels")
	batchFile := fs.String("batch", "", "path to JSON array of tasks to submit (- reads stdin)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	_, envSpec, trName, err := resolveSubmitTarget(f.Def, *envName, *trackerName)
	if err != nil {
		return err
	}
	tr, ok := f.Engine.Tracker(trName)
	if !ok {
		return fmt.Errorf("unknown tracker %q", trName)
	}
	creator, ok := tr.(core.TaskCreator)
	if !ok {
		return fmt.Errorf("tracker %q does not support creating standalone tasks", trName)
	}
	specs, err := submitSpecs(fs, a.Stdin, *batchFile, *title, *body, *stage, *labelsFlag)
	if err != nil {
		return err
	}
	fallbackStage := *stage
	if fallbackStage == "" {
		fallbackStage = defaultEntryStage(f.Def.Workflow)
	}
	if err := validateWorkflowStage(f.Workflow, fallbackStage); err != nil {
		return err
	}
	for _, spec := range specs {
		if err := validateWorkflowStage(f.Workflow, spec.Stage); err != nil {
			return err
		}
	}
	out, err := createTasks(ctx, tr, creator, envSpec, fallbackStage, specs)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, out)
	}
	for _, c := range out.Created {
		fmt.Fprintf(a.Stdout, "created %s:%s (%s) %s\n", c.Tracker, c.ID, c.Stage, c.Title)
	}
	return nil
}

// submitSpecs reads the tasks to create: the entries of --batch (a file, or stdin for "-"), or the one task the flags describe.
func submitSpecs(fs *flag.FlagSet, stdin io.Reader, batchFile, title, body, stage, labelsFlag string) ([]core.NewTaskSpec, error) {
	if batchFile != "" {
		var raw []byte
		var err error
		if batchFile == "-" {
			raw, err = io.ReadAll(stdin)
		} else {
			raw, err = os.ReadFile(batchFile)
		}
		if err != nil {
			return nil, fmt.Errorf("read --batch: %w", err)
		}
		var specs []core.NewTaskSpec
		if err := json.Unmarshal(raw, &specs); err != nil {
			return nil, fmt.Errorf("parse --batch: %w", err)
		}
		if len(specs) == 0 {
			return nil, &ExitError{Code: 2, Err: errors.New("--batch file contains no tasks")}
		}
		return specs, nil
	}
	t := strings.TrimSpace(title)
	if t == "" && fs.NArg() > 0 {
		t = strings.TrimSpace(strings.Join(fs.Args(), " "))
	}
	if t == "" {
		return nil, &ExitError{Code: 2, Err: errors.New("usage: factory task submit --title T [--body B] [--stage S] [--env E] [--tracker TR] [--labels a,b] OR --batch file.json")}
	}
	bodyText, err := readMaybeFile(body)
	if err != nil {
		return nil, err
	}
	var labels []string
	for _, l := range strings.Split(labelsFlag, ",") {
		if l = strings.TrimSpace(l); l != "" {
			labels = append(labels, l)
		}
	}
	return []core.NewTaskSpec{{Title: t, Body: bodyText, Stage: stage, Labels: labels}}, nil
}

// createTasks creates each task in the tracker and returns the views of the created tasks.
func createTasks(ctx context.Context, tr core.Tracker, creator core.TaskCreator, envSpec core.EnvironmentSpec, fallbackStage string, specs []core.NewTaskSpec) (SubmitResult, error) {
	out := SubmitResult{Created: make([]CreatedTaskView, 0, len(specs))}
	for _, spec := range specs {
		if spec.Stage == "" {
			spec.Stage = fallbackStage
		}
		if len(envSpec.Scope) > 0 {
			fields := core.CloneMap(spec.Fields)
			if fields == nil {
				fields = map[string]string{}
			}
			for k, v := range envSpec.Scope {
				if _, exists := fields[k]; !exists {
					fields[k] = v
				}
			}
			spec.Fields = fields
		}
		ref, err := creator.CreateTask(ctx, spec)
		if err != nil {
			return SubmitResult{}, err
		}
		view := CreatedTaskView{
			Tracker: ref.Tracker,
			ID:      ref.ID,
			Title:   spec.Title,
			Stage:   spec.Stage,
		}
		if facts, err := tr.ReadTask(ctx, ref); err == nil {
			view.URL = facts.URL
			if facts.Stage != "" {
				view.Stage = facts.Stage
			}
		}
		out.Created = append(out.Created, view)
	}
	return out, nil
}
