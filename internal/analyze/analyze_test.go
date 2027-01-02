package analyze

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	obsjsonl "github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/jsonl"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func jrun(id, task, node string, st core.RunState, outcome string, dur time.Duration) runtimekit.RunRecord {
	return runtimekit.RunRecord{RunID: core.RunID(id), Tracker: "gh", TaskID: task, Node: node, Model: "m1",
		State: st, Outcome: outcome, StartedAt: t0, FinishedAt: t0.Add(dur)}
}

func endRec(id, task, node string, st core.RunState, outcome string, dur time.Duration) observerkit.TelemetryRecord {
	at := t0.Add(dur)
	return observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeRunEnd, At: at, RunEnd: &core.RunEndObservation{
		RunID: core.RunID(id), Task: core.TaskRef{Tracker: "gh", ID: task}, Node: node, Model: "m1",
		State: st, Outcome: outcome, Duration: dur, At: at}}
}

func findSuggestion(r Report, category, target string) *Suggestion {
	for i, s := range r.Suggestions {
		if s.Category == category && s.Target == target {
			return &r.Suggestions[i]
		}
	}
	return nil
}

func TestPercentileNearestRank(t *testing.T) {
	ten := []float64{10, 1, 9, 2, 8, 3, 7, 4, 6, 5}
	cases := []struct {
		vs   []float64
		p    float64
		want float64
	}{
		{ten, 50, 5}, {ten, 90, 9}, {ten, 100, 10},
		{[]float64{42}, 50, 42}, {[]float64{42}, 90, 42},
		{[]float64{1, 2, 3}, 50, 2}, {[]float64{1, 2, 3}, 90, 3},
		{nil, 50, 0},
	}
	for _, c := range cases {
		if got := Percentile(c.vs, c.p); got != c.want {
			t.Errorf("Percentile(%v, %v) = %v, want %v", c.vs, c.p, got, c.want)
		}
	}
	if ten[0] != 10 {
		t.Fatal("Percentile must not reorder its input")
	}
}

func TestMergesJournalAndTelemetryWithoutDoubleCounting(t *testing.T) {
	runs := []runtimekit.RunRecord{
		// Stale journal row still "running"; telemetry has its end.
		{RunID: "r1", Tracker: "gh", TaskID: "1", Node: "implement", Agent: "claude", State: core.RunStateRunning, StartedAt: t0},
		jrun("r2", "1", "implement", core.RunStateFailed, "", 4*time.Second),
		// Active with no end anywhere: not counted.
		{RunID: "r3", Tracker: "gh", TaskID: "2", Node: "implement", State: core.RunStateRunning, StartedAt: t0},
	}
	tel := []observerkit.TelemetryRecord{
		{Type: observerkit.TelemetryTypeRunStart, At: t0, RunStart: &core.RunStartObservation{RunID: "r1", Node: "implement", Agent: "claude", Harness: "h", At: t0}},
		{Type: observerkit.TelemetryTypeRunEnd, At: t0, RunEnd: &core.RunEndObservation{RunID: "r1", Node: "implement", Agent: "claude", Harness: "h",
			State: core.RunStateSucceeded, Outcome: "done", Duration: 2 * time.Second, At: t0.Add(2 * time.Second)}},
		// Telemetry-only run.
		endRec("r4", "3", "review", core.RunStateSucceeded, "approve", time.Second),
		// Duplicate run_end for r4 must not count twice.
		endRec("r4", "3", "review", core.RunStateSucceeded, "approve", time.Second),
	}
	rep := FromData(runs, tel, Options{Now: t0})

	if rep.TotalRuns != 3 {
		t.Fatalf("TotalRuns = %d, want 3 (r1, r2, r4)", rep.TotalRuns)
	}
	if !reflect.DeepEqual(rep.Sources, []string{"journal", "telemetry"}) || rep.Window != "all" || !rep.GeneratedAt.Equal(t0) {
		t.Fatalf("header: %+v %q %v", rep.Sources, rep.Window, rep.GeneratedAt)
	}
	var impl, implH *NodeStats
	for i, n := range rep.Nodes {
		switch {
		case n.Node == "implement" && n.Harness == "h":
			implH = &rep.Nodes[i]
		case n.Node == "implement":
			impl = &rep.Nodes[i]
		}
	}
	// r1 took Harness from run_start, so it is a separate route from r2.
	if implH == nil || implH.Runs != 1 || implH.Succeeded != 1 || implH.P50DurationMs != 2000 || implH.Outcomes["done"] != 1 {
		t.Fatalf("r1 route: %+v", implH)
	}
	if impl == nil || impl.Runs != 1 || impl.Failed != 1 || impl.SuccessRate != 0 || impl.P90DurationMs != 4000 {
		t.Fatalf("r2 route (duration from journal timestamps): %+v", impl)
	}
	for _, task := range rep.Tasks {
		if task.Task == "gh:2" {
			t.Fatal("active-only task must not appear")
		}
		if task.Task == "gh:3" && task.Runs != 1 {
			t.Fatalf("duplicate run_end counted: %+v", task)
		}
	}
}

