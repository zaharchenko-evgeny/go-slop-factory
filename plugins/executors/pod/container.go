package pod

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// annIdleSince marks a reused task pod nobody is running in; PruneIdle ages it out.
const annIdleSince = "factory.idle-since"

// containerExec runs a script in the run's pod; withEnv sources the run's env file first.
func (e *Executor) containerExec(ctx context.Context, ws runtimekit.Workspace, script string, withEnv bool) (string, error) {
	if withEnv {
		script = sourceEnv(ws) + script
	}
	res, err := e.shell(ctx, e.Target(ws.RunID), script)
	return res.Stdout, err
}

// stopTask leaves a task's pod with no agent running. The pod keeps its checkout until ReleaseTask or PruneIdle.
func (e *Executor) stopTask(ctx context.Context, pod string) error {
	if _, err := e.shell(ctx, pod, stopAgentsScript(agentsDir)); err != nil {
		if kubekit.IsNotFound(err) {
			return nil
		}
		// a pod that does not run has no agent, and refuses the exec
		if st, serr := e.podStatus(ctx, pod); serr != nil || st.phase == "Running" {
			return fmt.Errorf("stop agents in pod %s: %w", pod, err)
		}
	}
	return e.markIdle(ctx, pod)
}

// markIdle stamps a reused pod so PruneIdle can age it out.
func (e *Executor) markIdle(ctx context.Context, pod string) error {
	_, err := e.kubectl(ctx, "annotate", "pod", pod, "--overwrite", annIdleSince+"="+e.now().UTC().Format(time.RFC3339))
	if err != nil && !kubekit.IsNotFound(err) {
		return fmt.Errorf("mark pod %s idle: %w", pod, err)
	}
	return nil
}

// idlePods lists this executor's task pods that carry an idle stamp.
// shortcut: a pod claimed between the last active-set read and the delete is lost; the next run
// re-clones, so no state is at risk beyond unpushed commits on a non-leased task.
func (e *Executor) idlePods(ctx context.Context, skip func(string) bool) ([]common.IdleTarget, error) {
	res, err := e.kubectl(ctx, "get", "pods", "-l", labelName+"="+labelValue(e.name)+","+labelTask, "-o",
		`jsonpath={range .items[*]}{.metadata.name}{"\t"}{.metadata.annotations.factory\.idle-since}{"\n"}{end}`)
	if err != nil {
		return nil, fmt.Errorf("prune idle pods: list: %w", err)
	}
	var idle []common.IdleTarget
	for _, line := range strings.Split(res.Stdout, "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 2 || f[1] == "" || skip(f[0]) {
			continue
		}
		if since, err := time.Parse(time.RFC3339, f[1]); err == nil {
			idle = append(idle, common.IdleTarget{Name: f[0], Since: since})
		}
	}
	return idle, nil
}

func (e *Executor) deleteIdlePod(ctx context.Context, name string) (bool, error) {
	if err := e.deletePod(ctx, name); err != nil {
		return false, err
	}
	return true, nil
}

// newContainers wires the shared container-mode logic to kubectl.
func (e *Executor) newContainers() *common.Containers {
	image := e.cfg.Image
	if image == "" {
		image = e.cfg.PodTemplate
	}
	return &common.Containers{
		Noun: "pod", Name: e.name, Image: image, DefinitionDir: kubekit.DefinitionDir, Config: e.cfg.Config, Book: &e.book, Checkout: true,
		SetupAvailable:      func(runtimekit.WorkspaceSpec) bool { return e.cfg.FactoryImage != "" && e.mountsDefinition() },
		DefinitionAvailable: func(runtimekit.WorkspaceSpec) bool { return e.mountsDefinition() },
		Logf:                e.logf,
		Now:                 func() time.Time { return e.now() },
		OwnName:             func(id core.RunID) string { return podName(e.name, string(id)) }, TaskName: e.taskPod,
		Shell: e.containerExec, StopTarget: e.stopTask, DeleteTarget: e.deletePod,
		ListIdle: e.idlePods, DeleteIfIdle: e.deleteIdlePod, CleanIdle: e.idleClean,
	}
}

// mountsDefinition reports whether this pod sees the definition ConfigMap: it lives in the
// orchestrator's namespace, so a pod elsewhere never starts with it.
func (e *Executor) mountsDefinition() bool {
	ns := e.getenv("POD_NAMESPACE")
	return ns != "" && (e.cfg.Namespace == "" || e.cfg.Namespace == ns)
}

// hasTeamSetup reports whether this pod mounts the definition and that definition carries setup.sh.
func (e *Executor) hasTeamSetup() bool {
	return e.mountsDefinition() && common.TeamSetupPath(e.definitionDir) != ""
}

// idleClean reports whether an idle task pod can be deleted without losing work. An idle pod keeps
// running, so its workspace is still readable: no repository may hold an unpushed commit.
func (e *Executor) idleClean(ctx context.Context, pod string) (bool, error) {
	res, err := e.shell(ctx, pod, common.IdleUnpushedScript)
	if err != nil {
		return false, fmt.Errorf("inspect idle pod %s: %w", pod, err)
	}
	return strings.TrimSpace(res.Stdout) == "0", nil
}
