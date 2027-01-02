package orchestratorkit

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// serveRun opens the socket of a run for what its agent cannot do by itself and exports it in env:
// questions when the role may ask, and reports when the executor relays the socket.
func (d *driver) serveRun(ctx context.Context, meta runtimekit.RunMeta, ws runtimekit.Workspace, branch string, asks bool, env map[string]string) (stop func(), err error) {
	asks = asks && meta.Task.ID != ""
	relay := d.ex.Caps().Relay
	if !asks && !relay {
		return func() {}, nil
	}
	mux := http.NewServeMux()
	if asks {
		mux.Handle("POST "+askkit.AskPath, askkit.AskHandler(func(ctx context.Context, ev core.Event) (int, error) { return d.applyAsk(ctx, meta, ev) }))
	}
	if relay {
		mux.Handle("POST "+runtimekit.ReportPath, runtimekit.ReportHandler(func(ctx context.Context, r runtimekit.RunReport) (*core.TickResult, error) {
			if _, inTarget := d.containerExecutor(); !inTarget && r.Kind == runtimekit.ReportOutcome {
				if err := PushForOutcome(ctx, d.eng, d.def, d.runBinding(meta.Environment, meta.Node, ws, branch), r.Name); err != nil {
					return nil, err
				}
			}
			return d.applyReport(ctx, meta, r)
		}))
		mux.Handle("POST "+runtimekit.RecordPath, runtimekit.RecordHandler(filepath.Join(ws.ConfigDir, runtimekit.RunReportsFile)))
	}
	sock, stop, err := runtimekit.ServeRun(ctx, ws.ConfigDir, mux)
	if err != nil {
		return nil, err
	}
	run := runtimekit.RunEnv{}
	if asks {
		run.AskSocket = sock
	}
	if relay {
		run.ReportSocket = sock
	}
	run.Apply(env)
	return stop, nil
}

func (d *driver) applyAsk(ctx context.Context, meta runtimekit.RunMeta, ev core.Event) (int, error) {
	if ev.Environment == "" {
		ev.Environment = meta.Environment
	}
	if ev.Task.ID == "" {
		ev.Task = meta.Task
	}
	pr, err := d.eng.ProcessEvent(ctx, ev, nil, core.ProcessOpts{})
	if err != nil || pr.Tick == nil {
		return 0, err
	}
	return pr.Tick.Applied, nil
}

// applyReport applies an outcome or an action of the running agent, as `factory outcome` does itself
// where it reaches the tracker. The task, the node and the stage are those of the run, whatever the agent sent.
func (d *driver) applyReport(ctx context.Context, meta runtimekit.RunMeta, r runtimekit.RunReport) (*core.TickResult, error) {
	rep := core.OutcomeReport{Node: meta.Node, LaunchStage: meta.Stage, Note: r.Note, Data: r.Data}
	var dl core.Delivery
	var err error
	switch r.Kind {
	case runtimekit.ReportOutcome:
		rep.Outcome = r.Name
		err = core.ValidateOutcomeInputs(d.cw, meta.Node, r.Name, r.Note, r.Data)
		dl = core.OutcomeDelivery(meta.Environment, meta.Task, rep, time.Now().UTC())
	case runtimekit.ReportAction:
		err = core.ValidateActionInputs(d.cw, meta.Node, r.Name, r.Note, r.Data)
		dl = core.ActionDelivery(meta.Environment, meta.Task, r.Name, rep, time.Now().UTC())
	default:
		err = fmt.Errorf("unknown report %q", r.Kind)
	}
	if err != nil {
		return nil, err
	}
	dl.Run.ActiveRunID = string(meta.RunID)
	dl.Event.Data[runtimekit.DataSeen] = meta.Seen
	// An agent that stops waiting must not leave half of the effects applied. run.start effects wait for
	// the end of the run, whose run.finished starts the next nodes (core.DataApplied).
	pr, err := d.eng.ProcessEvent(context.WithoutCancel(ctx), dl.Event, dl.Run, core.ProcessOpts{LeaveFollowUps: true, Runs: runControl{d: d}})
	if err != nil {
		return nil, err
	}
	return pr.Tick, nil
}