func TestSinceFiltersEverything(t *testing.T) {
	old, recent := t0.Add(-48*time.Hour), t0.Add(time.Hour)
	runs := []runtimekit.RunRecord{
		{RunID: "old", Node: "n", State: core.RunStateFailed, StartedAt: old, FinishedAt: old.Add(time.Second)},
		{RunID: "new", Node: "n", State: core.RunStateSucceeded, StartedAt: recent, FinishedAt: recent.Add(time.Second)},
	}
	tel := []observerkit.TelemetryRecord{
		{Type: observerkit.TelemetryTypeEffect, At: old, Effect: &core.EffectObservation{Kind: "stage.set", Status: "applied", At: old}},
		{Type: observerkit.TelemetryTypeEffect, At: recent, Effect: &core.EffectObservation{Kind: "stage.set", Status: "error", At: recent}},
		{Type: observerkit.TelemetryTypeStageTransition, At: old, Stage: &core.StageTransitionObservation{FromStage: "dev", ToStage: "review", StageAge: time.Hour, At: old}},
		{Type: observerkit.TelemetryTypeEval, At: old, Eval: &observerkit.EvalObservation{Suite: "s", DeltaRate: -0.5, At: old}},
	}
	rep := FromData(runs, tel, Options{Since: t0})
	if rep.TotalRuns != 1 || rep.Nodes[0].Succeeded != 1 {
		t.Fatalf("runs not filtered: %+v", rep.Nodes)
	}
	if rep.Effects.Applied != 0 || rep.Effects.Errors != 1 || rep.Effects.ByKind["stage.set"] != 1 {
		t.Fatalf("effects not filtered: %+v", rep.Effects)
	}
	if len(rep.Stages) != 0 || len(rep.Evals) != 0 || len(rep.Suggestions) != 0 {
		t.Fatalf("old stage/eval leaked: %+v %+v %+v", rep.Stages, rep.Evals, rep.Suggestions)
	}
	if rep.Window != "since 2026-06-01T12:00:00Z" {
		t.Fatalf("Window = %q", rep.Window)
	}
}

func TestStageStats(t *testing.T) {
	var tel []observerkit.TelemetryRecord
	for _, m := range []int{30, 10, 20, 40} {
		tel = append(tel, observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeStageTransition, At: t0,
			Stage: &core.StageTransitionObservation{FromStage: "review", ToStage: "merge", StageAge: time.Duration(m) * time.Minute}})
	}
	tel = append(tel, observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeStageTransition, At: t0,
		Stage: &core.StageTransitionObservation{FromStage: "", ToStage: "dev"}}) // initial stage: no dwell
	rep := FromData(nil, tel, Options{})
	want := []StageStats{{Stage: "review", Transitions: 4, P50AgeMinutes: 20, P90AgeMinutes: 40}}
	if !reflect.DeepEqual(rep.Stages, want) {
		t.Fatalf("Stages = %+v, want %+v", rep.Stages, want)
	}
}

