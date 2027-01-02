package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// maxTraceRuns is how many of the latest journal runs `factory trace` looks through.
const maxTraceRuns = 10000

// taskTrace is how one task moved: its runs, oldest first. Task is empty for a run that had no task.
type taskTrace struct {
	Task string     `json:"task,omitempty"`
	Runs []runTrace `json:"runs"`
}

// runTrace is one run: the journal record, what the agent reported, and what it did.
type runTrace struct {
	Run        string                 `json:"run"`
	Node       string                 `json:"node"`
	Stage      string                 `json:"stage,omitempty"`
	Agent      string                 `json:"agent,omitempty"`
	Model      string                 `json:"model,omitempty"`
	Harness    string                 `json:"harness,omitempty"`
	Version    string                 `json:"version,omitempty"` // of the definition
	State      string                 `json:"state"`
	Outcome    string                 `json:"outcome,omitempty"`
	Note       string                 `json:"note,omitempty"`
	StartedAt  time.Time              `json:"started_at"`
	FinishedAt time.Time              `json:"finished_at,omitzero"`
	Usage      core.RunUsage          `json:"usage"`
	Reports    []runtimekit.RunReport `json:"reports,omitempty"`
	Trajectory runtimekit.Trajectory  `json:"trajectory"`
}

// cmdTrace shows how the steps of tasks came to what they handed in, from the journal and the record
// each run keeps in the state dir.
func (a *App) cmdTrace(ctx context.Context, dir string, args []string, jsonOut bool) error {
	flags := flag.NewFlagSet("trace", flag.ContinueOnError)
	flags.SetOutput(a.Stderr)
	tracker := flags.String("tracker", "", "tracker name")
	runID := flags.String("run", "", "show only this run")
	since := flags.String("since", "", "only runs that started in this window (e.g. 24h, 7d)")
	steps := flags.Bool("steps", false, "print every step of the agents")
	out := flags.String("out", "", "write the traces to this directory, trajectories included")
	localJSON := flags.Bool("json", false, "output JSON, trajectories included")
	if err := parseFlagsFlexible(flags, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	window, err := parseWindowDuration(*since)
	if err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if flags.NArg() > 1 || flags.NArg() == 0 && *runID == "" && window == 0 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory trace (<task> | --run ID | --since 7d) [--tracker T] [--steps] [--out DIR] [--json]")}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return err
	}
	j, err := a.openJournal(def, sd)
	if err != nil {
		return err
	}
	defer j.Close()
	runs, err := j.ListRuns(ctx, maxTraceRuns)
	if err != nil {
		return fmt.Errorf("list runs: %w", err)
	}
	ref := parseTaskRef(cleanIssueRef(flags.Arg(0)), *tracker)
	runs = slices.DeleteFunc(runs, func(r runtimekit.RunRecord) bool {
		return *runID != "" && string(r.RunID) != *runID ||
			ref.ID != "" && (r.TaskID != ref.ID || ref.Tracker != "" && r.Tracker != ref.Tracker) ||
			window > 0 && r.StartedAt.Before(time.Now().Add(-window))
	})
	traces, err := readTraces(sd.LogsDir(), runs)
	if err != nil {
		return err
	}
	switch {
	case *out != "":
		return a.exportTraces(*out, traces)
	case jsonOut || *localJSON:
		line, err := redact.EncodeJSONLine(traces)
		if err != nil {
			return err
		}
		_, err = a.Stdout.Write(line)
		return err
	case len(traces) == 0:
		fmt.Fprintln(a.Stdout, "no runs found")
		return nil
	}
	for _, t := range traces {
		fmt.Fprintln(a.Stdout, redact.String(formatTrace(t, *steps)))
	}
	return nil
}

// readTraces groups runs, which come newest first, by task and reads the record of each.
func readTraces(logsDir string, runs []runtimekit.RunRecord) ([]taskTrace, error) {
	traces := []taskTrace{}
	index := map[string]int{}
	for _, r := range slices.Backward(runs) {
		task := ""
		key := "run:" + string(r.RunID)
		if r.TaskID != "" {
			task = core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}.String()
			key = "task:" + task
		}
		i, ok := index[key]
		if !ok {
			i = len(traces)
			index[key] = i
			traces = append(traces, taskTrace{Task: task})
		}
		rt, err := readRunTrace(filepath.Join(logsDir, string(r.RunID)), r)
		if err != nil {
			return nil, fmt.Errorf("read the record of run %s: %w", r.RunID, err)
		}
		traces[i].Runs = append(traces[i].Runs, rt)
	}
	return traces, nil
}

