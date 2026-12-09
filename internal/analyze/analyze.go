// Package analyze aggregates journaled runs and JSONL telemetry into a report with
// deterministic, evidence-backed improvement suggestions.
package analyze

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Suggestion thresholds.
const (
	minRuns           = 3
	failureRateLimit  = 0.25
	retryRateLimit    = 0.30
	fixRoundsLimit    = 3
	minPrecondEffects = 3
	precondRateLimit  = 0.25
	maxTasks          = 10
	severityHigh      = "high"
	severityMedium    = "medium"
	severityLow       = "low"
)

// Options filters the input. Now only stamps Report.GeneratedAt so FromData stays pure.
type Options struct {
	Factory string // when non-empty, keep only records for this factory (or empty factory)
	Since   time.Time
	Now     time.Time
}

type Report struct {
	GeneratedAt time.Time                     `json:"generated_at"`
	Window      string                        `json:"window"`
	Sources     []string                      `json:"sources"`
	TotalRuns   int                           `json:"total_runs"`
	Nodes       []NodeStats                   `json:"nodes"`
	Stages      []StageStats                  `json:"stages"`
	Tasks       []TaskStats                   `json:"tasks"`
	Effects     EffectStats                   `json:"effects"`
	Evals       []observerkit.EvalObservation `json:"evals"`
	Suggestions []Suggestion                  `json:"suggestions"`
	Prometheus  *PrometheusSnapshot           `json:"prometheus,omitempty"`
}

// NodeStats aggregates finished runs of one node on one agent/model/harness route.
type NodeStats struct {
	Node          string         `json:"node"`
	Agent         string         `json:"agent,omitempty"`
	Model         string         `json:"model,omitempty"`
	Harness       string         `json:"harness,omitempty"`
	Runs          int            `json:"runs"`
	Succeeded     int            `json:"succeeded"`
	Failed        int            `json:"failed"`
	Cancelled     int            `json:"cancelled"`
	Lost          int            `json:"lost"`
	SuccessRate   float64        `json:"success_rate"`
	P50DurationMs int64          `json:"p50_duration_ms"`
	P90DurationMs int64          `json:"p90_duration_ms"`
	Outcomes      map[string]int `json:"outcomes"`
}

// StageStats aggregates transitions out of a stage and how long tasks sat in it.
type StageStats struct {
	Stage         string  `json:"stage"`
	Transitions   int     `json:"transitions"`
	P50AgeMinutes float64 `json:"p50_age_minutes"`
	P90AgeMinutes float64 `json:"p90_age_minutes"`
}

// TaskStats counts finished runs per task. FixRounds sums, over nodes, finished runs beyond the
// first (matching runtimekit.TaskFixRounds).
type TaskStats struct {
	Task       string   `json:"task"`
	Runs       int      `json:"runs"`
	FixRounds  int      `json:"fix_rounds"`
	FailedRuns int      `json:"failed_runs"`
	Nodes      []string `json:"nodes"`
}

type EffectStats struct {
	Applied            int            `json:"applied"`
	PreconditionFailed int            `json:"precondition_failed"`
	Errors             int            `json:"errors"`
	ByKind             map[string]int `json:"by_kind"`
}

type Suggestion struct {
	Category       string `json:"category"` // reliability, routing, stage_bottleneck, eval_regression, preconditions
	Severity       string `json:"severity"` // high, medium, low
	Target         string `json:"target"`   // node route, task, effect kind, or eval suite
	Title          string `json:"title"`
	Evidence       string `json:"evidence"`
	Recommendation string `json:"recommendation"`
}

// run is one execution merged from the journal and telemetry.
type run struct {
	node, agent, model, harness string
	task                        string
	state                       core.RunState
	outcome                     string
	at                          time.Time
	duration                    time.Duration // 0 when unknown
}

func (r run) active() bool {
	return r.state == "" || r.state == core.RunStatePending || r.state == core.RunStateRunning
}

func (r run) failed() bool { return r.state == core.RunStateFailed || r.state == core.RunStateLost }

