package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// cmdScript does the whole work of a node whose harness runs a command: it checks that the node may start,
// runs the command here and reports `failed` when it fails. A remote surface without an executor of its own
// uses it, because there only an agent session can run anything.
func (a *App) cmdScript(ctx context.Context, dir, surfaceOverride string, args []string) error {
	g, err := a.openGate(ctx, "script", dir, surfaceOverride, args)
	if err != nil {
		return err
	}
	defer g.f.Close(ctx)
	if !g.eligible {
		return g.refusal()
	}
	def := g.cw.Definition
	harness := runtimekit.Config(def).HarnessOf(def.Workflow.Nodes[g.node].Agent)
	agent, ok := runtimekit.LookupAgent(a.Reg, harness)
	if !ok || !runtimekit.IsScriptAgent(agent) {
		return &ExitError{Code: 2, Err: fmt.Errorf("node %q runs the harness %q, which is no script: use factory begin", g.node, harness)}
	}
	surf, surfName, err := a.resolveSurface(def, g.surface)
	if err != nil {
		return err
	}
	runErr := a.runScript(ctx, g, agent, surfName)
	var exit *exec.ExitError
	if runErr == nil || g.ref.ID == "" || ctx.Err() != nil || !errors.As(runErr, &exit) {
		return runErr
	}
	note := fmt.Sprintf("The script failed with exit code %d.", exit.ExitCode())
	rep := core.OutcomeReport{Node: g.node, LaunchStage: g.facts.Task.Stage, Outcome: outcomeFailed, Note: note}
	if _, err := surf.Submit(ctx, def, core.OutcomeDelivery(g.env, g.ref, rep, time.Now().UTC())); err != nil {
		return errors.Join(runErr, err)
	}
	fmt.Fprintln(a.Stdout, note+" Reported as failed.")
	return &ExitError{Code: 1, Err: errors.New(note)}
}

// outcomeFailed is the outcome of a run that ends without one of its own.
const outcomeFailed = "failed"

func (a *App) runScript(ctx context.Context, g *nodeGate, agent runtimekit.Agent, surface string) error {
	def := g.cw.Definition
	specs, err := runtimekit.EnvSpecs(def, g.env, def.Workflow.Nodes[g.node].Agent)
	if err != nil {
		return err
	}
	env := map[string]string{}
	for name, spec := range specs {
		if spec.Value != "" {
			env[name] = spec.Value
		}
	}
	defDir, err := filepath.Abs(def.Dir)
	if err != nil {
		return err
	}
	maps.Copy(env, map[string]string{
		runtimekit.EnvDir: defDir, runtimekit.EnvSurface: surface, runtimekit.EnvEnv: g.env, runtimekit.EnvTracker: g.ref.Tracker,
		runtimekit.EnvTask: g.ref.ID, runtimekit.EnvStage: g.facts.Task.Stage,
	})
	spec, err := agent.BuildCommand(runtimekit.AgentRunSpec{Node: g.node, Env: env, Settings: runtimekit.NodeSettings(def, g.env, g.node)})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, spec.Binary, spec.Args...)
	cmd.Stdout, cmd.Stderr, cmd.Env = a.Stdout, a.Stderr, os.Environ()
	for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
		cmd.Env = append(cmd.Env, k+"="+spec.Env[k])
	}
	return cmd.Run()
}