// readRunTrace reads the record of r in dir. A run that never started its agent has none.
func readRunTrace(dir string, r runtimekit.RunRecord) (runTrace, error) {
	rt := runTrace{
		Run: string(r.RunID), Node: r.Node, Stage: r.Stage, Agent: r.Agent, Model: r.Model, Harness: r.Harness, Version: r.Version,
		State: string(r.State), Outcome: r.Outcome, Note: r.Note, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Usage: r.Usage,
	}
	prompt, err := os.ReadFile(filepath.Join(dir, runtimekit.RunPromptFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return rt, err
	}
	if rt.Reports, err = runtimekit.ReadRunReports(filepath.Join(dir, runtimekit.RunReportsFile)); err != nil {
		return rt, err
	}
	var log fs.File
	if log, err = os.Open(filepath.Join(dir, "output.log")); errors.Is(err, fs.ErrNotExist) {
		log, err = os.Open(os.DevNull)
	}
	if err != nil {
		return rt, err
	}
	defer log.Close()
	if rt.Trajectory, err = runtimekit.ReadTrajectory(string(prompt), log); err != nil {
		return rt, err
	}
	t := &rt.Trajectory
	t.SessionID = string(r.RunID)
	t.Agent.Name = r.Harness
	if t.Agent.ModelName == "" {
		t.Agent.ModelName = r.Model
	}
	t.FinalMetrics = &runtimekit.TrajectoryMetrics{CompletionTokens: r.Usage.OutputTokens, CostUSD: r.Usage.CostUSD, Steps: len(t.Steps)}
	t.Extra = map[string]any{
		"factory": r.Factory, "environment": r.Environment, "task": core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}.String(), "stage": r.Stage,
		"node": r.Node, "agent": r.Agent, "state": string(r.State), "outcome": r.Outcome, "usage": r.Usage, "reports": rt.Reports,
	}
	return rt, nil
}

var unsafePathChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// exportTraces writes one directory per task: trace.txt with every step, and the trajectory of each run.
func (a *App) exportTraces(out string, traces []taskTrace) error {
	for _, t := range traces {
		name := t.Task
		if name == "" {
			name = t.Runs[0].Run
		}
		dir := filepath.Join(out, unsafePathChars.ReplaceAllString(name, "-"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create trace dir: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "trace.txt"), []byte(redact.String(formatTrace(t, true))), 0o600); err != nil {
			return fmt.Errorf("write trace: %w", err)
		}
		for i, r := range t.Runs {
			if len(r.Trajectory.Steps) == 0 {
				continue // the agent never started
			}
			raw, err := redact.EncodeJSONLine(r.Trajectory)
			if err != nil {
				return err
			}
			file := fmt.Sprintf("%02d-%s.trajectory.json", i+1, unsafePathChars.ReplaceAllString(r.Node, "-"))
			if err := os.WriteFile(filepath.Join(dir, file), raw, 0o600); err != nil {
				return fmt.Errorf("write trajectory: %w", err)
			}
		}
		fmt.Fprintf(a.Stdout, "%s: %d run(s) -> %s\n", name, len(t.Runs), dir)
	}
	if len(traces) == 0 {
		fmt.Fprintln(a.Stdout, "no runs found")
	}
	return nil
}

func formatTrace(t taskTrace, steps bool) string {
	var b strings.Builder
	var usage core.RunUsage
	for _, r := range t.Runs {
		usage.InputTokens += r.Usage.InputTokens
		usage.OutputTokens += r.Usage.OutputTokens
		usage.CacheTokens += r.Usage.CacheTokens
		usage.CostUSD += r.Usage.CostUSD
	}
	title := t.Task
	if title == "" {
		title = "run without a task"
	}
	fmt.Fprintf(&b, "%s: %d run(s)%s\n", title, len(t.Runs), formatUsage(usage))
	for i, r := range t.Runs {
		formatRun(&b, i+1, r, steps)
	}
	return b.String()
}