func setIf(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func fillIf(dst *string, v string) {
	if *dst == "" {
		*dst = v
	}
}

// FromData builds the report. Runs are merged by RunID: the journal row is the base,
// run_start fills its blanks and run_end overrides it. Active runs are left out.
func FromData(runs []runtimekit.RunRecord, telemetry []observerkit.TelemetryRecord, opts Options) Report {
	rep := Report{
		GeneratedAt: opts.Now,
		Window:      "all",
		Sources:     []string{},
		Nodes:       []NodeStats{},
		Stages:      []StageStats{},
		Tasks:       []TaskStats{},
		Effects:     EffectStats{ByKind: map[string]int{}},
		Evals:       []observerkit.EvalObservation{},
		Suggestions: []Suggestion{},
	}
	if !opts.Since.IsZero() {
		rep.Window = "since " + opts.Since.UTC().Format(time.RFC3339)
	}
	if len(runs) > 0 {
		rep.Sources = append(rep.Sources, "journal")
	}
	if len(telemetry) > 0 {
		rep.Sources = append(rep.Sources, "telemetry")
	}
	inWindow := func(t time.Time) bool { return opts.Since.IsZero() || !t.Before(opts.Since) }
	sameFactory := func(f string) bool { return opts.Factory == "" || f == "" || f == opts.Factory }

	merged := map[core.RunID]*run{}
	var order []core.RunID
	get := func(id core.RunID) *run {
		if id == "" { // no id to dedupe on: keep it as its own run
			id = core.RunID(fmt.Sprintf("\x00anon-%d", len(order)))
		}
		if r, ok := merged[id]; ok {
			return r
		}
		r := &run{}
		merged[id] = r
		order = append(order, id)
		return r
	}
	for _, rr := range runs {
		if !sameFactory(rr.Factory) {
			continue
		}
		r := get(rr.RunID)
		r.node, r.agent, r.model, r.harness = rr.Node, rr.Agent, rr.Model, rr.Harness
		r.task = core.TaskRef{Tracker: rr.Tracker, ID: rr.TaskID}.String()
		r.state, r.outcome = rr.State, rr.Outcome
		r.at = rr.StartedAt
		if !rr.FinishedAt.IsZero() {
			r.at = rr.FinishedAt
			if !rr.StartedAt.IsZero() {
				r.duration = rr.FinishedAt.Sub(rr.StartedAt)
			}
		}
	}

	stageAges := map[string][]float64{}
	stageCount := map[string]int{}
	precondByKind := map[string]int{}
	for _, rec := range telemetry {
		at := rec.At
		switch {
		case rec.RunStart != nil:
			s := rec.RunStart
			if !sameFactory(s.Factory) {
				continue
			}
			r := get(s.RunID)
			fillIf(&r.node, s.Node)
			fillIf(&r.agent, s.Agent)
			fillIf(&r.model, s.Model)
			fillIf(&r.harness, s.Harness)
			fillIf(&r.task, s.Task.String())
			if r.at.IsZero() {
				r.at = firstNonZero(s.At, at)
			}
		case rec.RunEnd != nil:
			e := rec.RunEnd
			if !sameFactory(e.Factory) {
				continue
			}
			r := get(e.RunID)
			setIf(&r.node, e.Node)
			setIf(&r.agent, e.Agent)
			setIf(&r.model, e.Model)
			setIf(&r.harness, e.Harness)
			setIf(&r.task, e.Task.String())
			if e.State != "" {
				r.state = e.State
			}
			setIf(&r.outcome, e.Outcome)
			if e.Duration > 0 {
				r.duration = e.Duration
			}
			if t := firstNonZero(e.At, at); !t.IsZero() {
				r.at = t
			}
		case rec.Effect != nil:
			e := rec.Effect
			if !sameFactory(e.Factory) || !inWindow(firstNonZero(e.At, at)) {
				continue
			}
			rep.Effects.ByKind[e.Kind]++
			switch e.Status {
			case "applied":
				rep.Effects.Applied++
			case "precondition_failed":
				rep.Effects.PreconditionFailed++
				precondByKind[e.Kind]++
			case "error":
				rep.Effects.Errors++
			}
		case rec.Stage != nil:
			s := rec.Stage
			if !sameFactory(s.Factory) || s.FromStage == "" || !inWindow(firstNonZero(s.At, at)) {
				continue
			}
			stageCount[s.FromStage]++
			if s.StageAge > 0 {
				stageAges[s.FromStage] = append(stageAges[s.FromStage], s.StageAge.Minutes())
			}
		case rec.Eval != nil:
			if sameFactory(rec.Eval.Factory) && inWindow(firstNonZero(rec.Eval.At, at)) {
				rep.Evals = append(rep.Evals, *rec.Eval)
			}
		}
	}
	sort.SliceStable(rep.Evals, func(i, j int) bool { return rep.Evals[i].At.Before(rep.Evals[j].At) })

	type routeKey struct{ node, agent, model, harness string }
	nodes := map[routeKey]*NodeStats{}
	durations := map[routeKey][]float64{}
	type taskAcc struct {
		stats  TaskStats
		byNode map[string]int
	}
	tasks := map[string]*taskAcc{}
	for _, id := range order {
		r := merged[id]
		if r.active() || !inWindow(r.at) {
			continue
		}
		rep.TotalRuns++
		k := routeKey{r.node, r.agent, r.model, r.harness}
		ns := nodes[k]
		if ns == nil {
			ns = &NodeStats{Node: r.node, Agent: r.agent, Model: r.model, Harness: r.harness, Outcomes: map[string]int{}}
			nodes[k] = ns
		}
		ns.Runs++
		switch r.state {
		case core.RunStateSucceeded:
			ns.Succeeded++
		case core.RunStateFailed:
			ns.Failed++
		case core.RunStateCancelled:
			ns.Cancelled++
		case core.RunStateLost:
			ns.Lost++
		}
		if r.outcome != "" {
			ns.Outcomes[r.outcome]++
		}
		if r.duration > 0 {
			durations[k] = append(durations[k], float64(r.duration.Milliseconds()))
		}
		if r.task == "" {
			continue
		}
		ta := tasks[r.task]
		if ta == nil {
			ta = &taskAcc{stats: TaskStats{Task: r.task}, byNode: map[string]int{}}
			tasks[r.task] = ta
		}
		ta.stats.Runs++
		ta.byNode[r.node]++
		if r.failed() {
			ta.stats.FailedRuns++
		}
	}

	for k, ns := range nodes {
		ns.SuccessRate = float64(ns.Succeeded) / float64(ns.Runs)
		ns.P50DurationMs = int64(Percentile(durations[k], 50))
		ns.P90DurationMs = int64(Percentile(durations[k], 90))
		rep.Nodes = append(rep.Nodes, *ns)
	}
	sort.Slice(rep.Nodes, func(i, j int) bool {
		a, b := rep.Nodes[i], rep.Nodes[j]
		return strings.Join([]string{a.Node, a.Agent, a.Model, a.Harness}, "\x00") <
			strings.Join([]string{b.Node, b.Agent, b.Model, b.Harness}, "\x00")
	})

	for stage, n := range stageCount {
		rep.Stages = append(rep.Stages, StageStats{
			Stage: stage, Transitions: n,
			P50AgeMinutes: Percentile(stageAges[stage], 50),
			P90AgeMinutes: Percentile(stageAges[stage], 90),
		})
	}
	sort.Slice(rep.Stages, func(i, j int) bool { return rep.Stages[i].Stage < rep.Stages[j].Stage })

	for _, ta := range tasks {
		for node, n := range ta.byNode {
			ta.stats.FixRounds += n - 1
			ta.stats.Nodes = append(ta.stats.Nodes, node)
		}
		sort.Strings(ta.stats.Nodes)
		rep.Tasks = append(rep.Tasks, ta.stats)
	}
	sort.Slice(rep.Tasks, func(i, j int) bool {
		a, b := rep.Tasks[i], rep.Tasks[j]
		if a.FixRounds != b.FixRounds {
			return a.FixRounds > b.FixRounds
		}
		if a.Runs != b.Runs {
			return a.Runs > b.Runs
		}
		return a.Task < b.Task
	})
	// Suggestions look at every task, not only the top ones shown.
	rep.Suggestions = suggest(rep, precondByKind)
	if len(rep.Tasks) > maxTasks {
		rep.Tasks = rep.Tasks[:maxTasks]
	}
	return rep
}

func firstNonZero(ts ...time.Time) time.Time {
	for _, t := range ts {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// Percentile returns the nearest-rank p-th percentile (0 < p <= 100) of vs; 0 when empty.
func Percentile(vs []float64, p float64) float64 {
	if len(vs) == 0 {
		return 0
	}
	s := append([]float64(nil), vs...)
	sort.Float64s(s)
	rank := int(math.Ceil(p / 100 * float64(len(s))))
	return s[min(max(rank, 1), len(s))-1]
}

func route(n NodeStats) string {
	parts := []string{n.Node}
	for _, p := range []string{n.Agent, n.Model, n.Harness} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "/")
}

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

func suggest(rep Report, precondByKind map[string]int) []Suggestion {
	out := []Suggestion{}
	for _, n := range rep.Nodes {
		if n.Runs < minRuns {
			continue
		}
		if fails := n.Failed + n.Lost; float64(fails)/float64(n.Runs) >= failureRateLimit {
			rate := float64(fails) / float64(n.Runs)
			sev := severityMedium
			if rate >= 0.5 {
				sev = severityHigh
			}
			out = append(out, Suggestion{
				Category: "reliability", Severity: sev, Target: route(n),
				Title:          fmt.Sprintf("Node %s fails %s of runs", n.Node, pct(rate)),
				Evidence:       fmt.Sprintf("%d of %d runs failed or were lost (%d failed, %d lost)", fails, n.Runs, n.Failed, n.Lost),
				Recommendation: "Read the failed runs' logs; fix the prompt, tools or executor setup for this node before adding more work to it.",
			})
		}
		if retries := n.Outcomes["retry"]; float64(retries)/float64(n.Runs) >= retryRateLimit {
			rate := float64(retries) / float64(n.Runs)
			out = append(out, Suggestion{
				Category: "routing", Severity: severityMedium, Target: route(n),
				Title:          fmt.Sprintf("Node %s asks for a retry in %s of runs", n.Node, pct(rate)),
				Evidence:       fmt.Sprintf("%d of %d runs ended with outcome \"retry\"", retries, n.Runs),
				Recommendation: "Route this node to a stronger model or agent, or split its task so one run can finish it.",
			})
		}
	}
	for _, t := range rep.Tasks {
		if t.FixRounds < fixRoundsLimit {
			continue
		}
		sev := severityMedium
		if t.FixRounds >= 2*fixRoundsLimit {
			sev = severityHigh
		}
		out = append(out, Suggestion{
			Category: "stage_bottleneck", Severity: sev, Target: t.Task,
			Title:          fmt.Sprintf("Task %s needed %d fix rounds", t.Task, t.FixRounds),
			Evidence:       fmt.Sprintf("%d runs across nodes %s, %d failed", t.Runs, strings.Join(t.Nodes, ", "), t.FailedRuns),
			Recommendation: "Check why review or CI keeps sending this task back; tighten the spec or the implement node's checks.",
		})
	}
	kinds := make([]string, 0, len(precondByKind))
	for k := range precondByKind {
		kinds = append(kinds, k)
	}
	for _, kind := range kinds {
		failed, total := precondByKind[kind], rep.Effects.ByKind[kind]
		if failed < minPrecondEffects || float64(failed)/float64(total) < precondRateLimit {
			continue
		}
		out = append(out, Suggestion{
			Category: "preconditions", Severity: severityMedium, Target: kind,
			Title:          fmt.Sprintf("%s effects often fail their precondition", kind),
			Evidence:       fmt.Sprintf("%d of %d %s effects failed a precondition", failed, total, kind),
			Recommendation: "Rules emit this effect on stale state; add a guard to the rule or re-read tracker state before deciding.",
		})
	}
	latest := map[string]observerkit.EvalObservation{} // Evals are sorted by time, so the last one wins
	for _, e := range rep.Evals {
		latest[e.Suite] = e
	}
	for suite, e := range latest {
		if e.DeltaRate >= 0 {
			continue
		}
		sev := severityMedium
		if e.DeltaRate <= -0.1 {
			sev = severityHigh
		} else if e.DeltaRate > -0.02 {
			sev = severityLow
		}
		out = append(out, Suggestion{
			Category: "eval_regression", Severity: sev, Target: suite,
			Title:          fmt.Sprintf("Eval suite %s regressed by %.1f points", suite, -e.DeltaRate*100),
			Evidence:       fmt.Sprintf("candidate %s passed %d of %d (%s), delta %+.1f points vs %s", e.Candidate, e.Passed, e.Tasks, pct(e.PassRate), e.DeltaRate*100, e.Baseline),
			Recommendation: "Compare the failing tasks against the baseline before promoting the candidate.",
		})
	}
	rank := map[string]int{severityHigh: 0, severityMedium: 1, severityLow: 2}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Severity] != rank[b.Severity] {
			return rank[a.Severity] < rank[b.Severity]
		}
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		return a.Title < b.Title
	})
	return out
}

// LoadJSONL reads telemetry records. A missing file yields nil, nil; corrupt lines are skipped.
func LoadJSONL(path string) ([]observerkit.TelemetryRecord, error) {
	recs, _, err := LoadJSONLCount(path)
	return recs, err
}

// LoadJSONLCount is LoadJSONL that also reports how many corrupt lines it skipped.
func LoadJSONLCount(path string) ([]observerkit.TelemetryRecord, int, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("open telemetry: %w", err)
	}
	defer f.Close()
	var recs []observerkit.TelemetryRecord
	skipped := 0
	br := bufio.NewReader(f)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var r observerkit.TelemetryRecord
			if json.Unmarshal(line, &r) == nil && r.Type != "" {
				recs = append(recs, r)
			} else {
				skipped++
			}
		}
		if rerr == io.EOF {
			return recs, skipped, nil
		}
		if rerr != nil {
			return recs, skipped, fmt.Errorf("read telemetry: %w", rerr)
		}
	}
}
