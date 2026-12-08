// Package cli implements the factory binary commands for both engine-driven
// orchestration (deploy/start/stop/undeploy/run) and agent-driven transitions
// (begin/outcome --apply/tick/mcp).
package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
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

// NewApp creates an App wired with all built-in plugins, then the extra plugins in order.
func NewApp(stdin io.Reader, stdout, stderr io.Writer, extra ...core.Plugin) (*App, error) {
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		return nil, err
	}
	for _, p := range extra {
		if err := reg.Register(p); err != nil {
			return nil, err
		}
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
		return a.cmdPlugins(subArgs, *jsonOut)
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
	case "halt":
		return a.cmdHalt(*dir, *surfaceOverride, subArgs, *jsonOut)
	case "resume":
		return a.cmdResume(*dir, *surfaceOverride, *jsonOut)
	case "status":
		return a.cmdStatus(ctx, *dir, *surfaceOverride, *jsonOut)
	case "overview":
		return a.cmdOverview(ctx, *dir, *surfaceOverride, *jsonOut)
	case "registry":
		return a.cmdRegistry(subArgs, *jsonOut)
	case "task":
		return a.cmdTask(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "run":
		return a.cmdRun(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "trigger":
		return a.cmdTrigger(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "begin":
		return a.cmdBegin(ctx, *dir, *surfaceOverride, subArgs)
	case "describe":
		return a.cmdDescribe(*dir, subArgs, *jsonOut)
	case "outcome":
		return a.cmdOutcome(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "tick":
		return a.cmdTick(ctx, *dir, *surfaceOverride, subArgs, *jsonOut)
	case "reconcile": // alias for `tick --all`
		return a.cmdTick(ctx, *dir, *surfaceOverride, append([]string{"--all"}, subArgs...), *jsonOut)
	case "replay":
		return a.cmdReplay(ctx, *dir, subArgs, *jsonOut)
	case "mcp":
		return a.cmdMCP(ctx, subArgs)
	case "ui":
		return a.cmdUI(ctx, *dir, subArgs)
	case "analyze":
		return a.cmdAnalyze(ctx, *dir, subArgs, *jsonOut)
	case "eval":
		return a.cmdEval(ctx, *dir, subArgs, *jsonOut)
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
  halt [--reason R] [--by U]      Activate kill switch to freeze outbound mutations
  resume                          Clear kill switch and allow outbound mutations
  status                          Show deployed/running state
  overview                        Show status and tasks across all registered factories
  registry <list|add|remove>      Manage the local factory registry
  task <submit|attach|list|show|open|handback> [args]
                                  Submit, inspect, open locally, and hand back tasks
  run <task> [--step] [--dry-run] [--env E] [--tracker T]
                                  Drive one task to a waiting or final stage
  trigger <webhook> [--payload JSON] [--url U] [--local] [--token-env V] [--env E] [--dry-run]
                                  POST a configured webhook to U (or FACTORY_WEBHOOK_URL); without a URL
                                  or with --local, process it locally (run.start is reported, not launched)

Agent & automation commands:
  begin --node N [--task ID] [--env E] [--tracker T]
                                  (--task may be omitted for schedule, webhook and after: nodes)
                                  Verify node eligibility, branch, and valid outcomes (exits 10 if ineligible)
  describe [--node N | N]         Print a node's possible outcomes, effects, guards, and CLI flags
  outcome <name> [flags]          Write FACTORY_OUT or apply verified transition (--apply)
  tick [--all | --env E --task ID | --env E --node N] [--dry-run]
                                  Run one read -> decide -> apply tick, node sweep or reconcile sweep
  reconcile [--dry-run]           Alias for tick --all
  mcp [--out dir]                 Serve stdio JSON-RPC MCP tools (factory_outcome, factory_status)

Setup & observability commands:
  init <name> [--tracker T] [--surface S] [--template minimal|multi-repo]
  doctor                          Validate definition, CEL rules, plugins, skills, prompts, env
  skills install --agent A        Install embedded engine skills for an agent harness
  ui [--addr 127.0.0.1:8765] [--all] [--export dir]
  analyze [--window 7d] [--telemetry path] [--prometheus url]
                                  Aggregate run and telemetry stats and suggest improvements
  eval <export|run|compare> [args]
                                  Run optional evaluation plugin (disabled by default unless enabled)
  replay [--db path] [--since 168h] [--limit N]
                                  Replay recorded decisions against the current workflow and show diffs
  plugins [<kind> [name] | core [topic]]
                                  List plugins; show a provider's config guide or a core config guide`)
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
	a.maybeRegisterDir(dir)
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
	name, sc := resolveSurfaceConfig(def, override)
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
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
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
	_ = a.registerDefinition(def)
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
	def, err := plugins.LoadDefinition(dir)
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
		def, err := plugins.LoadDefinition(d)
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
		def, err := plugins.LoadDefinition(d)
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

func requireLocalSurface(def core.Definition, surfaceOverride, cmd string) error {
	name, sc := resolveSurfaceConfig(def, surfaceOverride)
	if sc.Type != "" && sc.Type != "local" {
		return fmt.Errorf("%s only applies to local surfaces (surface %q has type %q); use 'factory stop' to pause remote automations", cmd, name, sc.Type)
	}
	return nil
}

func (a *App) cmdHalt(dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("halt", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	reason := fs.String("reason", "", "reason for activating kill switch")
	by := fs.String("by", "", "person or automation activating kill switch")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	if err := requireLocalSurface(def, surfaceOverride, "halt"); err != nil {
		return err
	}
	sd, err := state.NewStateDir(def.Factory.Name)
	if err != nil {
		return err
	}
	st := core.HaltState{Halted: true, Reason: *reason, By: *by}
	if err := sd.WriteHalt(st); err != nil {
		return err
	}
	st, err = sd.ReadHalt()
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, st)
	}
	fmt.Fprintf(a.Stdout, "halted %s (%s)\n", def.Factory.Name, st.Reason)
	return nil
}

func (a *App) cmdResume(dir, surfaceOverride string, jsonOut bool) error {
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	if err := requireLocalSurface(def, surfaceOverride, "resume"); err != nil {
		return err
	}
	sd, err := state.NewStateDir(def.Factory.Name)
	if err != nil {
		return err
	}
	if err := sd.ClearHalt(); err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, core.HaltState{Halted: false})
	}
	fmt.Fprintf(a.Stdout, "resumed %s\n", def.Factory.Name)
	return nil
}

func (a *App) cmdReplay(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	dbPath := fs.String("db", "", "path to decisions SQLite store")
	sinceDur := fs.Duration("since", 0, "replay decisions within this lookback duration (e.g. 168h)")
	limit := fs.Int("limit", 0, "maximum number of decisions to replay (0 = all)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	path := *dbPath
	if path == "" {
		path = resolveDecisionsPath(def)
	}
	openStore, ok := core.LookupSlot[core.DecisionStoreOpener](a.Reg, core.DecisionStoreSlot, "decisions")
	if !ok {
		return errors.New("decisions observer store is not registered")
	}
	store, err := openStore(path)
	if err != nil {
		return err
	}
	defer store.Close(ctx)
	var since time.Time
	if *sinceDur > 0 {
		since = time.Now().UTC().Add(-*sinceDur)
	}
	records, err := store.List(ctx, since, *limit)
	if err != nil {
		return err
	}
	diffs := core.ReplayDecisions(cw, records)
	if jsonOut {
		return writeJSON(a.Stdout, map[string]any{
			"replayed": len(records),
			"changed":  len(diffs),
			"diffs":    diffs,
		})
	}
	fmt.Fprintf(a.Stdout, "replayed=%d changed=%d\n", len(records), len(diffs))
	for _, d := range diffs {
		fmt.Fprintf(a.Stdout, "  #%d task=%s event=%s old=%v new=%v\n", d.Seq, d.Task, d.EventKind, d.OldEffects, d.NewEffects)
	}
	return nil
}

// openEngine constructs an Engine with consistent surface-aware Observer, CheckHalt, and RunStatsProvider wiring.
func (a *App) openEngine(def core.Definition, cw *core.CompiledWorkflow, surfaceOverride string) (*core.Engine, func(), error) {
	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return nil, nil, err
	}
	obs, err := core.OpenObserver(def, a.Reg)
	if err != nil {
		return nil, nil, err
	}
	eng.Observer = obs
	var rsCloser io.Closer
	cleanup := func() {
		if rsCloser != nil {
			_ = rsCloser.Close()
		}
		_ = eng.Close()
		_ = obs.Close(context.Background())
	}

	_, sc := resolveSurfaceConfig(def, surfaceOverride)
	var sk struct {
		ProjectID string         `yaml:"project_id,omitempty"`
		Extra     map[string]any `yaml:"extra,omitempty"`
	}
	_ = sc.Decode(&sk)
	if sc.Type == "" || sc.Type == "local" {
		if sd, serr := state.NewStateDir(def.Factory.Name); serr == nil {
			eng.CheckHalt = func(context.Context) (core.HaltState, error) { return sd.ReadHalt() }
			provider := sc.RunStats
			if provider == "" && sc.Journal != "none" {
				if _, statErr := os.Stat(sd.JournalPath()); statErr == nil {
					provider = "sqlite"
				}
			}
			if provider != "" && a.Reg.HasRunStats(provider) {
				rs, rerr := a.Reg.NewRunStats(provider, core.RunStatsConfig{Path: sd.JournalPath(), Extra: sk.Extra})
				if rerr != nil {
					cleanup()
					return nil, nil, rerr
				}
				eng.RunStats = rs
				if c, ok := rs.(io.Closer); ok {
					rsCloser = c
				}
			}
		}
		return eng, cleanup, nil
	}

	provider := sc.RunStats
	if provider == "" && sc.Type == "air" && sk.ProjectID != "" && cw.Definition.Workflow.Settings.Limits.HasUsageCaps() {
		provider = "air"
	}
	if provider != "" && a.Reg.HasRunStats(provider) {
		extra := map[string]any{}
		for k, v := range sk.Extra {
			extra[k] = v
		}
		if sk.ProjectID != "" {
			extra["project_id"] = sk.ProjectID
		}
		rs, rerr := a.Reg.NewRunStats(provider, core.RunStatsConfig{Extra: extra})
		if rerr != nil {
			cleanup()
			return nil, nil, rerr
		}
		eng.RunStats = rs
		if c, ok := rs.(io.Closer); ok {
			rsCloser = c
		}
	}
	return eng, cleanup, nil
}

func (a *App) cmdStatus(ctx context.Context, dir, surfaceOverride string, jsonOut bool) error {
	def, err := plugins.LoadDefinition(dir)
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
	if sd, serr := state.NewStateDir(def.Factory.Name); serr == nil {
		if hs, herr := sd.ReadHalt(); herr != nil {
			st.Detail = strings.TrimSpace(st.Detail + " halted=error(" + herr.Error() + ")")
		} else if hs.Halted {
			st.Detail = strings.TrimSpace(st.Detail + " halted=true")
			if hs.Reason != "" {
				st.Detail += " reason=" + hs.Reason
			}
		}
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
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	// The environment stays as given: the surface binds it by scope when --env is omitted.
	res, err := surf.RunTask(ctx, def, ref, core.RunOpts{Step: *step, DryRun: *dryRun, Environment: *envName})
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

// cmdTrigger fires a webhook declared in factory.yaml: over HTTP when a URL is given, else through the local engine.
func (a *App) cmdTrigger(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("trigger", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	baseURL := fs.String("url", os.Getenv("FACTORY_WEBHOOK_URL"), "webhook receiver base URL (default $FACTORY_WEBHOOK_URL)")
	local := fs.Bool("local", false, "process through the local engine even when $FACTORY_WEBHOOK_URL is set")
	payload := fs.String("payload", "{}", "JSON payload")
	tokenEnv := fs.String("token-env", "", "env var holding the API key (default: the webhook's api_key_env)")
	envName := fs.String("env", "", "environment name (local mode)")
	dryRun := fs.Bool("dry-run", false, "decide without applying effects (local mode)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory trigger <webhook> [--payload JSON] [--url U] [--local] [--token-env V] [--env E] [--dry-run]")}
	}
	name := fs.Arg(0)
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	wh, ok := def.Factory.Webhooks[name]
	if !ok {
		names := make([]string, 0, len(def.Factory.Webhooks))
		for k := range def.Factory.Webhooks {
			names = append(names, k)
		}
		sort.Strings(names)
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown webhook %q (configured: %s)", name, strings.Join(names, ", "))}
	}
	var body any
	if err := json.Unmarshal([]byte(*payload), &body); err != nil {
		return &ExitError{Code: 2, Err: fmt.Errorf("--payload is not valid JSON: %w", err)}
	}
	if *local {
		*baseURL = ""
	}
	// An Air factory has no local loop to receive the event, so silently evaluating locally would mislead.
	if _, sc := resolveSurfaceConfig(def, surfaceOverride); sc.Type == "air" && *baseURL == "" && !*local {
		return &ExitError{Code: 2, Err: errors.New("air surface requires --url (or pass --local to evaluate against the local engine)")}
	}
	if *baseURL != "" {
		keyEnv := *tokenEnv
		if keyEnv == "" {
			keyEnv = wh.APIKeyEnv
		}
		path := wh.Path
		if path == "" {
			path = "/events/" + name
		}
		return a.postWebhook(ctx, strings.TrimRight(*baseURL, "/")+path, keyEnv, *payload, name, jsonOut)
	}

	ev := core.ParseWebhookEvent(name, body, "", time.Now().UTC())
	if *envName != "" {
		ev.Environment = *envName
	}
	var tick *core.TickResult
	queued := false
	if *dryRun {
		cw, err := core.Compile(def, a.Reg)
		if err != nil {
			return err
		}
		eng, err := core.NewEngine(cw, a.Reg)
		if err != nil {
			return err
		}
		defer eng.Close()
		envResolved, ref, err := bindTask(ctx, eng, ev.Environment, ev.Task)
		if err != nil {
			return err
		}
		if ev.Task.ID != "" {
			ev.Task = ref
		}
		ev.Environment = envResolved
		ev.Key = core.EffectKey("webhook", envResolved, name, *payload)
		pr, err := eng.ProcessEvent(ctx, ev, nil, core.ProcessOpts{DryRun: true})
		if err != nil {
			return err
		}
		tick = pr.Tick
	} else {
		ev.Key = uniqueKey("webhook", ev.Environment, name, *payload)
		surf, _, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		res, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
		if err != nil {
			return err
		}
		tick, queued = res.Tick, res.Queued
	}
	if jsonOut {
		out := map[string]any{"mode": "local", "webhook": name, "tick": tick}
		if queued {
			out["queued"] = true
		}
		return writeJSON(a.Stdout, out)
	}
	if queued {
		fmt.Fprintf(a.Stdout, "queued %s: %s\n", ev.Key, queuedNote)
	} else if tick != nil {
		printTickResult(a.Stdout, tick)
	}
	return nil
}

// queuedNote explains a queued submission.
const queuedNote = "another driver holds the lock; the daemon applies it on its next pass"

// uniqueKey is the delivery key of one CLI submission: each invocation is its own event.
func uniqueKey(parts ...string) string {
	return core.EffectKey(append(parts, strconv.FormatInt(time.Now().UnixNano(), 36))...)
}

// printSubmit prints the tick of a submitted event, or that it was queued.
func (a *App) printSubmit(key string, res core.SubmitResult, jsonOut bool) error {
	if jsonOut {
		if res.Queued {
			return writeJSON(a.Stdout, res)
		}
		return writeJSON(a.Stdout, res.Tick)
	}
	if res.Queued {
		fmt.Fprintf(a.Stdout, "queued %s: %s\n", key, queuedNote)
	} else if res.Tick != nil {
		printTickResult(a.Stdout, res.Tick)
	}
	return nil
}

// postWebhook sends payload to url with the API key from keyEnv and prints the receiver's reply.
func (a *App) postWebhook(ctx context.Context, url, keyEnv, payload, name string, jsonOut bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if keyEnv != "" {
		token := os.Getenv(keyEnv)
		if token == "" {
			return fmt.Errorf("webhook API key env %s is empty", keyEnv)
		}
		req.Header.Set("Authorization", "ApiKey "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s: %s: %s", url, resp.Status, strings.TrimSpace(string(raw)))
	}
	text := strings.TrimSpace(string(raw))
	if !jsonOut {
		_, err = fmt.Fprintln(a.Stdout, text)
		return err
	}
	var response any = text
	if json.Valid(raw) {
		response = json.RawMessage(raw)
	}
	return writeJSON(a.Stdout, map[string]any{"mode": "remote", "webhook": name, "status": resp.StatusCode, "response": response})
}

// cmdBegin checks fresh facts and confirms whether a node is eligible to start right now.
// Exits with ExitIneligible (10) if the gate rejects the node.
func (a *App) cmdBegin(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("begin", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	taskArg := fs.String("task", "", "task ID (or tracker:id)")
	trackerName := fs.String("tracker", "", "tracker name")
	nodeName := fs.String("node", "", "workflow node name")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if *nodeName == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory begin --node NODE [--task ID] [--env ENV] [--tracker T]")}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	nodeSpec, ok := def.Workflow.Nodes[*nodeName]
	if !ok {
		return fmt.Errorf("unknown node %q", *nodeName)
	}
	taskless := nodeSpec.Schedule != "" || nodeSpec.Webhook != "" || len(nodeSpec.After) > 0
	if *taskArg == "" && !taskless {
		return &ExitError{Code: 2, Err: fmt.Errorf("node %q starts only on task events: --task is required", *nodeName)}
	}
	eng, cleanup, err := a.openEngine(def, cw, "")
	if err != nil {
		return err
	}
	defer cleanup()
	var envResolved string
	var ref core.TaskRef
	if *taskArg == "" {
		envResolved, _, _, err = eng.ResolveEnvironment(ctx, *envName, *trackerName, "")
	} else {
		envResolved, ref, err = bindTask(ctx, eng, *envName, parseTaskRef(*taskArg, *trackerName))
	}
	if err != nil {
		return err
	}
	facts, err := eng.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}

	// Evaluate every trigger declared on this node (on, schedule, webhook, after) against fresh facts.
	eligible := false
	for _, ev := range core.NodeProbeEvents(def, envResolved, ref, facts.Task.Stage, *nodeName) {
		effs, _ := core.Decide(cw, facts, ev)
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

	desc, err := core.DescribeNode(cw, *nodeName)
	if err != nil {
		return err
	}
	out := map[string]any{
		"eligible":     eligible,
		"node":         *nodeName,
		"environment":  envResolved,
		"branch":       eng.RunBranch(envResolved, *nodeName, facts.Task),
		"launch_stage": facts.Task.Stage,
		"output":       desc.Output,
		"settings":     core.NodeSettings(def, envResolved, *nodeName),
		"outcomes":     desc.Outcomes,
		"task":         facts.Task,
		"pr":           vcs.PRFromFacts(facts),
		"env":          facts.Env,
	}
	if err := writeJSON(a.Stdout, out); err != nil {
		return err
	}
	if !eligible {
		return &ExitError{Code: ExitIneligible, Err: fmt.Errorf("node %q is not eligible for %s in stage %q", *nodeName, ref, facts.Task.Stage)}
	}
	return nil
}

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
	if jsonOut {
		return writeJSON(a.Stdout, desc)
	}
	fmt.Fprintf(a.Stdout, "node=%s agent=%s output=%s envs=%s\n",
		desc.Node, desc.Agent, desc.Output, strings.Join(desc.Environments, ","))
	if desc.When != "" {
		fmt.Fprintf(a.Stdout, "when: %s\n", desc.When)
	}
	fmt.Fprintln(a.Stdout, "outcomes:")
	for _, o := range desc.Outcomes {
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

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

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
		eng, cleanup, err := a.openEngine(def, cw, surfaceOverride)
		if err != nil {
			return err
		}
		defer cleanup()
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

func resolveDecisionsPath(def core.Definition) string {
	for _, obs := range def.Factory.Observers {
		if obs.EffectiveAdapter() == "decisions" {
			if p, ok := obs.Config["path"].(string); ok && p != "" {
				return p
			}
		}
	}
	if def.Factory.Name != "" {
		if sd, err := state.NewStateDir(def.Factory.Name); err == nil {
			return sd.DecisionsPath()
		}
	}
	dir := os.Getenv("FACTORY_STATE")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "decisions.sqlite")
}

func (a *App) observeCLIOutcome(ctx context.Context, def core.Definition, surfaceOverride, envName string, ref core.TaskRef, rep *core.OutcomeReport, tick *core.TickResult) {
	obs, err := core.OpenObserver(def, a.Reg)
	if err != nil {
		return
	}
	defer obs.Close(context.Background())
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

// cmdTick decides ticks from fresh facts and submits each one that has effects to the surface.
func (a *App) cmdTick(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("tick", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	all := fs.Bool("all", false, "reconcile all active tasks across all environments")
	envName := fs.String("env", "", "environment name")
	taskArg := fs.String("task", "", "task ID")
	trackerName := fs.String("tracker", "", "tracker name")
	nodeName := fs.String("node", "", "workflow node: probe its triggers for the task, or for every active task of --env")
	eventKind := fs.String("event", core.EventScheduleTick, "event kind")
	dryRun := fs.Bool("dry-run", false, "decide without applying effects")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if !*all && *nodeName == "" && *taskArg == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory tick --all [--dry-run] OR factory tick --task ID [--env E] [--dry-run] OR factory tick --env E --node N")}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	var surf core.Surface
	if !*dryRun {
		if surf, _, err = a.resolveSurface(def, surfaceOverride); err != nil {
			return err
		}
	}
	if !*all && *nodeName == "" && !*dryRun {
		ref := parseTaskRef(*taskArg, *trackerName)
		ev := core.Event{Key: uniqueKey("tick", *envName, ref.Tracker, ref.ID, *eventKind), Kind: *eventKind, Environment: *envName, Task: ref}
		res, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
		if err != nil {
			return err
		}
		return a.printSubmit(ev.Key, res, jsonOut)
	}
	eng, cleanup, err := a.openEngine(def, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer cleanup()
	if !*all && *nodeName == "" {
		envResolved, ref, err := bindTask(ctx, eng, *envName, parseTaskRef(*taskArg, *trackerName))
		if err != nil {
			return err
		}
		pr, err := eng.ProcessEvent(ctx, core.Event{
			Key:         core.EffectKey("tick", envResolved, ref.Tracker, ref.ID, *eventKind),
			Kind:        *eventKind,
			Environment: envResolved,
			Task:        ref,
		}, nil, core.ProcessOpts{DryRun: true})
		if err != nil {
			return err
		}
		if jsonOut {
			return writeJSON(a.Stdout, pr.Tick)
		}
		printTickResult(a.Stdout, pr.Tick)
		return nil
	}
	var probes [][]core.Event
	if *all {
		probes, err = reconcileProbes(ctx, eng)
	} else {
		probes, err = nodeProbes(ctx, def, eng, *nodeName, *envName, *taskArg, *trackerName)
	}
	if err != nil {
		return err
	}
	var results []*core.TickResult
	for _, events := range probes {
		for _, ev := range events {
			res, err := eng.Tick(ctx, ev, nil, core.ProcessOpts{DryRun: true})
			if err != nil {
				return err
			}
			if len(res.Effects) == 0 {
				continue
			}
			if !*dryRun {
				ev.Key = uniqueKey(ev.Key)
				sub, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
				if err != nil {
					return err
				}
				if sub.Queued {
					fmt.Fprintf(a.Stderr, "queued %s: %s\n", ev.Key, queuedNote)
					break
				}
				res = sub.Tick
			}
			results = append(results, res)
			break
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, results)
	}
	if len(results) == 0 {
		fmt.Fprintln(a.Stdout, "tick: no actions")
		return nil
	}
	for _, r := range results {
		printTickResult(a.Stdout, r)
	}
	return nil
}

// reconcileProbes holds one reconcile tick for every active task of every environment.
func reconcileProbes(ctx context.Context, eng *core.Engine) ([][]core.Event, error) {
	envs := eng.Workflow.Definition.Factory.Environments
	names := make([]string, 0, len(envs))
	for n := range envs {
		names = append(names, n)
	}
	sort.Strings(names)
	now := eng.Now()
	var out [][]core.Event
	for _, envName := range names {
		tr, ok := eng.Trackers[envs[envName].Tracker]
		if !ok {
			continue
		}
		tasks, err := tr.ListActive(ctx, envs[envName].Scope)
		if err != nil {
			return nil, fmt.Errorf("list active tasks for env %q: %w", envName, err)
		}
		for _, ref := range tasks {
			out = append(out, []core.Event{{
				Key:  core.EffectKey("reconcile", envName, ref.Tracker, ref.ID),
				Kind: core.EventScheduleTick, Environment: envName, Task: ref, At: now,
			}})
		}
	}
	return out, nil
}

// nodeProbes holds the probe events of one node's triggers for a task, or for every active task of
// the node's environments.
func nodeProbes(ctx context.Context, def core.Definition, eng *core.Engine, nodeName, envName, taskArg, trackerName string) ([][]core.Event, error) {
	node, ok := def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, &ExitError{Code: 2, Err: fmt.Errorf("unknown node %q", nodeName)}
	}
	kinds := append([]string(nil), node.On...)
	if node.Schedule != "" {
		kinds = append(kinds, core.EventScheduleTick)
	}
	type target struct {
		env string
		ref core.TaskRef
	}
	var targets []target
	if taskArg != "" {
		env, ref, err := bindTask(ctx, eng, envName, parseTaskRef(taskArg, trackerName))
		if err != nil {
			return nil, err
		}
		targets = append(targets, target{env, ref})
	} else {
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if envName != "" {
			envs = []string{envName}
		}
		sort.Strings(envs)
		for _, n := range envs {
			spec, ok := def.Factory.Environments[n]
			tr := eng.Trackers[spec.Tracker]
			if !ok || tr == nil {
				return nil, &ExitError{Code: 2, Err: fmt.Errorf("node %q: environment %q has no usable tracker", nodeName, n)}
			}
			refs, err := tr.ListActive(ctx, spec.Scope)
			if err != nil {
				return nil, fmt.Errorf("list active tasks for env %q: %w", n, err)
			}
			for _, ref := range refs {
				if ref.Tracker == "" {
					ref.Tracker = spec.Tracker
				}
				targets = append(targets, target{n, ref})
			}
		}
	}
	var out [][]core.Event
	for _, t := range targets {
		facts, err := eng.ReadFacts(ctx, t.env, t.ref, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, core.ProbeEvents(eng.Workflow, t.env, t.ref, facts.Task.Stage, "node:"+nodeName, kinds...))
	}
	return out, nil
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

// openJournal opens the journal plugin the factory's surface declares (default "sqlite") when its
// storage already exists; the UI never creates one.
func (a *App) openJournal(def core.Definition, sd *state.StateDir) (core.Journal, error) {
	if _, err := os.Stat(sd.JournalPath()); err != nil {
		return nil, err
	}
	kind := def.Factory.Surfaces[def.Factory.Surface].Journal
	if kind == "" {
		kind = "sqlite"
	}
	return a.Reg.NewJournal(kind, core.JournalConfig{Path: sd.JournalPath()})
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
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return err
	}
	defer eng.Close()
	opts := ui.Options{Engine: eng}
	if sd, err := state.NewStateDir(def.Factory.Name); err == nil {
		opts.StateDir = sd
		if j, err := a.openJournal(def, sd); err == nil {
			defer j.Close()
			opts.Journal = j
		}
	}
	if *all {
		if base, err := state.BaseDir(); err == nil {
			opts.FactoriesBaseDir = base
			opts.JournalOpener = func(name string) (core.Journal, error) {
				return a.openJournal(def, state.NewStateDirAt(filepath.Join(base, name), name))
			}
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

// bindTask resolves the environment and tracker of a task through the engine's single binding.
func bindTask(ctx context.Context, eng *core.Engine, envName string, ref core.TaskRef) (string, core.TaskRef, error) {
	env, _, tracker, err := eng.ResolveEnvironment(ctx, envName, ref.Tracker, ref.ID)
	if err != nil {
		return "", ref, err
	}
	ref.Tracker = tracker
	return env, ref, nil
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
