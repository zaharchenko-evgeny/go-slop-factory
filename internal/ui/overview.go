package ui

import (
	"context"
	"sort"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Reader exposes the factory read model (tasks by stage, task detail, factory info)
// without constructing an HTTP server. Server delegates its data queries through the same seam.
type Reader struct {
	srv *Server
}

// NewReader builds a read-only factory data reader from opts.
func NewReader(opts Options) *Reader { return &Reader{srv: NewServer(opts)} }

func (r *Reader) FactoryInfo(ctx context.Context) (FactoryInfo, error) { return r.srv.factoryInfo(ctx) }
func (r *Reader) Tasks(ctx context.Context) (TasksInfo, error)         { return r.srv.tasks(ctx) }
func (r *Reader) TaskDetail(ctx context.Context, tracker, id string) (TaskDetail, error) {
	return r.srv.taskDetail(ctx, tracker, id)
}
func (r *Reader) Runs(ctx context.Context) ([]RunView, error)           { return r.srv.runs(ctx) }
func (r *Reader) Factories(ctx context.Context) ([]FactoryEntry, error) { return r.srv.factories(ctx) }

// FilterTasks keeps only tasks matching envFilter and stageFilter (empty matches all),
// recomputing Total and Overdue. Stage groups stay in place, possibly empty; Errors are kept.
func FilterTasks(info TasksInfo, envFilter, stageFilter string) TasksInfo {
	out := TasksInfo{Stages: []StageGroup{}, Errors: info.Errors}
	for _, g := range info.Stages {
		if stageFilter != "" && g.Stage != stageFilter {
			continue
		}
		kept := StageGroup{Stage: g.Stage, Kind: g.Kind, Tasks: []TaskCard{}}
		for _, t := range g.Tasks {
			if envFilter != "" && t.Environment != envFilter {
				continue
			}
			kept.Tasks = append(kept.Tasks, t)
			out.Total++
			if t.Overdue {
				out.Overdue++
			}
			out.CostUSD += t.CostUSD
		}
		out.Stages = append(out.Stages, kept)
	}
	return out
}

// FactorySummary is one factory in an Overview.
type FactorySummary struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Dir         string             `json:"dir"`
	Surface     string             `json:"surface"`
	Status      core.SurfaceStatus `json:"status"`
	Tasks       TasksInfo          `json:"tasks"`
	CostUSD     float64            `json:"cost_usd,omitempty"`
	Error       string             `json:"error,omitempty"`
}

// Overview summarizes several factories at one moment.
type Overview struct {
	GeneratedAt time.Time        `json:"generated_at"`
	Factories   []FactorySummary `json:"factories"`
}

// OverviewInput names one factory and how to load its status and tasks.
type OverviewInput struct {
	Name        string
	Description string
	Dir         string
	Surface     string
	Load        func(ctx context.Context) (core.SurfaceStatus, TasksInfo, error)
}

// CollectOverview loads every entry, sorted by name. A failing Load is recorded in
// FactorySummary.Error so one unreachable factory never fails the whole overview.
func CollectOverview(ctx context.Context, now func() time.Time, entries []OverviewInput) Overview {
	sorted := append([]OverviewInput(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	out := Overview{GeneratedAt: now(), Factories: make([]FactorySummary, len(sorted))}
	forEachBounded(len(sorted), maxFactWorkers, func(i int) {
		e := sorted[i]
		sum := FactorySummary{Name: e.Name, Description: e.Description, Dir: e.Dir, Surface: e.Surface}
		status, tasks, err := e.Load(ctx)
		sum.Status, sum.Tasks, sum.CostUSD = status, tasks, tasks.CostUSD
		if err != nil {
			sum.Error = err.Error()
		}
		if sum.Tasks.Stages == nil {
			sum.Tasks.Stages = []StageGroup{}
		}
		if sum.Tasks.Errors == nil {
			sum.Tasks.Errors = []string{}
		}
		out.Factories[i] = sum
	})
	return out
}
