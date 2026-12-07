// Package cli implements the factory binary commands for both engine-driven
// orchestration (deploy/start/stop/undeploy/run) and agent-driven transitions
// (begin/outcome --apply/tick/mcp).
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

// ExitIneligible is returned by `factory begin` when the gate rejects the node on fresh facts.
const ExitIneligible = 10

// ExitError carries an explicit process exit code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// App holds CLI I/O streams and the plugin registry.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Reg    *core.Registry
}

// NewApp creates an App wired with all built-in plugins.
func NewApp(stdin io.Reader, stdout, stderr io.Writer) (*App, error) {
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		return nil, err
	}
	return &App{Stdin: stdin, Stdout: stdout, Stderr: stderr, Reg: reg}, nil
}

// Run parses global flags and dispatches one subcommand.
func (a *App) Run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("factory", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	dir := fs.String("C", ".", "factory definition directory")
	surfaceOverride := fs.String("surface", "", "override configured surface")
	jsonOut := fs.Bool("json", false, "output JSON where supported")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	rest := fs.Args()
	if len(rest) == 0 {
		a.printUsage()
		return nil
	}
	cmd, subArgs := rest[0], rest[1:]
	switch cmd {
	case "help", "-h", "--help":
		a.printUsage()
		return nil
	case "plugins":
		return a.cmdPlugins(*jsonOut)
	case "init":
		return a.cmdInit(*dir, subArgs)
	case "skills":
		return a.cmdSkills(*dir, subArgs)
	case "doctor":
		return a.cmdDoctor(*dir, *surfaceOverride, *jsonOut)
	case "deploy":
		return a.cmdDeploy(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "undeploy":
		return a.cmdUndeploy(ctx, *dir, *surfaceOverride, subArgs)
	case "start":
		return a.cmdStart(ctx, *dir, *surfaceOverride, subArgs)
	case "stop":
		return a.cmdStop(ctx, *dir, *surfaceOverride, subArgs)
	case "status":
		return a.cmdStatus(ctx, *dir, *surfaceOverride, *jsonOut)
	case "run":
		return a.cmdRun(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "begin":
		return a.cmdBegin(ctx, *dir, subArgs)
	case "outcome":
		return a.cmdOutcome(ctx, *dir, subArgs, *jsonOut)
	case "tick":
		return a.cmdTick(ctx, *dir, subArgs, *jsonOut)
	case "mcp":
		return a.cmdMCP(ctx, subArgs)
	case "ui":
		return a.cmdUI(ctx, *dir, subArgs)
	default:
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown command %q (run 'factory help')", cmd)}
	}
}

func (a *App) printUsage() {
	fmt.Fprintln(a.Stdout, `factory - pluggable event-driven software factory

Usage:
  factory [-C dir] [--surface name] [--json] <command> [args]

Lifecycle commands:
  deploy [--plan]                 Diff or apply surface setup and tracker stages
  undeploy [--purge]              Remove surface automations/workspaces (keeps logs unless --purge)
  start [--foreground] [dirs...]  Start the factory loop or enable Air automations
  stop [--now] [dirs...]          Stop the factory loop or pause Air automations
  status                          Show deployed/running state
  run <task> [--step] [--dry-run] [--env E] [--tracker T]
                                  Drive one task to a waiting or final stage

Agent & automation commands:
  begin --env E --task ID --node N [--tracker T]
                                  Verify node eligibility on fresh facts (exits 10 if ineligible)
  outcome <name> [flags]          Write FACTORY_OUT or apply verified transition (--apply)
  tick [--all | --env E --task ID] [--dry-run]
                                  Run one read -> decide -> apply tick or reconcile sweep
  mcp [--out dir]                 Serve stdio JSON-RPC MCP tools (factory_outcome, factory_status)

Setup & observability commands:
  init <name> [--tracker T] [--surface S] [--template minimal|multi-repo]
  doctor                          Validate definition, CEL rules, plugins, skills, prompts, env
  skills install --agent A        Install embedded engine skills for an agent harness
  ui [--addr 127.0.0.1:8765] [--all] [--export dir]
  plugins                         List all registered plugins and extension slots`)
}

func (a *App) cmdPlugins(jsonOut bool) error {
	info := map[string]any{
		"plugins":               a.Reg.ListPlugins(),
		"trackers":              a.Reg.ListTrackers(),
		"vcs":                   a.Reg.ListVCS(),
		"surfaces":              a.Reg.ListSurfaces(),
		"executors":             a.Reg.ListExecutors(),
		"agents":                a.Reg.ListAgents(),
		"effect_handlers":       a.Reg.ListEffectHandlers(),
		"notification_channels": notifications.ListChannels(a.Reg),
	}
	if jsonOut {
		return writeJSON(a.Stdout, info)
	}
	keys := []string{"plugins", "trackers", "vcs", "surfaces", "executors", "agents", "effect_handlers", "notification_channels"}
	for _, k := range keys {
		list, _ := info[k].([]string)
		fmt.Fprintf(a.Stdout, "%-22s %s\n", k+":", strings.Join(list, ", "))
	}
	return nil
}

func (a *App) cmdInit(dir string, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	tracker := fs.String("tracker", "markdown", "tracker adapter (markdown, sqlite, github-issues, youtrack)")
	surface := fs.String("surface", "local", "surface type (local, air)")
	tmpl := fs.String("template", "minimal", "template name (minimal, multi-repo)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory init <name> [--tracker T] [--surface S] [--template minimal|multi-repo]")}
	}
	name := fs.Arg(0)
	written, err := embedded.InitTemplate(*tmpl, dir, name, *tracker, *surface)
	if err != nil {
		return err
	}
	for _, p := range written {
		fmt.Fprintf(a.Stdout, "created %s\n", p)
	}
	return nil
}