func TestSuggestionTriggers(t *testing.T) {
	var runs []runtimekit.RunRecord
	add := func(id, task, node string, st core.RunState, outcome string) {
		runs = append(runs, jrun(id, task, node, st, outcome, time.Second))
	}
	// flaky: 2 of 4 failed → high reliability.
	add("f1", "10", "flaky", core.RunStateFailed, "")
	add("f2", "11", "flaky", core.RunStateLost, "")
	add("f3", "12", "flaky", core.RunStateSucceeded, "done")
	add("f4", "13", "flaky", core.RunStateSucceeded, "done")
	// retrying: 2 of 5 retry → routing; 1 of 5 failed (20%) → no reliability.
	add("r1", "20", "retrying", core.RunStateSucceeded, "retry")
	add("r2", "21", "retrying", core.RunStateSucceeded, "retry")
	add("r3", "22", "retrying", core.RunStateFailed, "")
	add("r4", "23", "retrying", core.RunStateSucceeded, "done")
	add("r5", "24", "retrying", core.RunStateSucceeded, "done")
	// tiny: 2 of 2 failed, but under the minimum run count.
	add("t1", "30", "tiny", core.RunStateFailed, "retry")
	add("t2", "31", "tiny", core.RunStateFailed, "retry")
	// Task 40: implement once, fix 4 times → 3 fix rounds.
	add("x0", "40", "implement", core.RunStateSucceeded, "done")
	for i := range 4 {
		add(fmt.Sprintf("x%d", i+1), "40", "fix", core.RunStateSucceeded, "done")
	}
	// Task 41: 2 fix rounds → no suggestion.
	for i := range 3 {
		add(fmt.Sprintf("y%d", i), "41", "fixer", core.RunStateSucceeded, "done")
	}

	var tel []observerkit.TelemetryRecord
	eff := func(kind, status string) {
		tel = append(tel, observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeEffect, At: t0, Effect: &core.EffectObservation{Kind: kind, Status: status}})
	}
	for range 3 {
		eff("stage.set", "precondition_failed")
	}
	eff("stage.set", "applied")
	eff("comment.put", "precondition_failed") // 2 of 2, below the count
	eff("comment.put", "precondition_failed")
	for range 10 {
		eff("label.add", "applied")
	}
	eval := func(suite string, delta float64, at time.Time) {
		tel = append(tel, observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeEval, At: at, Eval: &observerkit.EvalObservation{
			Suite: suite, Candidate: "c", Baseline: "b", Tasks: 10, Passed: 6, PassRate: 0.6, DeltaRate: delta, At: at}})
	}
	eval("regressed", -0.2, t0)
	eval("recovered", -0.3, t0)
	eval("recovered", 0.05, t0.Add(time.Hour)) // latest is positive
	eval("slight", -0.01, t0)

	rep := FromData(runs, tel, Options{})

	if s := findSuggestion(rep, "reliability", "flaky/m1"); s == nil || s.Severity != "high" || !strings.Contains(s.Evidence, "2 of 4") {
		t.Fatalf("flaky reliability: %+v", s)
	}
	if s := findSuggestion(rep, "routing", "retrying/m1"); s == nil || !strings.Contains(s.Evidence, "2 of 5") {
		t.Fatalf("retrying routing: %+v", s)
	}
	if s := findSuggestion(rep, "stage_bottleneck", "gh:40"); s == nil || s.Severity != "medium" || !strings.Contains(s.Evidence, "fix, implement") {
		t.Fatalf("fix rounds: %+v", s)
	}
	if s := findSuggestion(rep, "preconditions", "stage.set"); s == nil || !strings.Contains(s.Evidence, "3 of 4") {
		t.Fatalf("preconditions: %+v", s)
	}
	if s := findSuggestion(rep, "eval_regression", "regressed"); s == nil || s.Severity != "high" {
		t.Fatalf("eval regression: %+v", s)
	}
	if s := findSuggestion(rep, "eval_regression", "slight"); s == nil || s.Severity != "low" {
		t.Fatalf("slight regression: %+v", s)
	}
	for _, none := range [][2]string{
		{"reliability", "retrying/m1"}, {"reliability", "tiny/m1"}, {"routing", "tiny/m1"},
		{"stage_bottleneck", "gh:41"}, {"preconditions", "comment.put"}, {"preconditions", "label.add"},
		{"eval_regression", "recovered"},
	} {
		if s := findSuggestion(rep, none[0], none[1]); s != nil {
			t.Errorf("unexpected suggestion: %+v", s)
		}
	}
	if len(rep.Suggestions) != 6 {
		t.Fatalf("want 6 suggestions, got %d: %+v", len(rep.Suggestions), rep.Suggestions)
	}
	if rep.Suggestions[0].Severity != "high" || rep.Suggestions[len(rep.Suggestions)-1].Severity != "low" {
		t.Fatalf("suggestions not ordered by severity: %+v", rep.Suggestions)
	}
	if rep.Tasks[0].Task != "gh:40" || rep.Tasks[0].FixRounds != 3 || rep.Tasks[0].Runs != 5 || !reflect.DeepEqual(rep.Tasks[0].Nodes, []string{"fix", "implement"}) {
		t.Fatalf("top task: %+v", rep.Tasks[0])
	}
	if rep.Effects.PreconditionFailed != 5 || rep.Effects.Applied != 11 || rep.Effects.ByKind["label.add"] != 10 {
		t.Fatalf("effects: %+v", rep.Effects)
	}
	if again := FromData(runs, tel, Options{}); !reflect.DeepEqual(rep, again) {
		t.Fatal("FromData is not deterministic")
	}
}

