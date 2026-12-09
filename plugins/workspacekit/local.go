package workspacekit

import (
	"context"
	"errors"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// LocalRunID is the stable run id of a task's persistent local checkout.
func (m *Manager) LocalRunID(taskID string) core.RunID {
	return core.RunID("local-" + vcs.Slugify(taskID, 48))
}

// PrepareLocal prepares, or reuses, the persistent checkout of taskID; nothing tears it down.
// If a reused checkout had HEAD detached by an earlier ReleaseLocal, HEAD is re-attached to branch.
func (m *Manager) PrepareLocal(ctx context.Context, factoryName string, env core.EnvironmentSpec, taskID, branch string) (runtimekit.Workspace, error) {
	if taskID == "" {
		return runtimekit.Workspace{}, errors.New("local checkout needs a task id")
	}
	ws, err := m.Prepare(ctx, runtimekit.WorkspaceSpec{FactoryName: factoryName, RunID: m.LocalRunID(taskID), Environment: env, Branch: branch})
	if err != nil {
		return ws, err
	}
	if branch != "" && ws.WriteRepo != "" {
		dir := ws.RepoDirs[ws.WriteRepo]
		if dir != "" {
			if _, serr := git(ctx, dir, "symbolic-ref", "-q", "HEAD"); serr != nil {
				_, _ = git(ctx, dir, "checkout", "-B", branch, "HEAD")
			}
		}
	}
	return ws, nil
}

// ReleaseLocal frees the task branch held by a persistent local checkout on handback so
// automated daemon runs can check out that branch again. Clean, fully pushed checkouts are
// torn down so a later reopen fetches fresh commits; dirty checkouts or checkouts with
// unpushed local commits detach HEAD to release the branch lock without losing work.
func (m *Manager) ReleaseLocal(ctx context.Context, ws runtimekit.Workspace) error {
	if ws.RootDir == "" {
		return nil
	}
	if _, err := os.Stat(ws.RootDir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	writeDir := ""
	if ws.WriteRepo != "" {
		writeDir = ws.RepoDirs[ws.WriteRepo]
	}
	if writeDir == "" {
		writeDir = ws.WorkDir
	}
	if writeDir != "" {
		status, err := git(ctx, writeDir, "status", "--porcelain")
		unpushed, uerr := git(ctx, writeDir, "rev-list", "HEAD", "--not", "--remotes=origin")
		if err != nil || status != "" || uerr != nil || unpushed != "" {
			if _, derr := git(ctx, writeDir, "checkout", "--detach", "HEAD"); derr != nil {
				return derr
			}
			return nil
		}
	}
	return m.Teardown(ctx, ws)
}

// PushLocal checks hygiene, pushes HEAD of the writable repo to origin's branch (when the repo has
// an origin) and returns the HEAD sha.
func (m *Manager) PushLocal(ctx context.Context, ws runtimekit.Workspace, branch string) (string, error) {
	if ws.WriteRepo == "" {
		return "", errors.New("workspace has no writable repo")
	}
	if branch == "" {
		return "", errors.New("push needs a branch")
	}
	if err := m.VerifyHygiene(ctx, ws); err != nil {
		return "", err
	}
	dir := ws.RepoDirs[ws.WriteRepo]
	head, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, dir, "remote", "get-url", "origin"); err == nil {
		if _, err := git(ctx, dir, "push", "origin", "HEAD:refs/heads/"+branch); err != nil {
			return "", err
		}
		_, _ = git(ctx, dir, "update-ref", "refs/remotes/origin/"+branch, head)
	}
	return head, nil
}