func (a *App) cmdSkills(dir string, args []string) error {
	if len(args) == 0 || args[0] != "install" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory skills install --agent <claude|codex|pi|junie> [--dir path]")}
	}
	fs := flag.NewFlagSet("skills install", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	agentName := fs.String("agent", "claude", "target agent harness")
	dest := fs.String("dir", dir, "target directory")
	if err := fs.Parse(args[1:]); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	written, err := embedded.InstallSkills(*agentName, *dest)
	if err != nil {
		return err
	}
	for _, p := range written {
		fmt.Fprintf(a.Stdout, "installed %s\n", p)
	}
	return nil
}

func (a *App) resolveSurface(def core.Definition, override string) (core.Surface, string, error) {
	name := override
	if name == "" {
		name = def.Factory.Surface
	}
	if name == "" {
		name = "local"
	}
	sc, ok := def.Factory.Surfaces[name]
	if !ok {
		sc = core.SurfaceConfig{Type: name}
	}
	if sc.Type == "" {
		sc.Type = name
	}
	surf, err := a.Reg.NewSurface(name, sc)
	if err != nil {
		return nil, name, err
	}
	return surf, name, nil
}

func (a *App) cmdDeploy(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	planOnly := fs.Bool("plan", false, "print planned diff without writing")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def)
	if err != nil {
		return err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	if errs := core.ValidateAgainstRegistry(cw, a.Reg, surfName); len(errs) > 0 {
		return fmt.Errorf("validation failed: %w", errors.Join(errs...))
	}
	plan, err := surf.Plan(ctx, def)
	if err != nil {
		return err
	}
	if *planOnly {
		if jsonOut {
			return writeJSON(a.Stdout, plan)
		}
		printPlan(a.Stdout, plan)
		return nil
	}
	if err := surf.Apply(ctx, def, plan); err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, plan)
	}
	printPlan(a.Stdout, plan)
	fmt.Fprintf(a.Stdout, "deployed %s on surface %s\n", def.Factory.Name, surfName)
	return nil
}

func (a *App) cmdUndeploy(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("undeploy", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	purge := fs.Bool("purge", false, "also delete journal and logs")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	if err := surf.Remove(ctx, def, *purge); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "undeployed %s from surface %s\n", def.Factory.Name, surfName)
	return nil
}

func (a *App) cmdStart(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fg := fs.Bool("foreground", false, "keep loop attached to foreground")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	dirs := fs.Args()
	if len(dirs) == 0 {
		dirs = []string{dir}
	}
	sigCtx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	for _, d := range dirs {
		def, err := core.LoadDefinition(d)
		if err != nil {
			return err
		}
		surf, surfName, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		if err := surf.Start(sigCtx, def, core.StartOpts{Foreground: *fg}); err != nil {
			return err
		}
		fmt.Fprintf(a.Stdout, "started %s on surface %s\n", def.Factory.Name, surfName)
	}
	return nil
}

func (a *App) cmdStop(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	now := fs.Bool("now", false, "cancel active runs immediately")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	dirs := fs.Args()
	if len(dirs) == 0 {
		dirs = []string{dir}
	}
	for _, d := range dirs {
		def, err := core.LoadDefinition(d)
		if err != nil {
			return err
		}
		surf, surfName, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		if err := surf.Stop(ctx, def, *now); err != nil {
			return err
		}
		fmt.Fprintf(a.Stdout, "stopped %s on surface %s\n", def.Factory.Name, surfName)
	}
	return nil
}

