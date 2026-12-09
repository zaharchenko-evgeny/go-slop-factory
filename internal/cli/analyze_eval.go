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
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/analyze"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func parseWindowDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("invalid window %q", s)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid window %q", s)
	}
	return d, nil
}

func resolveTelemetryPath(def core.Definition, flagPath string) string {
	if flagPath != "" {
		return flagPath
	}
	for _, obs := range def.Factory.Observers {
		if obs.EffectiveAdapter() == "jsonl" && obs.IsEnabled() {
			if p, ok := obs.Config["path"].(string); ok && p != "" {
				return p
			}
		}
	}
	if def.Factory.Name != "" {
		if sd, err := statekit.NewStateDir(def.Factory.Name); err == nil {
			return sd.File(observerkit.DefaultTelemetryFile)
		}
	}
	dir := os.Getenv("FACTORY_STATE")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "telemetry.jsonl")
}

func (a *App) cmdAnalyze(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	windowStr := fs.String("window", "", "lookback window (e.g. 24h, 7d)")
	telemetryPath := fs.String("telemetry", "", "path to JSONL telemetry file")
	promURL := fs.String("prometheus", "", "optional Prometheus base URL for live metrics")
	limit := fs.Int("limit", 1000, "maximum journal runs to read")
	localJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	jsonOut = jsonOut || *localJSON
	win, err := parseWindowDuration(*windowStr)
	if err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}

	var runs []core.RunRecord
	if sd, err := statekit.NewStateDir(def.Factory.Name); err == nil {
		if j, err := a.openJournal(def, sd); err == nil {
			defer j.Close()
			if list, err := j.ListRuns(ctx, *limit); err == nil {
				runs = list
			}
		}
	}

	tPath := resolveTelemetryPath(def, *telemetryPath)
	records, err := analyze.LoadJSONL(tPath)
	if err != nil {
		return fmt.Errorf("read telemetry %s: %w", tPath, err)
	}

	now := time.Now().UTC()
	opts := analyze.Options{Factory: def.Factory.Name, Now: now}
	if win > 0 {
		opts.Since = now.Add(-win)
	}
	report := analyze.FromData(runs, records, opts)
	if *promURL != "" {
		snap, err := analyze.QueryPrometheus(ctx, *promURL)
		if err != nil {
			return fmt.Errorf("query prometheus: %w", err)
		}
		report.Prometheus = snap
		report.Sources = append(report.Sources, "prometheus")
	}

	if jsonOut {
		return writeJSON(a.Stdout, report)
	}
	fmt.Fprint(a.Stdout, analyze.FormatText(report))
	return nil
}

func (a *App) resolveEvaluator(ctx context.Context, def core.Definition, name string, force bool) (string, evalkit.EvalConfig, evalkit.Evaluator, error) {
	configs, err := evalkit.ParseConfigs(def.Factory.Evaluators)
	if err != nil {
		return "", evalkit.EvalConfig{}, nil, err
	}
	if name == "" {
		if len(configs) == 1 {
			for k := range configs {
				name = k
			}
		} else if _, ok := configs["harbor"]; ok {
			name = "harbor"
		} else {
			names := make([]string, 0, len(configs))
			for k := range configs {
				names = append(names, k)
			}
			sort.Strings(names)
			if len(names) == 0 {
				return "", evalkit.EvalConfig{}, nil, errors.New("no evaluators configured in factory.yaml")
			}
			return "", evalkit.EvalConfig{}, nil, fmt.Errorf("multiple evaluators configured (%s); pass --evaluator", strings.Join(names, ", "))
		}
	}
	cfg, ok := configs[name]
	if !ok {
		return "", evalkit.EvalConfig{}, nil, fmt.Errorf("evaluator %q is not configured in factory.yaml", name)
	}
	if !cfg.Enabled && !force {
		return "", cfg, nil, fmt.Errorf("evaluator %q is disabled in factory.yaml (set evaluators.%s.enabled: true or pass --force)", name, name)
	}
	ev, err := evalkit.Open(a.Reg, name, cfg)
	if err != nil {
		return "", cfg, nil, err
	}
	return name, cfg, ev, nil
}

func (a *App) cmdEval(ctx context.Context, dir string, args []string, jsonOut bool) error {
	if len(args) == 0 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory eval <export|run|compare> [flags]")}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "export":
		return a.cmdEvalExport(ctx, dir, rest, jsonOut)
	case "run":
		return a.cmdEvalRun(ctx, dir, rest, jsonOut)
	case "compare":
		return a.cmdEvalCompare(dir, rest, jsonOut)
	default:
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown eval subcommand %q (want export, run, compare)", sub)}
	}
}

