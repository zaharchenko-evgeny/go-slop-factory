package ui

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestReaderTasksAndTaskDetail(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	r := &Reader{srv: e.srv}

	info, err := r.Tasks(ctx)
	must(t, err)
	if info.Total != 2 || info.Overdue != 1 || len(info.Stages) != 1 || info.Stages[0].Stage != "in-dev" {
		t.Fatalf("tasks = %+v", info)
	}

	d, err := r.TaskDetail(ctx, "md", "T-1")
	must(t, err)
	if d.Task.ID != "T-1" || d.Task.Title != "Slow task" || len(d.Runs) != 1 || d.Runs[0].RunID != "run-1" {
		t.Fatalf("detail = %+v", d)
	}
	if _, err := r.TaskDetail(ctx, "nope", "T-1"); err == nil {
		t.Fatal("unknown tracker: want error")
	}

	fi, err := r.FactoryInfo(ctx)
	must(t, err)
	if fi.Name != "demo" {
		t.Fatalf("factory = %+v", fi)
	}
	fs, err := r.Factories(ctx)
	must(t, err)
	if len(fs) != 1 || fs[0].Name != "demo" {
		t.Fatalf("factories = %+v", fs)
	}
}

func TestFilterTasks(t *testing.T) {
	info := TasksInfo{
		Stages: []StageGroup{
			{Stage: "in-dev", Kind: "working", Tasks: []TaskCard{
				{ID: "A", Environment: "main", Overdue: true},
				{ID: "B", Environment: "side"},
			}},
			{Stage: "in-review", Kind: "working", Tasks: []TaskCard{
				{ID: "C", Environment: "main", Overdue: true},
			}},
		},
		Total: 3, Overdue: 2, Errors: []string{"env x: down"},
	}

	all := FilterTasks(info, "", "")
	if all.Total != 3 || all.Overdue != 2 || len(all.Stages) != 2 {
		t.Fatalf("no filter = %+v", all)
	}

	side := FilterTasks(info, "side", "")
	if side.Total != 1 || side.Overdue != 0 || len(side.Stages[0].Tasks) != 1 || side.Stages[0].Tasks[0].ID != "B" || len(side.Stages[1].Tasks) != 0 {
		t.Fatalf("env filter = %+v", side)
	}

	review := FilterTasks(info, "main", "in-review")
	if review.Total != 1 || review.Overdue != 1 || len(review.Stages) != 1 || review.Stages[0].Tasks[0].ID != "C" {
		t.Fatalf("env+stage filter = %+v", review)
	}
	if len(review.Errors) != 1 || review.Errors[0] != "env x: down" {
		t.Fatalf("errors lost: %+v", review.Errors)
	}
	if len(info.Stages[0].Tasks) != 2 {
		t.Fatal("input mutated")
	}
}

func TestCollectOverviewSurvivesFailingFactory(t *testing.T) {
	ok := func(ctx context.Context) (core.SurfaceStatus, TasksInfo, error) {
		return core.SurfaceStatus{Surface: "local", Running: true}, TasksInfo{Total: 4, Stages: []StageGroup{}, Errors: []string{}}, nil
	}
	offline := func(ctx context.Context) (core.SurfaceStatus, TasksInfo, error) {
		return core.SurfaceStatus{}, TasksInfo{}, errors.New("air unreachable")
	}
	ov := CollectOverview(context.Background(), func() time.Time { return now }, []OverviewInput{
		{Name: "zeta", Dir: "/z", Surface: "local", Load: ok},
		{Name: "alpha", Dir: "/a", Surface: "air", Load: offline},
	})

	if !ov.GeneratedAt.Equal(now) || len(ov.Factories) != 2 {
		t.Fatalf("overview = %+v", ov)
	}
	a, z := ov.Factories[0], ov.Factories[1]
	if a.Name != "alpha" || a.Error != "air unreachable" || a.Surface != "air" || a.Tasks.Stages == nil || a.Tasks.Errors == nil {
		t.Fatalf("failed factory = %+v", a)
	}
	if z.Name != "zeta" || z.Error != "" || !z.Status.Running || z.Tasks.Total != 4 || z.Dir != "/z" {
		t.Fatalf("ok factory = %+v", z)
	}
}

func TestCollectOverviewLoadsFactoriesInParallel(t *testing.T) {
	var calls atomic.Int64
	load := func(ctx context.Context) (core.SurfaceStatus, TasksInfo, error) {
		calls.Add(1)
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
			return core.SurfaceStatus{}, TasksInfo{}, ctx.Err()
		}
		return core.SurfaceStatus{Running: true}, TasksInfo{Stages: []StageGroup{}, Errors: []string{}}, nil
	}
	entries := []OverviewInput{
		{Name: "delta", Load: load},
		{Name: "alpha", Load: load},
		{Name: "charlie", Load: load},
		{Name: "bravo", Load: load},
	}

	start := time.Now()
	ov := CollectOverview(context.Background(), func() time.Time { return now }, entries)
	elapsed := time.Since(start)

	if calls.Load() != 4 || len(ov.Factories) != 4 {
		t.Fatalf("calls=%d factories=%d", calls.Load(), len(ov.Factories))
	}
	if elapsed >= 700*time.Millisecond {
		t.Fatalf("4 x 250ms factory loads took %v, want < 700ms (loads must overlap)", elapsed)
	}
	for i, want := range []string{"alpha", "bravo", "charlie", "delta"} {
		if got := ov.Factories[i].Name; got != want {
			t.Fatalf("factory %d = %q, want sorted %q", i, got, want)
		}
	}
}

func TestTasksAndOverviewAggregateCosts(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rec, ok := e.journal.(runtimekit.UsageRecorder)
	if !ok {
		t.Fatal("journal does not implement UsageRecorder")
	}
	must(t, rec.RecordRunUsage(ctx, "run-1", core.RunUsage{InputTokens: 1000, OutputTokens: 200, CostUSD: 1.25}))

	r := &Reader{srv: e.srv}
	info, err := r.Tasks(ctx)
	must(t, err)
	if info.CostUSD != 1.25 {
		t.Fatalf("Tasks.CostUSD = %v, want 1.25", info.CostUSD)
	}
	var gotCard float64
	for _, g := range info.Stages {
		for _, tc := range g.Tasks {
			if tc.ID == "T-1" {
				gotCard = tc.CostUSD
			}
		}
	}
	if gotCard != 1.25 {
		t.Fatalf("T-1 CostUSD = %v, want 1.25", gotCard)
	}
	filtered := FilterTasks(info, "main", "in-dev")
	if filtered.CostUSD != 1.25 {
		t.Fatalf("FilterTasks CostUSD = %v, want 1.25", filtered.CostUSD)
	}

	ov := CollectOverview(ctx, func() time.Time { return now }, []OverviewInput{{
		Name: "demo", Dir: "/d", Surface: "local",
		Load: func(ctx context.Context) (core.SurfaceStatus, TasksInfo, error) {
			return core.SurfaceStatus{Running: true}, info, nil
		},
	}})
	if ov.Factories[0].CostUSD != 1.25 {
		t.Fatalf("Overview factory CostUSD = %v, want 1.25", ov.Factories[0].CostUSD)
	}
}