func (a *App) cmdStatus(ctx context.Context, dir, surfaceOverride string, jsonOut bool) error {
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	st, err := surf.Status(ctx, def)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, st)
	}
	fmt.Fprintf(a.Stdout, "factory=%s surface=%s deployed=%t running=%t pid=%d active_runs=%d %s\n",
		def.Factory.Name, st.Surface, st.Deployed, st.Running, st.PID, st.ActiveRuns, st.Detail)
	return nil
}

func (a *App) cmdRun(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	step := fs.Bool("step", false, "run at most one node")
	dryRun := fs.Bool("dry-run", false, "print facts, matched rules, and effects without writing")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory run <task> [--step] [--dry-run] [--env E] [--tracker T]")}
	}
	ref := parseTaskRef(fs.Arg(0), *trackerName)
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	envResolved, trackerResolved := resolveEnvAndTracker(def, *envName, ref.Tracker)
	ref.Tracker = trackerResolved
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	res, err := surf.RunTask(ctx, def, ref, core.RunOpts{Step: *step, DryRun: *dryRun, Environment: envResolved})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	if res != nil {
		printTickResult(a.Stdout, res)
	}
	return nil
}

// cmdBegin checks fresh facts and confirms whether a node is eligible to start right now.
// Exits with ExitIneligible (10) if the gate rejects the node.
func (a *App) cmdBegin(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("begin", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	taskArg := fs.String("task", "", "task ID (or tracker:id)")
	trackerName := fs.String("tracker", "", "tracker name")
	nodeName := fs.String("node", "", "workflow node name")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if *taskArg == "" || *nodeName == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory begin --task ID --node NODE [--env ENV] [--tracker T]")}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def)
	if err != nil {
		return err
	}
	nodeSpec, ok := def.Workflow.Nodes[*nodeName]
	if !ok {
		return fmt.Errorf("unknown node %q", *nodeName)
	}
	ref := parseTaskRef(*taskArg, *trackerName)
	envResolved, trackerResolved := resolveEnvAndTracker(def, *envName, ref.Tracker)
	ref.Tracker = trackerResolved

	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return err
	}
	facts, err := eng.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}

	// Evaluate every trigger kind declared on this node against fresh facts.
	eligible := false
	triggers := append([]string(nil), nodeSpec.On...)
	if len(triggers) == 0 {
		triggers = []string{core.EventStageChanged}
	}
	for _, kind := range triggers {
		effs, _ := core.Decide(cw, facts, core.Event{
			Key:         core.EffectKey("begin", envResolved, ref.Tracker, ref.ID, *nodeName, kind),
			Kind:        kind,
			Environment: envResolved,
			Task:        ref,
		})
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart && fmt.Sprint(ef.Args["node"]) == *nodeName {
				eligible = true
				break
			}
		}
		if eligible {
			break
		}
	}

	out := map[string]any{
		"eligible":    eligible,
		"node":        *nodeName,
		"environment": envResolved,
		"task":        facts.Task,
		"pr":          facts.PR,
		"env":         facts.Env,
	}
	if err := writeJSON(a.Stdout, out); err != nil {
		return err
	}
	if !eligible {
		return &ExitError{Code: ExitIneligible, Err: fmt.Errorf("node %q is not eligible for %s in stage %q", *nodeName, ref, facts.Task.Stage)}
	}
	return nil
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// cmdOutcome writes FACTORY_OUT in orchestrated mode or directly applies a verified
// transition through Engine.Tick when --apply (or --task + --node without FACTORY_OUT) is given.
func (a *App) cmdOutcome(ctx context.Context, dir string, args []string, jsonOut bool) error {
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
	outDir := fs.String("out", os.Getenv("FACTORY_OUT"), "FACTORY_OUT directory")
	applyNow := fs.Bool("apply", false, "apply verified transition directly via Engine.Tick (agent-driven CLI mode)")
	dryRun := fs.Bool("dry-run", false, "preview --apply effects without writing")
	envName := fs.String("env", "", "environment name (for --apply)")
	taskArg := fs.String("task", "", "task ID (for --apply)")
	trackerName := fs.String("tracker", "", "tracker name (for --apply)")
	var lessonsFlag stringSliceFlag
	fs.Var(&lessonsFlag, "lesson", "repeatable lesson as scope:target:text")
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
		Node:         *nodeName,
		Outcome:      fs.Arg(0),
		Note:         noteText,
		Summary:      *summary,
		Reason:       *reason,
		Verdict:      *verdict,
		Questions:    *questions,
		Walkthrough:  *walkthrough,
		Message:      *message,
		FailingCheck: *failingCheck,
		SizeEstimate: *sizeEstimate,
	}
	if *reviewers != "" {
		for _, r := range strings.Split(*reviewers, ",") {
			if r = strings.TrimSpace(r); r != "" {
				rep.Reviewers = append(rep.Reviewers, r)
			}
		}
	}
	for _, raw := range lessonsFlag {
		parts := strings.SplitN(raw, ":", 3)
		if len(parts) == 3 {
			rep.Lessons = append(rep.Lessons, core.Lesson{Scope: parts[0], Target: parts[1], Text: parts[2]})
		} else {
			rep.Lessons = append(rep.Lessons, core.Lesson{Scope: "project", Text: raw})
		}
	}

	shouldApply := *applyNow || (*outDir == "" && *taskArg != "")
	if *outDir != "" {
		if err := runtime.WriteOutcome(*outDir, rep); err != nil {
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

	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def)
	if err != nil {
		return err
	}
	ref := parseTaskRef(*taskArg, *trackerName)
	envResolved, trackerResolved := resolveEnvAndTracker(def, *envName, ref.Tracker)
	ref.Tracker = trackerResolved

	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return err
	}
	runFacts := &core.RunFacts{
		Node:         rep.Node,
		Outcome:      rep.Outcome,
		Note:         rep.Note,
		Summary:      rep.Summary,
		Reason:       rep.Reason,
		Verdict:      rep.Verdict,
		Questions:    rep.Questions,
		Walkthrough:  rep.Walkthrough,
		Message:      rep.Message,
		FailingCheck: rep.FailingCheck,
		SizeEstimate: rep.SizeEstimate,
		Reviewers:    rep.Reviewers,
		Children:     rep.Children,
		Lessons:      rep.Lessons,
	}
	ev := core.Event{
		Key:         core.EffectKey("outcome", envResolved, ref.Tracker, ref.ID, rep.Node, rep.Outcome),
		Kind:        core.EventRunFinished,
		Environment: envResolved,
		Task:        ref,
		Data:        map[string]any{"node": rep.Node, "outcome": rep.Outcome},
	}
	res, err := eng.Tick(ctx, ev, runFacts, *dryRun)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	printTickResult(a.Stdout, res)
	return nil
}