func (a *App) cmdEvalExport(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("eval export", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	evalName := fs.String("evaluator", "", "evaluator name from factory.yaml")
	force := fs.Bool("force", false, "run even when the evaluator is disabled in factory.yaml")
	outDir := fs.String("out", "", "output directory for exported evaluation tasks")
	tasksFile := fs.String("tasks-file", "", "optional JSON file of []evalkit.EvalTaskSpec")
	minFixRounds := fs.Int("min-fix-rounds", 0, "only export journaled tasks with at least N fix rounds")
	limit := fs.Int("limit", 1000, "maximum journal runs to scan")
	localJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	jsonOut = jsonOut || *localJSON
	if *outDir == "" {
		return &ExitError{Code: 2, Err: errors.New("eval export requires --out DIR")}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	_, _, ev, err := a.resolveEvaluator(ctx, def, *evalName, *force)
	if err != nil {
		return err
	}

	var specs []evalkit.EvalTaskSpec
	if *tasksFile != "" {
		raw, err := os.ReadFile(*tasksFile)
		if err != nil {
			return fmt.Errorf("read --tasks-file: %w", err)
		}
		if err := json.Unmarshal(raw, &specs); err != nil {
			return fmt.Errorf("parse --tasks-file: %w", err)
		}
	} else {
		specs, err = a.harvestTasksFromJournal(ctx, def, *minFixRounds, *limit)
		if err != nil {
			return err
		}
	}
	dirs, err := ev.ExportTasks(ctx, *outDir, specs)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, map[string]any{"evaluator": ev.Name(), "exported": dirs})
	}
	for _, d := range dirs {
		fmt.Fprintf(a.Stdout, "exported %s\n", d)
	}
	return nil
}

func (a *App) harvestTasksFromJournal(ctx context.Context, def core.Definition, minFixRounds, limit int) ([]evalkit.EvalTaskSpec, error) {
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return nil, err
	}
	j, err := a.openJournal(def, sd)
	if err != nil {
		return nil, fmt.Errorf("open journal for export (or pass --tasks-file): %w", err)
	}
	defer j.Close()
	runs, err := j.ListRuns(ctx, limit)
	if err != nil {
		return nil, err
	}

	type taskMeta struct {
		ref     core.TaskRef
		env     string
		lastOut string
	}
	byTask := map[string]*taskMeta{}
	for _, r := range runs {
		if r.TaskID == "" || r.Active() {
			continue
		}
		ref := core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}
		key := ref.String()
		item, ok := byTask[key]
		if !ok {
			item = &taskMeta{ref: ref, env: r.Environment}
			byTask[key] = item
		}
		if item.lastOut == "" && r.Outcome != "" {
			item.lastOut = r.Outcome
		}
	}

	keys := make([]string, 0, len(byTask))
	for k := range byTask {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	trackers := map[string]core.Tracker{}
	for name, tc := range def.Factory.Trackers {
		if tr, err := a.Reg.NewTracker(name, tc); err == nil {
			trackers[name] = tr
		}
	}

	var specs []evalkit.EvalTaskSpec
	for _, k := range keys {
		item := byTask[k]
		fixRounds := core.TaskFixRounds(runs, item.ref.Tracker, item.ref.ID)
		if fixRounds < minFixRounds {
			continue
		}
		repoURL := ""
		if envSpec, ok := def.Factory.Environments[item.env]; ok {
			if wr, ok := envSpec.WriteRepo(); ok {
				repoURL = wr.URL
			}
		}
		title := "Task " + k
		body := fmt.Sprintf("Replay factory task %s (fix_rounds=%d).", k, fixRounds)
		if tr, ok := trackers[item.ref.Tracker]; ok {
			if tf, err := tr.ReadTask(ctx, item.ref); err == nil {
				if tf.Title != "" {
					title = redact.String(tf.Title)
				}
				if tfBody, _ := tf.Data["body"].(string); tfBody != "" {
					body = redact.String(tfBody)
				}
			}
		}
		specs = append(specs, evalkit.EvalTaskSpec{
			ID:          k,
			Title:       title,
			Instruction: body,
			RepoURL:     repoURL,
			FixRounds:   fixRounds,
			Outcome:     item.lastOut,
		})
	}
	return specs, nil
}

