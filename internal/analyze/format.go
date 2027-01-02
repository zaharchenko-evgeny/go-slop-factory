package analyze

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// FormatText renders the report for a terminal.
func FormatText(r Report) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }

	usagePart := ""
	if u := formatUsage(r.Usage); u != "" {
		usagePart = ", " + u
	}
	w("Factory telemetry report (%s, %d runs%s, sources: %s)", r.Window, r.TotalRuns, usagePart, orNone(strings.Join(r.Sources, ", ")))
	if !r.GeneratedAt.IsZero() {
		w("Generated %s", r.GeneratedAt.UTC().Format(time.RFC3339))
	}

	if len(r.Suggestions) > 0 {
		w("\nSuggestions:")
		for _, s := range r.Suggestions {
			w("  [%s] %s: %s", s.Severity, s.Category, s.Title)
			w("      evidence: %s", s.Evidence)
			w("      do: %s", s.Recommendation)
		}
	} else {
		w("\nSuggestions: none")
	}

	if len(r.Nodes) > 0 {
		w("\nNodes:")
		for _, n := range r.Nodes {
			w("  %-32s runs %3d  ok %3.0f%%  fail %d  lost %d  p50 %s  p90 %s%s%s",
				route(n), n.Runs, n.SuccessRate*100, n.Failed, n.Lost,
				ms(n.P50DurationMs), ms(n.P90DurationMs), formatUsageTag(n.Usage), outcomes(n.Outcomes))
		}
	}
	if versions := comparableVersions(r.Versions); len(versions) > 0 {
		w("\nNodes by version of the definition, oldest first:")
		for _, v := range versions {
			ok := "  -"
			if v.Runs > v.Lost {
				ok = fmt.Sprintf("%3.0f%%", v.SuccessRate*100)
			}
			w("  %-20s %-22s since %s  runs %3d  ok %-4s  fail %d  lost %d  repeats %d  p50 %s%s", v.Node, v.Version,
				v.Since.UTC().Format(time.DateOnly), v.Runs, ok, v.Failed, v.Lost, v.Repeats, ms(v.P50DurationMs), formatUsageTag(v.Usage))
		}
	}
	if len(r.Stages) > 0 {
		w("\nStages (time before leaving):")
		for _, s := range r.Stages {
			w("  %-20s transitions %3d  p50 %.0fm  p90 %.0fm", s.Stage, s.Transitions, s.P50AgeMinutes, s.P90AgeMinutes)
		}
	}
	if len(r.Tasks) > 0 {
		w("\nTasks with most rework:")
		for _, t := range r.Tasks {
			w("  %-20s runs %3d  fix rounds %d  failed %d%s  nodes %s", t.Task, t.Runs, t.FixRounds, t.FailedRuns, formatUsageTag(t.Usage), strings.Join(t.Nodes, ","))
		}
	}
	e := r.Effects
	if e.Applied+e.PreconditionFailed+e.Errors > 0 {
		w("\nEffects: applied %d, precondition failed %d, errors %d", e.Applied, e.PreconditionFailed, e.Errors)
	}
	if len(r.Evals) > 0 {
		w("\nEvals:")
		for _, ev := range r.Evals {
			w("  %-20s %s  pass %d/%d (%.0f%%)  delta %+.1f pts", ev.Suite, ev.Candidate, ev.Passed, ev.Tasks, ev.PassRate*100, ev.DeltaRate*100)
		}
	}
	if p := r.Prometheus; p != nil {
		w("\nPrometheus (%s):", p.URL)
		for _, m := range PrometheusMetrics {
			total := 0.0
			for _, s := range p.Metrics[m] {
				total += s.Value
			}
			w("  %-24s series %d  sum %g", m, len(p.Metrics[m]), total)
		}
	}
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func ms(v int64) string { return (time.Duration(v) * time.Millisecond).Round(time.Second).String() }

func formatUsage(u core.RunUsage) string {
	if u.IsZero() {
		return ""
	}
	var parts []string
	if u.InputTokens > 0 || u.OutputTokens > 0 {
		parts = append(parts, fmt.Sprintf("in:%d out:%d", u.InputTokens, u.OutputTokens))
	}
	if u.CostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.4f", u.CostUSD))
	}
	return strings.Join(parts, " ")
}

func formatUsageTag(u core.RunUsage) string {
	if s := formatUsage(u); s != "" {
		return "  " + s
	}
	return ""
}

func outcomes(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return "  outcomes " + strings.Join(parts, " ")
}
