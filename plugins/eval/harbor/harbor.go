// Package harbor is an optional evaluator that exports factory tickets as Harbor tasks,
// runs Harbor suites and compares baseline and candidate reports.
package harbor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const (
	verifierTimeoutSec = 600
	agentTimeoutSec    = 1800
	outputTail         = 4096 // bytes of harbor stdout/stderr kept in a failure error
)

// Plugin registers the "harbor" evaluator adapter.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "eval-harbor" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterEvaluator("harbor", New)
	return nil
}

type evaluator struct {
	name      string
	suite     string
	binary    string
	agent     string
	model     string
	extraArgs []string
	jobsDir   string
}

// New builds the evaluator from cfg.Config keys binary, agent, model, extra_args and jobs_dir.
func New(name string, cfg core.EvalConfig) (core.Evaluator, error) {
	if name == "" {
		name = "harbor"
	}
	e := &evaluator{name: name, suite: cfg.Suite, binary: "harbor"}
	for key, dst := range map[string]*string{"binary": &e.binary, "agent": &e.agent, "model": &e.model, "jobs_dir": &e.jobsDir} {
		v, ok := cfg.Config[key]
		if !ok || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("harbor evaluator %q: %s must be a string, got %T", name, key, v)
		}
		if s != "" {
			*dst = s
		}
	}
	switch v := cfg.Config["extra_args"].(type) {
	case nil:
	case []string:
		e.extraArgs = append([]string(nil), v...)
	case []any:
		for i, a := range v {
			s, ok := a.(string)
			if !ok {
				return nil, fmt.Errorf("harbor evaluator %q: extra_args[%d] must be a string, got %T", name, i, a)
			}
			e.extraArgs = append(e.extraArgs, s)
		}
	default:
		return nil, fmt.Errorf("harbor evaluator %q: extra_args must be a list of strings, got %T", name, v)
	}
	return e, nil
}

func (e *evaluator) Name() string { return e.name }

// ExportTasks writes one Harbor task directory per task under outDir and returns their sorted paths.
// An existing task directory is replaced, so re-running gives the same layout.
func (e *evaluator) ExportTasks(ctx context.Context, outDir string, tasks []core.EvalTaskSpec) ([]string, error) {
	if outDir == "" {
		return nil, errors.New("harbor export: output directory is empty")
	}
	root, err := filepath.Abs(outDir)
	if err != nil {
		return nil, fmt.Errorf("harbor export: %w", err)
	}
	// Validate every task before writing anything, so a bad ticket leaves no half-written suite.
	dirs := make([]string, len(tasks))
	seen := map[string]string{}
	for i, t := range tasks {
		slug := slugify(t.ID)
		if slug == "" {
			return nil, fmt.Errorf("harbor export: task %q has no usable id for a directory name", t.ID)
		}
		if prev, dup := seen[slug]; dup {
			return nil, fmt.Errorf("harbor export: tasks %q and %q map to the same directory %q", prev, t.ID, slug)
		}
		seen[slug] = t.ID
		dir := filepath.Join(root, slug)
		if rel, err := filepath.Rel(root, dir); err != nil || rel != slug {
			return nil, fmt.Errorf("harbor export: task %q escapes %s", t.ID, root)
		}
		dirs[i] = dir
	}
	for i, t := range tasks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := writeTask(dirs[i], t); err != nil {
			return nil, fmt.Errorf("harbor export %q: %w", t.ID, err)
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}

func writeTask(dir string, t core.EvalTaskSpec) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	for _, sub := range []string{"tests", "environment"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return err
		}
	}
	script := t.TestScript
	if strings.TrimSpace(script) == "" {
		script = defaultTestScript
	} else if !strings.HasSuffix(script, "\n") {
		script += "\n"
	}
	files := []struct {
		path, body string
		mode       os.FileMode
	}{
		{"instruction.md", instruction(t), 0o644},
		{"task.toml", taskTOML(t), 0o644},
		{filepath.Join("tests", "test.sh"), script, 0o755},
		{filepath.Join("environment", "Dockerfile"), dockerfile(t), 0o644},
	}
	for _, f := range files {
		p := filepath.Join(dir, f.path)
		if err := os.WriteFile(p, []byte(f.body), f.mode); err != nil {
			return err
		}
		if err := os.Chmod(p, f.mode); err != nil { // WriteFile's mode is masked by umask
			return err
		}
	}
	return nil
}