func (a *App) cmdEvalRun(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("eval run", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	evalName := fs.String("evaluator", "", "evaluator name from factory.yaml")
	force := fs.Bool("force", false, "run even when the evaluator is disabled in factory.yaml")
	suite := fs.String("suite", "", "path to evaluation suite directory")
	candidate := fs.String("candidate", "HEAD", "candidate label or git ref")
	baselineFile := fs.String("baseline", "", "optional baseline EvalReport JSON file for comparison")
	node := fs.String("node", "", "optional node name under evaluation")
	model := fs.String("model", "", "optional model override")
	outDir := fs.String("out", "", "optional job output directory")
	reportOut := fs.String("report-out", "", "optional path to write the JSON EvalReport")
	dryRun := fs.Bool("dry-run", false, "print planned evaluator command without executing")
	localJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	jsonOut = jsonOut || *localJSON
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	_, cfg, ev, err := a.resolveEvaluator(ctx, def, *evalName, *force)
	if err != nil {
		return err
	}
	suiteDir := *suite
	if suiteDir == "" {
		suiteDir = cfg.Suite
	}
	if suiteDir != "" && !filepath.IsAbs(suiteDir) {
		suiteDir = filepath.Join(def.Dir, suiteDir)
	}

	report, err := ev.Run(ctx, evalkit.EvalRunRequest{
		FactoryName: def.Factory.Name,
		FactoryDir:  def.Dir,
		SuiteDir:    suiteDir,
		Candidate:   *candidate,
		Node:        *node,
		Model:       *model,
		OutputDir:   *outDir,
		DryRun:      *dryRun,
	})
	if err != nil {
		return err
	}
	if *reportOut != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(*reportOut), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(*reportOut, append(data, '\n'), 0o644); err != nil {
			return err
		}
	}

	var cmp *evalkit.EvalComparison
	if *baselineFile != "" {
		base, err := readEvalReport(*baselineFile)
		if err != nil {
			return err
		}
		c := evalkit.CompareEval(base, report)
		cmp = &c
	}

	if !*dryRun {
		if observers, err := core.OpenObservers(ctx, def, a.Reg); err == nil {
			eObs := observerkit.EvalObservation{
				Factory:   def.Factory.Name,
				Evaluator: report.Evaluator,
				Suite:     report.Suite,
				Candidate: report.Candidate,
				Tasks:     report.Total,
				Passed:    report.Passed,
				PassRate:  report.PassRate,
				CostUSD:   report.CostUSD,
				Duration:  report.Duration,
				At:        report.At,
			}
			if cmp != nil {
				eObs.Baseline = cmp.Baseline.Candidate
				eObs.DeltaRate = cmp.DeltaRate
			}
			for _, obs := range observers {
				if sink, ok := obs.(observerkit.EvalObserver); ok {
					sink.ObserveEval(ctx, eObs)
				}
			}
			_ = core.CloseObserver(ctx, core.NewMultiObserver(observers...))
		}
	}

	if jsonOut {
		if cmp != nil {
			return writeJSON(a.Stdout, cmp)
		}
		return writeJSON(a.Stdout, report)
	}
	if report.DryRun {
		fmt.Fprintf(a.Stdout, "dry-run evaluator=%s command=%s\n", report.Evaluator, strings.Join(report.Command, " "))
		return nil
	}
	fmt.Fprintf(a.Stdout, "eval evaluator=%s candidate=%s passed=%d/%d (%.1f%%) cost=$%.4f\n",
		report.Evaluator, report.Candidate, report.Passed, report.Total, report.PassRate*100, report.CostUSD)
	if cmp != nil {
		fmt.Fprintf(a.Stdout, "compare verdict=%s delta_rate=%+.1f%% delta_cost=$%+.4f regressed=%v improved=%v\n",
			cmp.Verdict, cmp.DeltaRate*100, cmp.DeltaCost, cmp.Regressed, cmp.Improved)
		if cmp.Verdict == "regress" {
			return &ExitError{Code: 1, Err: fmt.Errorf("evaluation regressed on %v", cmp.Regressed)}
		}
	}
	return nil
}

func (a *App) cmdEvalCompare(_ string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("eval compare", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	baselineFile := fs.String("baseline", "", "baseline EvalReport JSON file")
	candidateFile := fs.String("candidate", "", "candidate EvalReport JSON file")
	localJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	jsonOut = jsonOut || *localJSON
	if *baselineFile == "" || *candidateFile == "" {
		return &ExitError{Code: 2, Err: errors.New("eval compare requires --baseline FILE and --candidate FILE")}
	}
	base, err := readEvalReport(*baselineFile)
	if err != nil {
		return err
	}
	cand, err := readEvalReport(*candidateFile)
	if err != nil {
		return err
	}
	cmp := evalkit.CompareEval(base, cand)
	if jsonOut {
		if err := writeJSON(a.Stdout, cmp); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(a.Stdout, "verdict=%s delta_rate=%+.1f%% delta_cost=$%+.4f regressed=%v improved=%v\n",
			cmp.Verdict, cmp.DeltaRate*100, cmp.DeltaCost, cmp.Regressed, cmp.Improved)
	}
	if cmp.Verdict == "regress" {
		return &ExitError{Code: 1, Err: fmt.Errorf("evaluation regressed on %v", cmp.Regressed)}
	}
	return nil
}

func readEvalReport(path string) (evalkit.EvalReport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return evalkit.EvalReport{}, fmt.Errorf("read eval report %s: %w", path, err)
	}
	var rep evalkit.EvalReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return evalkit.EvalReport{}, fmt.Errorf("parse eval report %s: %w", path, err)
	}
	return rep, nil
}
