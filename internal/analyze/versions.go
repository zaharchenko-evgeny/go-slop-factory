package analyze

import (
	"sort"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// VersionStats aggregates the finished runs of one node under one version of the definition, so a
// change of the process can be compared with what was before it.
type VersionStats struct {
	Node    string    `json:"node"`
	Version string    `json:"version"`
	Since   time.Time `json:"since"` // its first run in the window
	Runs    int       `json:"runs"`
	Failed  int       `json:"failed"`
	// Lost counts the runs that ended with their daemon, as when a deploy replaces it. They say nothing
	// about the version, so no other count or rate but Runs and Usage includes them.
	Lost int `json:"lost"`
	// Repeats counts the runs for a task that the node had already worked on.
	Repeats       int           `json:"repeats"`
	SuccessRate   float64       `json:"success_rate"`
	P50DurationMs int64         `json:"p50_duration_ms"`
	Usage         core.RunUsage `json:"usage,omitempty"`
}

// versionStats groups runs by node, oldest version first. Runs without a version are left out.
func versionStats(runs []run) []VersionStats {
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].at.Before(runs[j].at) })
	type key struct{ node, version string }
	stats := map[key]*VersionStats{}
	durations := map[key][]float64{}
	succeeded := map[key]int{}
	seen := map[[2]string]bool{}
	order := []key{}
	for _, r := range runs {
		lost := r.state == core.RunStateLost
		visit := [2]string{r.node, r.task}
		repeat := r.task != "" && seen[visit]
		seen[visit] = seen[visit] || !lost
		if r.version == "" {
			continue
		}
		k := key{r.node, r.version}
		vs := stats[k]
		if vs == nil {
			vs = &VersionStats{Node: r.node, Version: r.version, Since: r.at}
			stats[k] = vs
			order = append(order, k)
		}
		vs.Runs++
		addUsage(&vs.Usage, r.usage)
		if lost {
			vs.Lost++
			continue
		}
		if repeat {
			vs.Repeats++
		}
		if r.failed() {
			vs.Failed++
		}
		if r.state == core.RunStateSucceeded {
			succeeded[k]++
		}
		if r.duration > 0 {
			durations[k] = append(durations[k], float64(r.duration.Milliseconds()))
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].node < order[j].node })
	out := make([]VersionStats, 0, len(order))
	for _, k := range order {
		vs := stats[k]
		if ended := vs.Runs - vs.Lost; ended > 0 {
			vs.SuccessRate = float64(succeeded[k]) / float64(ended)
		}
		vs.P50DurationMs = int64(Percentile(durations[k], 50))
		out = append(out, *vs)
	}
	return out
}

// comparableVersions keeps the nodes that ran under more than one version.
func comparableVersions(all []VersionStats) []VersionStats {
	count := map[string]int{}
	for _, v := range all {
		count[v.Node]++
	}
	var out []VersionStats
	for _, v := range all {
		if count[v.Node] > 1 {
			out = append(out, v)
		}
	}
	return out
}