const defaultTestScript = `#!/usr/bin/env bash
# Verifier stub: the task passes when the Go tests in the workspace pass.
# Replace it with checks specific to the ticket for a stronger signal.
set -u
mkdir -p /logs/verifier
cd /workspace || { echo 0 > /logs/verifier/reward.txt; exit 0; }
if go test ./...; then
  echo 1 > /logs/verifier/reward.txt
else
  echo 0 > /logs/verifier/reward.txt
fi
`

func instruction(t core.EvalTaskSpec) string {
	var b strings.Builder
	title := t.Title
	if title == "" {
		title = t.ID
	}
	fmt.Fprintf(&b, "# %s\n\nTask ID: %s\n", oneLine(title), oneLine(t.ID))
	if t.FixRounds > 0 {
		fmt.Fprintf(&b, "\nIn the factory this ticket needed %d fix round(s) after review before it was accepted.\n", t.FixRounds)
	}
	if body := strings.TrimSpace(t.Instruction); body != "" {
		fmt.Fprintf(&b, "\n%s\n", body)
	}
	return b.String()
}

func taskTOML(t core.EvalTaskSpec) string {
	var b strings.Builder
	b.WriteString("version = \"1.0\"\n\n[metadata]\n")
	fmt.Fprintf(&b, "id = %s\n", tomlString(t.ID))
	fmt.Fprintf(&b, "title = %s\n", tomlString(t.Title))
	fmt.Fprintf(&b, "repo_url = %s\n", tomlString(t.RepoURL))
	fmt.Fprintf(&b, "base_commit = %s\n", tomlString(t.BaseCommit))
	if t.FixRounds > 0 {
		fmt.Fprintf(&b, "fix_rounds = %d\n", t.FixRounds)
	}
	if t.Outcome != "" {
		fmt.Fprintf(&b, "outcome = %s\n", tomlString(t.Outcome))
	}
	fmt.Fprintf(&b, "\n[verifier]\ntimeout_sec = %d.0\n\n[agent]\ntimeout_sec = %d.0\n", verifierTimeoutSec, agentTimeoutSec)
	return b.String()
}

func dockerfile(t core.EvalTaskSpec) string {
	return fmt.Sprintf("# Environment stub for factory ticket %s.\n# repo: %s\n# base_commit: %s\nFROM golang:1.24\nWORKDIR /workspace\n",
		oneLine(t.ID), oneLine(t.RepoURL), oneLine(t.BaseCommit))
}

// oneLine keeps a value on one line, so it cannot add Dockerfile instructions or Markdown headings.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// slugify keeps lowercase letters, digits, '-' and '_'; every other run becomes one '-'.
// Dots and separators never survive, so a slug cannot be "..", absolute or nested.
func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			dash = r == '-'
			continue
		}
		if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

// Run runs `harbor run` on the suite and parses the trial results Harbor writes into the job directory.
func (e *evaluator) Run(ctx context.Context, req core.EvalRunRequest) (core.EvalReport, error) {
	suite := req.SuiteDir
	if suite == "" {
		suite = e.suite
	}
	if suite == "" {
		return core.EvalReport{}, errors.New("harbor run: no suite directory (set suite_dir or the evaluator suite)")
	}
	if fi, err := os.Stat(suite); err != nil {
		return core.EvalReport{}, fmt.Errorf("harbor run: suite: %w", err)
	} else if !fi.IsDir() {
		return core.EvalReport{}, fmt.Errorf("harbor run: suite %s is not a directory", suite)
	}
	now := time.Now().UTC()
	base := req.OutputDir
	if base == "" {
		base = e.jobsDir
	}
	if base == "" {
		base = filepath.Join(os.TempDir(), "harbor-jobs")
	}
	name := now.Format("20060102T150405.000000000Z")
	if c := slugify(req.Candidate); c != "" {
		name += "-" + c
	}
	jobDir := filepath.Join(base, name)

	args := []string{e.binary, "run", "-p", suite, "-o", jobDir}
	if e.agent != "" {
		args = append(args, "-a", e.agent)
	}
	model := e.model
	if req.Model != "" {
		model = req.Model
	}
	if model != "" {
		args = append(args, "-m", model)
	}
	args = append(args, e.extraArgs...)

	report := core.EvalReport{Evaluator: e.name, Suite: suite, Candidate: req.Candidate, Command: args, JobDir: jobDir, DryRun: req.DryRun, At: now}
	if req.DryRun {
		return report, nil
	}
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return report, fmt.Errorf("harbor run: %w", err)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		return report, fmt.Errorf("harbor run: %w\nstderr: %s\nstdout: %s", err, tail(stderr.Bytes()), tail(stdout.Bytes()))
	}
	report.Duration = time.Since(start)

	tasks, err := parseJob(jobDir)
	if err != nil {
		return report, fmt.Errorf("harbor run: %w", err)
	}
	if len(tasks) == 0 {
		return report, fmt.Errorf("harbor run: no trial results under %s\nstdout: %s", jobDir, tail(stdout.Bytes()))
	}
	report.Tasks = tasks
	report.Total = len(tasks)
	for _, t := range tasks {
		if t.Passed {
			report.Passed++
		}
		report.CostUSD += t.CostUSD
	}
	report.PassRate = float64(report.Passed) / float64(report.Total)
	return report, nil
}

