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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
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
	specs, _ := observerkit.Observers(def.Factory) // a malformed section fails validation, not this lookup
	for _, obs := range specs {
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
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}

	var runs []runtimekit.RunRecord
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
	configs, err := evalkit.Evaluators(def)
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
