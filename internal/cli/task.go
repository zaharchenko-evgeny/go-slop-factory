package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const localLeaseLabel = "factory:local"

// CreatedTaskView is one item in `factory task submit --json`.
type CreatedTaskView struct {
	Tracker string `json:"tracker"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Stage   string `json:"stage"`
	URL     string `json:"url,omitempty"`
}

// SubmitResult is the JSON payload of `factory task submit`.
type SubmitResult struct {
	Created []CreatedTaskView `json:"created"`
}

// TaskShowView extends ui.TaskDetail with git branch and local checkout path.
type TaskShowView struct {
	ui.TaskDetail
	Branch  string `json:"branch,omitempty"`
	WorkDir string `json:"work_dir,omitempty"`
}

// LocalCheckout is the JSON payload of `factory task open`.
type LocalCheckout struct {
	Factory      string            `json:"factory"`
	Environment  string            `json:"environment"`
	Task         core.TaskFacts    `json:"task"`
	PR           *vcs.PRFacts      `json:"pr,omitempty"`
	RootDir      string            `json:"root_dir"`
	WorkDir      string            `json:"work_dir"`
	RepoDirs     map[string]string `json:"repo_dirs"`
	Branch       string            `json:"branch"`
	EligibleNode string            `json:"eligible_node,omitempty"`
	Outcomes     []string          `json:"outcomes,omitempty"`
	LeaseID      string            `json:"lease_id"`
}

// HandbackResult is the JSON payload of `factory task handback`.
type HandbackResult struct {
	Released bool             `json:"released"`
	Pushed   bool             `json:"pushed,omitempty"`
	HeadSHA  string           `json:"head_sha,omitempty"`
	Tick     *core.TickResult `json:"tick,omitempty"`
	Queued   bool             `json:"queued,omitempty"`
}

func (a *App) cmdTask(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	if len(args) == 0 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task <submit|attach|list|show|open|handback> [args]")}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "submit":
		return a.cmdTaskSubmit(ctx, dir, surfaceOverride, rest, jsonOut)
	case "attach":
		return a.cmdTaskAttach(ctx, dir, surfaceOverride, rest, jsonOut)
	case "list":
		return a.cmdTaskList(ctx, dir, surfaceOverride, rest, jsonOut)
	case "show":
		return a.cmdTaskShow(ctx, dir, surfaceOverride, rest, jsonOut)
	case "open":
		return a.cmdTaskOpen(ctx, dir, surfaceOverride, rest, jsonOut)
	case "handback":
		return a.cmdTaskHandback(ctx, dir, surfaceOverride, rest, jsonOut)
	default:
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown task subcommand %q (want submit, attach, list, show, open, handback)", sub)}
	}
}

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
			return names[0], def.Factory.Environments[names[0]], trackerName, nil
		}
		return "", core.EnvironmentSpec{}, trackerName, nil
	}
	names := make([]string, 0, len(def.Factory.Environments))
	for n := range def.Factory.Environments {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > 0 {
		env := def.Factory.Environments[names[0]]
		return names[0], env, env.Tracker, nil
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
	batchFile := fs.String("batch", "", "path to JSON array of tasks to submit")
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

	var specs []core.NewTaskSpec
	if *batchFile != "" {
		raw, err := os.ReadFile(*batchFile)
		if err != nil {
			return fmt.Errorf("read --batch: %w", err)
		}
		if err := json.Unmarshal(raw, &specs); err != nil {
			return fmt.Errorf("parse --batch: %w", err)
		}
		if len(specs) == 0 {
			return &ExitError{Code: 2, Err: errors.New("--batch file contains no tasks")}
		}
	} else {
		t := strings.TrimSpace(*title)
		if t == "" && fs.NArg() > 0 {
			t = strings.TrimSpace(strings.Join(fs.Args(), " "))
		}
		if t == "" {
			return &ExitError{Code: 2, Err: errors.New("usage: factory task submit --title T [--body B] [--stage S] [--env E] [--tracker TR] [--labels a,b] OR --batch file.json")}
		}
		bodyText, err := readMaybeFile(*body)
		if err != nil {
			return err
		}
		var labels []string
		for _, l := range strings.Split(*labelsFlag, ",") {
			if l = strings.TrimSpace(l); l != "" {
				labels = append(labels, l)
			}
		}
		specs = append(specs, core.NewTaskSpec{
			Title:  t,
			Body:   bodyText,
			Stage:  *stage,
			Labels: labels,
		})
	}

	fallbackStage := *stage
	if fallbackStage == "" {
		fallbackStage = defaultEntryStage(f.Def.Workflow)
	}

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
			return err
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
	if jsonOut {
		return writeJSON(a.Stdout, out)
	}
	for _, c := range out.Created {
		fmt.Fprintf(a.Stdout, "created %s:%s (%s) %s\n", c.Tracker, c.ID, c.Stage, c.Title)
	}
	return nil
}

func (a *App) cmdTaskAttach(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task attach", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	stage := fs.String("stage", "", "stage to set on the attached task")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task attach <ref> [--stage S] [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	tr, _ := f.Engine.Tracker(ref.Tracker)
	facts, err := tr.ReadTask(ctx, ref)
	if err != nil {
		return err
	}
	surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
	if err != nil {
		return err
	}
	nonce := fmt.Sprint(time.Now().UTC().UnixNano())
	envSpec := f.Def.Factory.Environments[envResolved]
	scopeKeys := make([]string, 0, len(envSpec.Scope))
	for k := range envSpec.Scope {
		scopeKeys = append(scopeKeys, k)
	}
	sort.Strings(scopeKeys)
	for _, k := range scopeKeys {
		v := envSpec.Scope[k]
		if facts.Fields[k] != v {
			ev := core.Event{
				Key:         core.EffectKey("attach.field", ref.Tracker, ref.ID, k, v, nonce),
				Kind:        trackerkit.EventFieldSetRequested,
				Environment: envResolved,
				Task:        ref,
				At:          time.Now().UTC(),
				Data:        map[string]any{"field": k, "value": v},
			}
			if _, err := surf.Submit(ctx, f.Def, core.Delivery{Event: ev}); err != nil {
				return fmt.Errorf("apply scope %s=%s: %w", k, v, err)
			}
		}
	}
	wantStage := *stage
	if wantStage == "" && facts.Stage == "" {
		wantStage = defaultEntryStage(f.Def.Workflow)
	}
	if wantStage != "" && facts.Stage != wantStage {
		ev := core.Event{
			Key:         core.EffectKey("attach.stage", ref.Tracker, ref.ID, wantStage, nonce),
			Kind:        trackerkit.EventStageSetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": wantStage},
		}
		if _, err := surf.Submit(ctx, f.Def, core.Delivery{Event: ev}); err != nil {
			return fmt.Errorf("set stage %q: %w", wantStage, err)
		}
	}
	facts, err = tr.ReadTask(ctx, ref)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, facts)
	}
	fmt.Fprintf(a.Stdout, "attached %s:%s stage=%s %s\n", facts.Tracker, facts.ID, facts.Stage, facts.Title)
	return nil
}

func (a *App) cmdTaskList(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task list", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envFilter := fs.String("env", "", "filter by environment")
	stageFilter := fs.String("stage", "", "filter by stage")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	tasks, err := f.Reader().Tasks(ctx)
	if err != nil {
		return err
	}
	filtered := ui.FilterTasks(tasks, *envFilter, *stageFilter)
	if jsonOut {
		return writeJSON(a.Stdout, filtered)
	}
	for _, g := range filtered.Stages {
		if len(g.Tasks) == 0 {
			continue
		}
		fmt.Fprintf(a.Stdout, "[%s] (%d)\n", g.Stage, len(g.Tasks))
		for _, t := range g.Tasks {
			fmt.Fprintf(a.Stdout, "  %s:%s (%s) %s\n", t.Tracker, t.ID, t.Environment, t.Title)
		}
	}
	return nil
}

func (a *App) cmdTaskShow(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task show", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task show <ref> [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	detail, err := f.Reader().TaskDetail(ctx, ref.Tracker, ref.ID)
	if err != nil {
		return err
	}
	view := TaskShowView{TaskDetail: detail}
	envSpec := f.Def.Factory.Environments[envResolved]
	if writeRepo, ok := envSpec.WriteRepo(); ok {
		view.Branch = core.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, detail.Task)
		if f.StateDir != nil {
			if lease, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok && lease.WorkDir != "" {
				view.WorkDir = lease.WorkDir
			} else if f.Workspaces != nil {
				candidate := filepath.Join(f.Workspaces.RunRoot(f.Def.Factory.Name, f.Workspaces.LocalRunID(ref.ID)), writeRepo.Name)
				if st, err := os.Stat(candidate); err == nil && st.IsDir() {
					view.WorkDir = candidate
				}
			}
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, view)
	}
	fmt.Fprintf(a.Stdout, "%s:%s stage=%s branch=%s %s\n", view.Task.Tracker, view.Task.ID, view.Task.Stage, view.Branch, view.Task.Title)
	return nil
}

func probeEligibleNode(cw *core.CompiledWorkflow, envName string, ref core.TaskRef, facts core.Facts) (string, []string) {
	for _, ev := range core.ProbeEvents(cw, envName, ref, facts.Task.Stage, "local-open") {
		effs, _ := core.Decide(cw, facts, ev)
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart {
				nodeName := fmt.Sprint(ef.Args["node"])
				if desc, err := core.DescribeNode(cw, nodeName); err == nil {
					names := make([]string, 0, len(desc.Outcomes))
					for _, o := range desc.Outcomes {
						names = append(names, o.Name)
					}
					return nodeName, names
				}
				return nodeName, nil
			}
		}
	}
	return "", nil
}

func (a *App) cmdTaskOpen(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task open", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task open <ref> [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	if f.StateDir == nil || f.Workspaces == nil {
		return errors.New("cannot resolve local state directory for checkout")
	}
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	// Refuse to open while an automated engine run is currently executing on this task.
	if f.Journal != nil {
		if active, err := f.Journal.ListActiveRuns(ctx); err == nil {
			for _, r := range active {
				if r.Tracker == ref.Tracker && r.TaskID == ref.ID {
					return fmt.Errorf("task %s already has an active engine run (%s)", ref, r.RunID)
				}
			}
		}
	}
	facts, err := f.Engine.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}
	envSpec := f.Def.Factory.Environments[envResolved]

	// If an active lease already holds an existing checkout on disk, return it untouched so
	// Prepare never wipes uncommitted work when the environment's repo list changed.
	if existing, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok && existing.WorkDir != "" {
		if st, serr := os.Stat(existing.WorkDir); serr == nil && st.IsDir() {
			nodeName, outcomes := probeEligibleNode(f.Workflow, envResolved, ref, facts)
			out := LocalCheckout{
				Factory:      f.Def.Factory.Name,
				Environment:  existing.Environment,
				Task:         facts.Task,
				PR:           vcs.PRFromFacts(facts),
				RootDir:      existing.RootDir,
				WorkDir:      existing.WorkDir,
				RepoDirs:     existing.RepoDirs,
				Branch:       existing.Branch,
				EligibleNode: nodeName,
				Outcomes:     outcomes,
				LeaseID:      existing.LeaseID,
			}
			if jsonOut {
				return writeJSON(a.Stdout, out)
			}
			fmt.Fprintf(a.Stdout, "opened %s:%s at %s (branch %s, lease %s)\n", ref.Tracker, ref.ID, existing.WorkDir, existing.Branch, existing.LeaseID)
			return nil
		}
	}

	branch := ""
	if _, hasWrite := envSpec.WriteRepo(); hasWrite {
		branch = core.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, facts.Task)
	}
	ws, err := f.Workspaces.PrepareLocal(ctx, f.Def.Factory.Name, envSpec, ref.ID, branch)
	if err != nil {
		return err
	}
	lease, err := f.StateDir.AcquireLease(statekit.Lease{
		Factory:     f.Def.Factory.Name,
		Environment: envResolved,
		Tracker:     ref.Tracker,
		TaskID:      ref.ID,
		RootDir:     ws.RootDir,
		WorkDir:     ws.WorkDir,
		RepoDirs:    ws.RepoDirs,
		Branch:      branch,
	})
	if err != nil {
		return fmt.Errorf("acquire local lease: %w", err)
	}
	if surf, _, err := a.resolveSurface(f.Def, surfaceOverride); err == nil {
		_, _ = surf.Submit(ctx, f.Def, core.Delivery{Event: core.Event{
			Key:         core.EffectKey("local.lease.set", ref.Tracker, ref.ID, lease.LeaseID),
			Kind:        trackerkit.EventLabelSetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": localLeaseLabel},
		}})
	}
	nodeName, outcomes := probeEligibleNode(f.Workflow, envResolved, ref, facts)
	out := LocalCheckout{
		Factory:      f.Def.Factory.Name,
		Environment:  envResolved,
		Task:         facts.Task,
		PR:           vcs.PRFromFacts(facts),
		RootDir:      ws.RootDir,
		WorkDir:      ws.WorkDir,
		RepoDirs:     ws.RepoDirs,
		Branch:       branch,
		EligibleNode: nodeName,
		Outcomes:     outcomes,
		LeaseID:      lease.LeaseID,
	}
	if jsonOut {
		return writeJSON(a.Stdout, out)
	}
	fmt.Fprintf(a.Stdout, "opened %s:%s at %s (branch %s, lease %s)\n", ref.Tracker, ref.ID, ws.WorkDir, branch, lease.LeaseID)
	return nil
}

func (a *App) cmdTaskHandback(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task handback", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	outcome := fs.String("outcome", "", "optional workflow outcome to apply on handback")
	note := fs.String("note", "", "optional note for the outcome")
	nodeName := fs.String("node", "", "workflow node name for --outcome (probed if omitted)")
	push := fs.Bool("push", false, "verify git hygiene and push branch before handback")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task handback <ref> [--outcome O] [--note N] [--push] [--node N] [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	facts, err := f.Engine.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}

	// Validate outcome upfront before pushing or mutating lease state.
	targetNode := ""
	if *outcome != "" {
		targetNode = *nodeName
		if targetNode == "" {
			targetNode, _ = probeEligibleNode(f.Workflow, envResolved, ref, facts)
		}
		if targetNode == "" {
			return errors.New("--outcome requires an eligible workflow node or explicit --node")
		}
		if err := core.ValidateOutcome(f.Workflow, targetNode, *outcome); err != nil {
			return err
		}
	}

	envSpec := f.Def.Factory.Environments[envResolved]
	res := HandbackResult{}

	// Prefer paths recorded on the active lease so handback works even if --surface changed.
	var lease statekit.Lease
	hasLease := false
	if f.StateDir != nil {
		if l, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok {
			lease = l
			hasLease = true
		}
	}
	writeRepo, hasWrite := envSpec.WriteRepo()
	var ws core.Workspace
	if f.Workspaces != nil {
		localID := f.Workspaces.LocalRunID(ref.ID)
		rootDir := f.Workspaces.RunRoot(f.Def.Factory.Name, localID)
		repoDirs := map[string]string{}
		if hasLease && lease.RootDir != "" {
			rootDir = lease.RootDir
		}
		if hasLease && len(lease.RepoDirs) > 0 {
			for k, v := range lease.RepoDirs {
				repoDirs[k] = v
			}
		} else {
			for _, r := range envSpec.Repos {
				repoDirs[r.Name] = filepath.Join(rootDir, r.Name)
			}
		}
		ws = core.Workspace{
			RunID:     localID,
			RootDir:   rootDir,
			WriteRepo: writeRepo.Name,
			RepoDirs:  repoDirs,
		}
		if hasLease && lease.WorkDir != "" {
			ws.WorkDir = lease.WorkDir
		} else if hasWrite {
			ws.WorkDir = repoDirs[writeRepo.Name]
		}
	}

	if *push {
		if !hasWrite {
			return errors.New("--push requested on read-only environment")
		}
		if f.Workspaces == nil {
			return errors.New("cannot resolve workspace manager for --push")
		}
		branch := lease.Branch
		if branch == "" {
			branch = core.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, facts.Task)
		}
		sha, err := f.Workspaces.PushLocal(ctx, ws, branch)
		if err != nil {
			return err
		}
		res.Pushed = true
		res.HeadSHA = sha
	}

	// Free the branch held by the local checkout so automated daemon runs can use it again.
	if f.Workspaces != nil && ws.RootDir != "" {
		if err := f.Workspaces.ReleaseLocal(ctx, ws); err != nil {
			return fmt.Errorf("release local checkout: %w", err)
		}
	}

	if f.StateDir != nil {
		released, err := f.StateDir.ReleaseLease(ref.Tracker, ref.ID)
		if err != nil {
			return fmt.Errorf("release local lease: %w", err)
		}
		res.Released = released
	}
	if surf, _, err := a.resolveSurface(f.Def, surfaceOverride); err == nil {
		nonce := lease.LeaseID
		if nonce == "" {
			nonce = fmt.Sprint(time.Now().UTC().UnixNano())
		}
		_, _ = surf.Submit(ctx, f.Def, core.Delivery{Event: core.Event{
			Key:         core.EffectKey("local.lease.unset", ref.Tracker, ref.ID, nonce),
			Kind:        trackerkit.EventLabelUnsetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": localLeaseLabel},
		}})
	}

	if *outcome != "" {
		surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
		if err != nil {
			return err
		}
		rep := core.OutcomeReport{Node: targetNode, Outcome: *outcome, Note: *note}
		sub, err := surf.Submit(ctx, f.Def, core.OutcomeDelivery(envResolved, ref, rep, time.Now().UTC()))
		if err != nil {
			return err
		}
		res.Tick, res.Queued = sub.Tick, sub.Queued
	}

	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	fmt.Fprintf(a.Stdout, "handed back %s:%s (released=%t pushed=%t)\n", ref.Tracker, ref.ID, res.Released, res.Pushed)
	return nil
}