func tail(b []byte) string {
	if len(b) > outputTail {
		b = b[len(b)-outputTail:]
	}
	return strings.TrimSpace(string(b))
}

// trialJSON is the subset of Harbor's trial result.json the report needs.
// Job summaries reuse it for entries under trial_results or trials.
type trialJSON struct {
	TaskName    string   `json:"task_name"`
	TrialName   string   `json:"trial_name"`
	CostUSD     *float64 `json:"cost_usd"`
	Reward      *float64 `json:"reward"`
	Error       string   `json:"error"`
	DurationSec *float64 `json:"duration_sec"`
	StartedAt   string   `json:"started_at"`
	FinishedAt  string   `json:"finished_at"`
	AgentResult *struct {
		CostUSD *float64 `json:"cost_usd"`
	} `json:"agent_result"`
	VerifierResult *struct {
		Rewards map[string]float64 `json:"rewards"`
	} `json:"verifier_result"`
	ExceptionInfo *struct {
		Type    string `json:"exception_type"`
		Message string `json:"exception_message"`
	} `json:"exception_info"`
}

type jobJSON struct {
	TrialResults []trialJSON `json:"trial_results"`
	Trials       []trialJSON `json:"trials"`
}

type trial struct {
	task     string
	reward   *float64
	cost     float64
	duration time.Duration
	err      string
}

// parseJob walks the job directory. A directory with verifier/ or a result.json naming a task is a
// trial; any other result.json is a job summary whose trial entries fill in trials missing on disk.
func parseJob(jobDir string) ([]core.EvalTaskResult, error) {
	trials := map[string]trial{}  // by trial name
	summary := map[string]trial{} // by trial name, from job summaries
	err := filepath.WalkDir(jobDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if d.Name() != "result.json" {
				return nil
			}
			var job jobJSON
			if err := readJSON(path, &job); err != nil {
				return nil // not a summary we understand; skip it
			}
			for i, tj := range append(job.TrialResults, job.Trials...) {
				key := tj.TrialName
				if key == "" {
					key = fmt.Sprintf("%s#%d", path, i)
				}
				summary[key] = fromTrialJSON(tj, "")
			}
			return nil
		}
		t, key, ok := readTrialDir(path)
		if !ok {
			return nil
		}
		trials[key] = t
		return filepath.SkipDir
	})
	if err != nil {
		return nil, err
	}
	for k, t := range summary {
		if _, ok := trials[k]; !ok && t.task != "" {
			trials[k] = t
		}
	}
	return mergeByTask(trials), nil
}

func readTrialDir(dir string) (trial, string, bool) {
	var tj trialJSON
	hasResult := readJSON(filepath.Join(dir, "result.json"), &tj) == nil
	fi, err := os.Stat(filepath.Join(dir, "verifier"))
	hasVerifier := err == nil && fi.IsDir()
	if !hasVerifier && !(hasResult && tj.TaskName != "") {
		return trial{}, "", false
	}
	name := filepath.Base(dir)
	key := tj.TrialName
	if key == "" {
		key = name
	}
	task := name
	if i := strings.LastIndex(name, "__"); i > 0 { // Harbor names trials <task>__<suffix>
		task = name[:i]
	}
	t := fromTrialJSON(tj, task)

	var details struct {
		Reward  *float64 `json:"reward"`
		CostUSD *float64 `json:"cost_usd"`
	}
	if readJSON(filepath.Join(dir, "verifier", "reward-details.json"), &details) == nil {
		if details.Reward != nil {
			t.reward = details.Reward
		}
		if details.CostUSD != nil { // verifier (judge) cost, on top of the agent cost
			t.cost += *details.CostUSD
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "verifier", "reward.txt")); err == nil {
		if r, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64); err == nil && !math.IsNaN(r) {
			t.reward = &r
		} else if t.err == "" {
			t.err = fmt.Sprintf("unreadable verifier/reward.txt: %q", strings.TrimSpace(string(raw)))
		}
	}
	return t, key, true
}