func (a *App) cmdTick(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("tick", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	all := fs.Bool("all", false, "reconcile all active tasks across all environments")
	envName := fs.String("env", "", "environment name")
	taskArg := fs.String("task", "", "task ID")
	trackerName := fs.String("tracker", "", "tracker name")
	eventKind := fs.String("event", core.EventScheduleTick, "event kind")
	dryRun := fs.Bool("dry-run", false, "decide without applying effects")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def)
	if err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return err
	}
	if *all {
		results, err := eng.ReconcileAll(ctx, *dryRun)
		if err != nil {
			return err
		}
		if jsonOut {
			return writeJSON(a.Stdout, results)
		}
		if len(results) == 0 {
			fmt.Fprintln(a.Stdout, "reconcile: no actions")
			return nil
		}
		for _, r := range results {
			printTickResult(a.Stdout, r)
		}
		return nil
	}
	if *taskArg == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory tick --all [--dry-run] OR factory tick --task ID [--env E] [--dry-run]")}
	}
	ref := parseTaskRef(*taskArg, *trackerName)
	envResolved, trackerResolved := resolveEnvAndTracker(def, *envName, ref.Tracker)
	ref.Tracker = trackerResolved
	res, err := eng.Tick(ctx, core.Event{
		Key:         core.EffectKey("tick", envResolved, ref.Tracker, ref.ID, *eventKind),
		Kind:        *eventKind,
		Environment: envResolved,
		Task:        ref,
	}, nil, *dryRun)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	printTickResult(a.Stdout, res)
	return nil
}

func (a *App) cmdMCP(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	outDir := fs.String("out", os.Getenv("FACTORY_OUT"), "FACTORY_OUT directory")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	statusFn := func() (any, error) {
		return map[string]any{
			"run_id": os.Getenv("FACTORY_RUN_ID"),
			"node":   os.Getenv("FACTORY_NODE"),
			"out":    *outDir,
		}, nil
	}
	return runtime.ServeStdioMCP(ctx, a.Stdin, a.Stdout, *outDir, statusFn)
}