func TestTasksCappedButSuggestionsSeeAll(t *testing.T) {
	var runs []runtimekit.RunRecord
	for task := range 12 {
		for i := range 4 { // 3 fix rounds each
			runs = append(runs, jrun(fmt.Sprintf("%d-%d", task, i), fmt.Sprintf("%02d", task), "fix", core.RunStateSucceeded, "", time.Second))
		}
	}
	rep := FromData(runs, nil, Options{})
	if len(rep.Tasks) != 10 || rep.Tasks[0].Task != "gh:00" {
		t.Fatalf("tasks = %d, first %+v", len(rep.Tasks), rep.Tasks[0])
	}
	if len(rep.Suggestions) != 12 {
		t.Fatalf("want a suggestion per reworked task, got %d", len(rep.Suggestions))
	}
}

func TestLoadJSONL(t *testing.T) {
	dir := t.TempDir()
	if recs, err := LoadJSONL(filepath.Join(dir, "missing.jsonl")); recs != nil || err != nil {
		t.Fatalf("missing file = %v, %v", recs, err)
	}

	// Write through the real observer so the format stays shared.
	path := filepath.Join(dir, "telemetry.jsonl")
	o, _ := obsjsonl.New("t", map[string]any{"path": path})
	_, _, end := o.StartRun(context.Background(), core.RunStartObservation{RunID: "r1", Node: "n", At: t0})
	end(core.RunEndObservation{RunID: "r1", Node: "n", State: core.RunStateSucceeded, Duration: 3 * time.Second, At: t0})
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("{not json\n\n{\"no\":\"type\"}\n")
	_ = f.Close()
	o.(observerkit.EvalObserver).ObserveEval(context.Background(), observerkit.EvalObservation{Suite: "s", At: t0})

	recs, skipped, err := LoadJSONLCount(path)
	if err != nil || len(recs) != 3 || skipped != 2 {
		t.Fatalf("LoadJSONLCount = %d recs, %d skipped, %v", len(recs), skipped, err)
	}
	if recs[1].RunEnd == nil || recs[1].RunEnd.Duration != 3*time.Second || recs[2].Eval == nil {
		t.Fatalf("records: %+v", recs)
	}
	if rep := FromData(nil, recs, Options{}); rep.TotalRuns != 1 || rep.Nodes[0].P50DurationMs != 3000 {
		t.Fatalf("report from file: %+v", rep)
	}
}

func TestQueryPrometheus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("query") {
		case "factory_runs_total":
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"__name__":"factory_runs_total","node":"review"},"value":[1717243200,"3"]},
				{"metric":{"__name__":"factory_runs_total","node":"implement"},"value":[1717243200,"7"]}]}}`)
		case "factory_effects_total":
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
		case "factory_eval_pass_rate":
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"suite":"s"},"value":[1717243200,"0.75"]}]}}`)
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	snap, err := QueryPrometheus(context.Background(), srv.URL+"/")
	if err != nil {
		t.Fatalf("QueryPrometheus: %v", err)
	}
	runs := snap.Metrics["factory_runs_total"]
	if len(runs) != 2 || runs[0].Labels["node"] != "implement" || runs[0].Value != 7 || runs[1].Value != 3 {
		t.Fatalf("runs samples: %+v", runs)
	}
	if _, ok := runs[0].Labels["__name__"]; ok {
		t.Fatal("__name__ label should be dropped")
	}
	if len(snap.Metrics["factory_effects_total"]) != 0 || snap.Metrics["factory_eval_pass_rate"][0].Value != 0.75 {
		t.Fatalf("snapshot: %+v", snap.Metrics)
	}

	rep := Report{Prometheus: snap}
	if out := FormatText(rep); !strings.Contains(out, "factory_runs_total") || !strings.Contains(out, "sum 10") {
		t.Fatalf("FormatText prometheus: %s", out)
	}
}

func TestQueryPrometheusErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"status":"error","errorType":"bad_data","error":"parse error"}`)
	}))
	defer srv.Close()
	if _, err := QueryPrometheus(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "parse error") {
		t.Fatalf("want parse error, got %v", err)
	}
	srv.Close()
	if _, err := QueryPrometheus(context.Background(), srv.URL); err == nil {
		t.Fatal("want connection error")
	}
}

func TestFormatText(t *testing.T) {
	runs := []runtimekit.RunRecord{
		jrun("a", "1", "implement", core.RunStateFailed, "", time.Minute),
		jrun("b", "2", "implement", core.RunStateFailed, "", time.Minute),
		jrun("c", "3", "implement", core.RunStateSucceeded, "done", 2*time.Minute),
	}
	out := FormatText(FromData(runs, nil, Options{Now: t0}))
	for _, want := range []string{"3 runs", "sources: journal", "[high] reliability", "implement/m1", "p50 1m0s", "outcomes done=1", "Tasks with most rework"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if empty := FormatText(Report{}); !strings.Contains(empty, "Suggestions: none") || !strings.Contains(empty, "sources: none") {
		t.Fatalf("empty report: %s", empty)
	}
}

func TestFromDataAndFormatTextAggregateUsage(t *testing.T) {
	r1 := jrun("a", "1", "implement", core.RunStateSucceeded, "done", time.Minute)
	r1.Usage = core.RunUsage{InputTokens: 1000, OutputTokens: 200, CacheTokens: 500, CostUSD: 0.12}
	r2 := jrun("b", "1", "implement", core.RunStateSucceeded, "done", time.Minute)
	telemetry := []observerkit.TelemetryRecord{{
		Type: observerkit.TelemetryTypeRunEnd,
		At:   t0,
		RunEnd: &core.RunEndObservation{
			RunID: "b", Node: "implement", State: core.RunStateSucceeded, Outcome: "done",
			Usage: core.RunUsage{InputTokens: 500, OutputTokens: 100, CostUSD: 0.08},
		},
	}}
	rep := FromData([]runtimekit.RunRecord{r1, r2}, telemetry, Options{Now: t0})
	if rep.Usage.InputTokens != 1500 || rep.Usage.OutputTokens != 300 || rep.Usage.CacheTokens != 500 || math.Abs(rep.Usage.CostUSD-0.20) > 1e-9 {
		t.Fatalf("report usage = %+v", rep.Usage)
	}
	if len(rep.Nodes) != 1 || rep.Nodes[0].Usage != rep.Usage {
		t.Fatalf("node usage = %+v", rep.Nodes)
	}
	if len(rep.Tasks) != 1 || rep.Tasks[0].Usage != rep.Usage {
		t.Fatalf("task usage = %+v", rep.Tasks)
	}
	out := FormatText(rep)
	if !strings.Contains(out, "in:1500 out:300 $0.2000") {
		t.Fatalf("FormatText missing usage summary:\n%s", out)
	}
}

func TestNodesAreComparedByTheVersionOfTheDefinition(t *testing.T) {
	var runs []runtimekit.RunRecord
	add := func(id, task, node, version string, day int, st core.RunState) {
		r := jrun(id, task, node, st, "", time.Minute)
		r.Version = version
		r.StartedAt, r.FinishedAt = r.StartedAt.AddDate(0, 0, day), r.FinishedAt.AddDate(0, 0, day)
		runs = append(runs, r)
	}
	add("5", "2", "dev", "new", 2, core.RunStateSucceeded)
	add("1", "1", "dev", "old", 0, core.RunStateFailed)
	add("2", "1", "dev", "old", 1, core.RunStateSucceeded)
	add("6", "3", "dev", "old", 2, core.RunStateLost) // a deploy replaced its daemon
	add("7", "3", "dev", "new", 3, core.RunStateSucceeded)
	add("3", "1", "review", "old", 1, core.RunStateSucceeded)
	add("4", "9", "dev", "", 0, core.RunStateSucceeded) // from before versions were recorded
	rep := FromData(runs, nil, Options{Now: t0})
	got := make([]string, 0, len(rep.Versions))
	for _, v := range rep.Versions {
		got = append(got, fmt.Sprintf("%s %s runs=%d failed=%d lost=%d repeats=%d ok=%.1f", v.Node, v.Version, v.Runs, v.Failed, v.Lost, v.Repeats, v.SuccessRate))
	}
	want := []string{"dev old runs=3 failed=1 lost=1 repeats=1 ok=0.5", "dev new runs=2 failed=0 lost=0 repeats=0 ok=1.0", "review old runs=1 failed=0 lost=0 repeats=0 ok=1.0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("versions = %q, want %q", got, want)
	}
	text := FormatText(rep)
	_, table, _ := strings.Cut(text, "by version")
	table, _, _ = strings.Cut(table, "\n\n")
	if !strings.Contains(table, "old") || !strings.Contains(table, "new") || strings.Contains(table, "review") {
		t.Fatalf("report compares the wrong nodes:\n%s", text)
	}
}
