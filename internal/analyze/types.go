package analyze

import (
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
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
	Usage       core.RunUsage                 `json:"usage,omitempty"`
	Nodes       []NodeStats                   `json:"nodes"`
	Versions    []VersionStats                `json:"versions"`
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
	Usage         core.RunUsage  `json:"usage,omitempty"`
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
	Task       string        `json:"task"`
	Runs       int           `json:"runs"`
	FixRounds  int           `json:"fix_rounds"`
	FailedRuns int           `json:"failed_runs"`
	Usage      core.RunUsage `json:"usage,omitempty"`
	Nodes      []string      `json:"nodes"`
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
