package orchestratorkit

import (
	"context"
	"errors"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// forgetful is an executor after a restart: it keeps a container per task and knows no run.
type forgetful struct {
	runtimekit.Executor
	runtimekit.ContainerExecutor
	stopped []string
	err     error
}

func (f *forgetful) ContainerCheckout() bool                { return true }
func (f *forgetful) ReusesTask() bool                       { return true }
func (f *forgetful) Stop(context.Context, core.RunID) error { return nil }
func (f *forgetful) StopTask(_ context.Context, key string) error {
	f.stopped = append(f.stopped, key)
	return f.err
}

type noEvents struct{ *memRuns }

func (noEvents) PendingEvents(context.Context) ([]core.Delivery, error) { return nil, nil }

// While the old agent may still run, the run stays active, so no second agent starts beside it.
func TestStaleRunKeepsItsTaskUntilTheReusedContainerIsStopped(t *testing.T) {
	ctx := context.Background()
	runs := newMemRuns(nil)
	id := core.RunID("r1")
	if ok, err := runs.ClaimRun(ctx, runtimekit.RunRecord{RunID: id, Environment: "main", Tracker: "gh", TaskID: "59", Node: "dev"}); !ok || err != nil {
		t.Fatalf("ClaimRun: %v %v", ok, err)
	}
	ex := &forgetful{err: errors.New("the cluster does not answer")}
	d := &driver{sd: statekit.NewStateDirAt(t.TempDir(), "fx"), j: noEvents{runs}, ex: ex}
	if err := d.settleStaleRun(ctx, id); !errors.Is(err, ex.err) {
		t.Fatalf("settleStaleRun = %v, want %v", err, ex.err)
	}
	if len(ex.stopped) != 1 || ex.stopped[0] != taskWorkspaceKey("main", "59") {
		t.Errorf("stopped %v, want the container of the task", ex.stopped)
	}
	if r, _ := runs.GetRun(ctx, id); !r.Active() {
		t.Errorf("the run is %s, want it active", r.State)
	}
}
