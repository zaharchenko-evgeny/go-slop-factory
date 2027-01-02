package pod

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// A report of the agent in the pod reaches the driver over the exec stream, also after a dropped one.
func TestReportsReachTheDriverFromThePod(t *testing.T) {
	ctx := t.Context()
	k := newFakeKube(t)
	k.isLong = func(string) bool { return true }
	k.relaySock, k.failRelays = filepath.Join(t.TempDir(), "pod.sock"), 2
	e := newExec(t, kubekit.PodConfig{}, k)
	var got runtimekit.RunReport
	sock, stop, err := runtimekit.ServeRun(ctx, t.TempDir(), runtimekit.ReportHandler(func(_ context.Context, r runtimekit.RunReport) (*core.TickResult, error) {
		got = r
		return &core.TickResult{Applied: 2}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ws, err := e.Prepare(ctx, specFor(t, "run-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "agent", Env: map[string]string{runtimekit.EnvReportSocket: sock}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Teardown(ctx, ws.RunID) }()
	tick, err := runtimekit.SendReport(ctx, k.relaySock, runtimekit.RunReport{Kind: runtimekit.ReportOutcome, Name: "done"})
	if err != nil || tick.Applied != 2 || got.Name != "done" {
		t.Fatalf("tick = %+v, err = %v, the driver got %+v", tick, err, got)
	}
}
