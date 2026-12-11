package pod

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// annIdleSince marks a reused task pod nobody is running in; PruneIdle ages it out.
const annIdleSince = "factory.idle-since"

func (e *Executor) ContainerCheckout() bool { return true }
func (e *Executor) ReusesTask() bool        { return e.cfg.Reuse }

func (e *Executor) execShell(ctx context.Context, ws runtimekit.Workspace, script string) (Result, error) {
	return e.shell(ctx, e.targetPod(ws.RunID), script)
}

func (e *Executor) HeadSHA(ctx context.Context, ws runtimekit.Workspace) (string, error) {
	script := common.ContainerHeadSHAScript(ws)
	if script == "" {
		return "", nil
	}
	res, err := e.execShell(ctx, ws, script)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

func (e *Executor) HasUnpushedCommits(ctx context.Context, ws runtimekit.Workspace) (bool, error) {
	res, err := e.execShell(ctx, ws, common.ContainerHasUnpushedScript(ws))
	if err != nil {
		return false, fmt.Errorf("check unpushed commits in pod: %w", err)
	}
	return strings.TrimSpace(res.Stdout) != "0", nil
}

func (e *Executor) VerifyHygiene(ctx context.Context, ws runtimekit.Workspace) error {
	detach := false
	if entry, ok := e.book.Get(ws.RunID); ok {
		detach = entry.Spec.Detach
	}
	if _, err := e.execShell(ctx, ws, common.ContainerHygieneScript(ws, detach)); err != nil {
		return fmt.Errorf("hygiene in pod: %w", err)
	}
	return nil
}

func (e *Executor) PushBranch(ctx context.Context, ws runtimekit.Workspace, branch string) (string, error) {
	if branch == "" {
		return "", errors.New("push branch: empty branch")
	}
	res, err := e.execShell(ctx, ws, sourceEnv(ws)+common.ContainerPushScript(ws, branch))
	if err != nil {
		return "", fmt.Errorf("push %s from pod: %w", branch, err)
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

// markIdle stamps a reused pod so PruneIdle can age it out. A pod keeps no state a stop could
// save, so StopTask only marks it; the pod keeps its checkout until ReleaseTask or PruneIdle.
func (e *Executor) markIdle(ctx context.Context, pod string) error {
	_, err := e.kubectl(ctx, "annotate", "pod", pod, "--overwrite", annIdleSince+"="+e.now().UTC().Format(time.RFC3339))
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("mark pod %s idle: %w", pod, err)
	}
	return nil
}

func (e *Executor) StopTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	return e.markIdle(ctx, e.taskPod(taskKey))
}

func (e *Executor) ReleaseTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	return e.deletePod(ctx, e.taskPod(taskKey))
}

func (e *Executor) activePods() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	active := make(map[string]bool, len(e.runs))
	for _, r := range e.runs {
		active[r.pod] = true
	}
	return active
}

// PruneIdle deletes reused task pods idle longer than reuse_ttl, except keepTaskKeys and pods
// a run in this process uses. shortcut: a pod claimed between the list and the delete is lost;
// the next run re-clones, so no state is at risk beyond unpushed commits on a non-leased task.
func (e *Executor) PruneIdle(ctx context.Context, keepTaskKeys []string) (int, error) {
	ttl := e.cfg.ReuseTTLDuration()
	if ttl <= 0 {
		return 0, nil
	}
	res, err := e.kubectl(ctx, "get", "pods", "-l", labelName+"="+labelValue(e.name)+","+labelTask, "-o",
		`jsonpath={range .items[*]}{.metadata.name}{"\t"}{.metadata.annotations.factory\.task}{"\t"}{.metadata.annotations.factory\.idle-since}{"\n"}{end}`)
	if err != nil {
		return 0, fmt.Errorf("prune idle pods: list: %w", err)
	}
	keep := map[string]bool{}
	for _, k := range keepTaskKeys {
		keep[k] = true
	}
	active := e.activePods()
	pruned := 0
	var errs []error
	for _, line := range strings.Split(res.Stdout, "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 3 || f[2] == "" || active[f[0]] || keep[f[1]] {
			continue
		}
		since, perr := time.Parse(time.RFC3339, f[2])
		if perr != nil || e.now().Sub(since) < ttl {
			continue
		}
		if derr := e.deletePod(ctx, f[0]); derr != nil {
			errs = append(errs, derr)
			continue
		}
		pruned++
	}
	return pruned, errors.Join(errs...)
}
