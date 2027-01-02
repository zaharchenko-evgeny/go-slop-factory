package orchestratorkit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// PushForOutcome pushes the commits of a running agent, if its node publishes them, before outcome is
// applied: whoever reacts to it must find them. It runs where the checkout is: in the target for a
// container checkout, which needs no eng, else on the host. The driver pushes again after the run,
// which covers later commits, and it opens the PR.
func PushForOutcome(ctx context.Context, eng *core.Engine, def core.Definition, run runtimekit.RunEnv, outcome string) error {
	if err := pushRunBranch(ctx, eng, def, run); err != nil {
		return fmt.Errorf("outcome %s was not applied: %w; fix it and report the outcome again", outcome, err)
	}
	return nil
}

func pushRunBranch(ctx context.Context, eng *core.Engine, def core.Definition, run runtimekit.RunEnv) error {
	node, ok := def.Workflow.Nodes[run.Node]
	if !ok || !vcs.NodeOutput(node).Pushes() || run.Branch == "" || run.WorkDir == "" {
		return nil
	}
	repos := def.Factory.Environments[run.Env].WriteRepos()
	for _, r := range repos {
		dir := run.WorkDir
		if len(repos) > 1 {
			dir = filepath.Join(run.WorkDir, r.Name)
		}
		ws := runtimekit.Workspace{WorkDir: dir, RepoDirs: map[string]string{r.Name: dir}}
		ahead, err := runScript(ctx, common.ContainerHasUnpushedScript(ws))
		if err != nil {
			return fmt.Errorf("check unpushed commits of %s: %w", r.Name, err)
		}
		if ahead == "0" {
			continue
		}
		if _, err := runScript(ctx, common.ContainerHygieneScript(ws, false)); err != nil {
			return fmt.Errorf("hygiene of %s: %w", r.Name, err)
		}
		if run.Checkout == "container" {
			_, err = runScript(ctx, common.ContainerPushScript(ws, run.Branch))
		} else if name, adapter, ok := vcs.Resolve(eng, run.Env); ok {
			_, err = adapter.PushBranch(ctx, dir, run.Branch)
		} else {
			err = fmt.Errorf("no vcs %q configured", name)
		}
		if err != nil {
			return fmt.Errorf("push %s (%s): %w", run.Branch, r.Name, err)
		}
	}
	return nil
}

// runScript runs a workspace script of the executors from inside the run.
func runScript(ctx context.Context, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}