func (a *App) cmdUI(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	addr := fs.String("addr", "127.0.0.1:8765", "HTTP listen address")
	all := fs.Bool("all", false, "include all factories with state on this machine")
	exportDir := fs.String("export", "", "export a static snapshot to dir and exit")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def)
	if err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return err
	}
	opts := ui.Options{Engine: eng}
	if sd, err := state.NewStateDir(def.Factory.Name); err == nil {
		opts.StateDir = sd
		if _, err := os.Stat(sd.JournalPath()); err == nil {
			if j, err := state.OpenJournal(sd.JournalPath()); err == nil {
				defer j.Close()
				opts.Journal = j
			}
		}
	}
	if *all {
		if base, err := state.BaseDir(); err == nil {
			opts.FactoriesBaseDir = base
		}
	}
	srv := ui.NewServer(opts)
	if *exportDir != "" {
		if err := srv.Export(ctx, *exportDir); err != nil {
			return err
		}
		fmt.Fprintf(a.Stdout, "exported snapshot to %s\n", *exportDir)
		return nil
	}
	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler()}
	go func() {
		<-ctx.Done()
		_ = httpSrv.Close()
	}()
	fmt.Fprintf(a.Stdout, "serving progress UI at http://%s\n", *addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func parseTaskRef(raw, trackerOverride string) core.TaskRef {
	if trackerOverride != "" {
		return core.TaskRef{Tracker: trackerOverride, ID: raw}
	}
	if t, id, ok := strings.Cut(raw, ":"); ok {
		return core.TaskRef{Tracker: t, ID: id}
	}
	return core.TaskRef{ID: raw}
}

func resolveEnvAndTracker(def core.Definition, envName, trackerName string) (string, string) {
	if envName != "" {
		if env, ok := def.Factory.Environments[envName]; ok && trackerName == "" {
			trackerName = env.Tracker
		}
		return envName, trackerName
	}
	names := make([]string, 0, len(def.Factory.Environments))
	for k := range def.Factory.Environments {
		names = append(names, k)
	}
	sort.Strings(names)
	if trackerName != "" {
		for _, n := range names {
			if def.Factory.Environments[n].Tracker == trackerName {
				return n, trackerName
			}
		}
	}
	if len(names) > 0 {
		n := names[0]
		if trackerName == "" {
			trackerName = def.Factory.Environments[n].Tracker
		}
		return n, trackerName
	}
	if trackerName == "" {
		tNames := make([]string, 0, len(def.Factory.Trackers))
		for k := range def.Factory.Trackers {
			tNames = append(tNames, k)
		}
		sort.Strings(tNames)
		if len(tNames) > 0 {
			trackerName = tNames[0]
		}
	}
	return "", trackerName
}

func readMaybeFile(v string) (string, error) {
	if strings.HasPrefix(v, "@") {
		b, err := os.ReadFile(strings.TrimPrefix(v, "@"))
		if err != nil {
			return "", fmt.Errorf("read %s: %w", v, err)
		}
		return string(b), nil
	}
	return v, nil
}

// parseFlagsFlexible allows flags to appear before or after positional arguments (e.g. `run T-1 --dry-run`).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flags = append(flags, arg)
			if !strings.Contains(arg, "=") {
				name := strings.TrimLeft(arg, "-")
				f := fs.Lookup(name)
				isBool := false
				if f != nil {
					if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
						isBool = true
					}
				}
				if f != nil && !isBool && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
		} else {
			pos = append(pos, arg)
		}
	}
	return fs.Parse(append(flags, pos...))
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printPlan(w io.Writer, plan core.Plan) {
	fmt.Fprintf(w, "plan (%s):\n", plan.Surface)
	for _, it := range plan.Items {
		fmt.Fprintf(w, "  %-6s %-14s %s %s\n", it.Action, it.Kind, it.Name, it.Detail)
	}
}

func printTickResult(w io.Writer, res *core.TickResult) {
	mode := "applied"
	if res.DryRun {
		mode = "dry-run"
	}
	fmt.Fprintf(w, "task=%s env=%s stage=%s (%s: %d/%d effects)\n",
		res.Event.Task, res.Event.Environment, res.Facts.Task.Stage, mode, res.Applied, len(res.Effects))
	for _, tr := range res.Traces {
		if tr.Matched {
			fmt.Fprintf(w, "  matched rule: %s\n", tr.RuleID)
		}
	}
	for _, ef := range res.Effects {
		fmt.Fprintf(w, "  effect: %s key=%s target=%s:%s args=%v\n", ef.Kind, ef.Key, ef.Target.Kind, ef.Target.ID, ef.Args)
	}
}