func formatRun(b *strings.Builder, n int, r runTrace, steps bool) {
	fmt.Fprintf(b, "\n%d. %s", n, r.Node)
	if r.Stage != "" {
		fmt.Fprintf(b, " (stage %s)", r.Stage)
	}
	fmt.Fprintf(b, ": %s", r.State)
	if r.Outcome != "" {
		fmt.Fprintf(b, ", outcome %s", r.Outcome)
	}
	if !r.FinishedAt.IsZero() {
		fmt.Fprintf(b, ", %s", r.FinishedAt.Sub(r.StartedAt).Round(time.Second))
	}
	fmt.Fprintf(b, "%s\n   %s at %s by %s (%s)%s\n", formatUsage(r.Usage), r.Run, r.StartedAt.UTC().Format(time.RFC3339),
		r.Agent, strings.TrimSpace(r.Harness+" "+r.Model), toolCounts(r.Trajectory))
	if r.Version != "" {
		fmt.Fprintf(b, "   definition %s\n", r.Version)
	}
	if steps {
		for _, s := range r.Trajectory.Steps {
			formatStep(b, s)
		}
	}
	for _, rep := range r.Reports {
		verdict := strings.Join(rep.Effects, ", ")
		switch {
		case rep.Error != "":
			verdict = "refused: " + rep.Error
		case verdict == "":
			verdict = rep.Result
		}
		fmt.Fprintf(b, "   %s %s %s: %s\n", rep.At.Format(time.TimeOnly), rep.Kind, rep.Name, verdict)
		if s := rep.Summary(); s != "" {
			b.WriteString(indent(s, "      "))
		}
	}
	if len(r.Reports) == 0 && r.Note != "" {
		b.WriteString(indent(r.Note, "   note: "))
	}
}

// maxStepText bounds one text of a printed step; the exported trajectory keeps it whole.
const maxStepText = 600

func formatStep(b *strings.Builder, s runtimekit.TrajectoryStep) {
	if s.Reasoning != "" {
		b.WriteString(indent(clip(s.Reasoning), fmt.Sprintf("   #%d thinks: ", s.ID)))
	}
	if s.Message != "" {
		b.WriteString(indent(clip(s.Message), fmt.Sprintf("   #%d %s: ", s.ID, s.Source)))
	}
	for _, c := range s.ToolCalls {
		b.WriteString(indent(clip(formatArguments(c.Arguments)), fmt.Sprintf("   #%d calls %s ", s.ID, c.Name)))
	}
	if s.Observation == nil {
		return
	}
	for _, r := range s.Observation.Results {
		lead := "      -> "
		if r.Extra["is_error"] == true {
			lead = "      -> error: "
		}
		b.WriteString(indent(clip(r.Content), lead))
	}
}

func formatArguments(args map[string]any) string {
	if cmd, ok := args["command"].(string); ok && len(args) == 1 {
		return cmd
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return err.Error()
	}
	return b.String()
}

// clip keeps the start and the end of a long text.
func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxStepText {
		return s
	}
	half := maxStepText / 2
	return strings.ToValidUTF8(s[:half], "") + " [...] " + strings.ToValidUTF8(s[len(s)-half:], "")
}

// indent writes lead before the first line of s and as much space before the others.
func indent(s, lead string) string {
	return lead + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n"+strings.Repeat(" ", min(len(lead), 9))) + "\n"
}

func toolCounts(t runtimekit.Trajectory) string {
	counts := map[string]int{}
	var names []string
	for _, s := range t.Steps {
		for _, c := range s.ToolCalls {
			if counts[c.Name]++; counts[c.Name] == 1 {
				names = append(names, c.Name)
			}
		}
	}
	slices.SortStableFunc(names, func(a, b string) int { return counts[b] - counts[a] })
	out := fmt.Sprintf(", %d steps", len(t.Steps))
	for i, n := range names {
		sep := ", "
		if i == 0 {
			sep = ": "
		}
		out += fmt.Sprintf("%s%s x%d", sep, n, counts[n])
	}
	return out
}

func formatUsage(u core.RunUsage) string {
	if u.IsZero() {
		return ""
	}
	return fmt.Sprintf(", %d in / %d out / %d cached tokens, $%.3f", u.InputTokens, u.OutputTokens, u.CacheTokens, u.CostUSD)
}
