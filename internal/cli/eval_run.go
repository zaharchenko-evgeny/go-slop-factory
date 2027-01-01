package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// harvestTask is a task that journal runs touched: its environment and the first outcome seen.
type harvestTask struct {
	ref     core.TaskRef
	env     string
	lastOut string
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
	byTask, keys := groupHarvestTasks(runs)

	trackers := map[string]core.Tracker{}
	for name, tc := range def.Factory.Trackers {
		if tr, err := a.Reg.NewTracker(name, tc); err == nil {
			trackers[name] = tr
		}
	}

	var specs []evalkit.EvalTaskSpec
	for _, k := range keys {
		spec, ok := harvestSpec(ctx, def, trackers, byTask[k], runs, minFixRounds)
		if ok {
			specs = append(specs, spec)
		}
	}
	return specs, nil
}

// groupHarvestTasks groups the finished runs by task. It returns the tasks and their sorted keys.
func groupHarvestTasks(runs []runtimekit.RunRecord) (map[string]*harvestTask, []string) {
	byTask := map[string]*harvestTask{}
	for _, r := range runs {
		if r.TaskID == "" || r.Active() {
			continue
		}
		ref := core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}
		key := ref.String()
		item, ok := byTask[key]
		if !ok {
			item = &harvestTask{ref: ref, env: r.Environment}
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
	return byTask, keys
}

// harvestSpec builds the eval task for one journal task. It reports false when the task has too few fix rounds.
func harvestSpec(ctx context.Context, def core.Definition, trackers map[string]core.Tracker, item *harvestTask, runs []runtimekit.RunRecord, minFixRounds int) (evalkit.EvalTaskSpec, bool) {
	k := item.ref.String()
	fixRounds := runtimekit.TaskFixRounds(runs, item.ref.Tracker, item.ref.ID)
	if fixRounds < minFixRounds {
		return evalkit.EvalTaskSpec{}, false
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
	return evalkit.EvalTaskSpec{
		ID:          k,
		Title:       title,
		Instruction: body,
		RepoURL:     repoURL,
		FixRounds:   fixRounds,
		Outcome:     item.lastOut,
	}, true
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
	def, err := plugins.LoadDefinition(a.Reg, dir)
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
		if err := writeEvalReport(*reportOut, report); err != nil {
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
		a.observeEval(ctx, def, report, cmp)
	}
	return a.printEvalRun(report, cmp, jsonOut)
}

// writeEvalReport writes the report as indented JSON, creating the parent directory.
func writeEvalReport(path string, report evalkit.EvalReport) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// observeEval sends the run to the configured observers. Observer failures do not fail the run.
func (a *App) observeEval(ctx context.Context, def core.Definition, report evalkit.EvalReport, cmp *evalkit.EvalComparison) {
	observers, err := observerkit.OpenAll(ctx, def, a.Reg)
	if err != nil {
		return
	}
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

// printEvalRun writes the run as JSON, or as text. A regressed comparison exits 1.
func (a *App) printEvalRun(report evalkit.EvalReport, cmp *evalkit.EvalComparison, jsonOut bool) error {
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