func fromTrialJSON(tj trialJSON, task string) trial {
	t := trial{task: task}
	if tj.TaskName != "" {
		t.task = tj.TaskName
	}
	if tj.Reward != nil {
		t.reward = tj.Reward
	} else if tj.VerifierResult != nil {
		if r, ok := tj.VerifierResult.Rewards["reward"]; ok {
			t.reward = &r
		}
	}
	switch {
	case tj.CostUSD != nil:
		t.cost = *tj.CostUSD
	case tj.AgentResult != nil && tj.AgentResult.CostUSD != nil:
		t.cost = *tj.AgentResult.CostUSD
	}
	if tj.DurationSec != nil {
		t.duration = time.Duration(*tj.DurationSec * float64(time.Second))
	} else if s, ok1 := parseTime(tj.StartedAt); ok1 {
		if f, ok2 := parseTime(tj.FinishedAt); ok2 && f.After(s) {
			t.duration = f.Sub(s)
		}
	}
	t.err = tj.Error
	if t.err == "" && tj.ExceptionInfo != nil {
		t.err = strings.TrimSpace(tj.ExceptionInfo.Type + ": " + tj.ExceptionInfo.Message)
		t.err = strings.TrimPrefix(t.err, ": ")
	}
	return t
}

// mergeByTask folds repeated attempts into one result per task: mean reward, summed cost and
// duration, and the task passes only when every attempt passed.
func mergeByTask(trials map[string]trial) []core.EvalTaskResult {
	type acc struct {
		res    core.EvalTaskResult
		n      int
		failed bool
		errs   []string
		sumRwd float64
	}
	byTask := map[string]*acc{}
	for _, t := range trials {
		a := byTask[t.task]
		if a == nil {
			a = &acc{res: core.EvalTaskResult{TaskID: t.task}}
			byTask[t.task] = a
		}
		a.n++
		a.res.CostUSD += t.cost
		a.res.Duration += t.duration
		if t.reward == nil {
			a.failed = true
			if t.err == "" {
				t.err = "no verifier reward"
			}
		} else {
			a.sumRwd += *t.reward
			if *t.reward < 1.0 {
				a.failed = true
			}
		}
		if t.err != "" {
			a.errs = append(a.errs, t.err)
		}
	}
	out := make([]core.EvalTaskResult, 0, len(byTask))
	for _, a := range byTask {
		a.res.Reward = a.sumRwd / float64(a.n)
		a.res.Passed = !a.failed
		sort.Strings(a.errs)
		a.res.Error = strings.Join(a.errs, "; ")
		out = append(out, a.res)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskID < out[j].TaskID })
	return out
}

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	// Harbor writes Python isoformat timestamps, with or without an offset.
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Compare reports per-task regressions and improvements of candidate against baseline.
// A task missing from one report counts as failed there.
func (e *evaluator) Compare(baseline, candidate core.EvalReport) core.EvalComparison {
	c := core.EvalComparison{
		Baseline:  baseline,
		Candidate: candidate,
		DeltaRate: candidate.PassRate - baseline.PassRate,
		DeltaCost: candidate.CostUSD - baseline.CostUSD,
	}
	passed := func(r core.EvalReport) map[string]bool {
		m := map[string]bool{}
		for _, t := range r.Tasks {
			m[t.TaskID] = t.Passed
		}
		return m
	}
	base, cand := passed(baseline), passed(candidate)
	ids := map[string]bool{}
	for id := range base {
		ids[id] = true
	}
	for id := range cand {
		ids[id] = true
	}
	for id := range ids {
		switch {
		case base[id] && !cand[id]:
			c.Regressed = append(c.Regressed, id)
		case !base[id] && cand[id]:
			c.Improved = append(c.Improved, id)
		}
	}
	sort.Strings(c.Regressed)
	sort.Strings(c.Improved)
	switch {
	case len(c.Regressed) > 0 || c.DeltaRate < -1e-9:
		c.Verdict = "regress"
	case len(c.Improved) > 0 || c.DeltaRate > 1e-9:
		c.Verdict = "pass"
	default:
		c.Verdict = "neutral"
	}
	return c
}
