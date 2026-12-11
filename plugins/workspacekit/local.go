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
	if branch != "" {
		for _, name := range ws.WritableRepos() {
			dir := ws.RepoDirs[name]
			if dir != "" {
				if _, serr := git(ctx, dir, "symbolic-ref", "-q", "HEAD"); serr != nil {
					_, _ = git(ctx, dir, "checkout", "-B", branch, "HEAD")
				}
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
	var writeDirs []string
	for _, name := range ws.WritableRepos() {
		if dir := ws.RepoDirs[name]; dir != "" {
			writeDirs = append(writeDirs, dir)
		}
	}
	if len(writeDirs) == 0 && ws.WorkDir != "" {
		writeDirs = []string{ws.WorkDir}
	}
	keep := false
	for _, dir := range writeDirs {
		status, err := git(ctx, dir, "status", "--porcelain")
		unpushed, uerr := git(ctx, dir, "rev-list", "HEAD", "--not", "--remotes=origin")
		if err != nil || status != "" || uerr != nil || unpushed != "" {
			keep = true
			break
		}
	}
	if keep {
		for _, dir := range writeDirs {
			if _, derr := git(ctx, dir, "checkout", "--detach", "HEAD"); derr != nil {
				return derr
			}
		}
		return nil
	}
	return m.Teardown(ctx, ws)
}

// PushLocal checks hygiene, pushes HEAD of every writable repo (when multiple repos are writable,
// only repos with unpushed commits are pushed) to origin's branch and returns the pushed HEAD sha.
func (m *Manager) PushLocal(ctx context.Context, ws runtimekit.Workspace, branch string) (string, error) {
	wrs := ws.WritableRepos()
	if len(wrs) == 0 {
		return "", errors.New("workspace has no writable repo")
	}
	if branch == "" {
		return "", errors.New("push needs a branch")
	}
	if err := m.VerifyHygiene(ctx, ws); err != nil {
		return "", err
	}
	multi := len(wrs) > 1
	var lastHead, firstHead string
	for _, name := range wrs {
		dir := ws.RepoDirs[name]
		head, err := git(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		if firstHead == "" {
			firstHead = head
		}
		if _, err := git(ctx, dir, "remote", "get-url", "origin"); err == nil {
			if multi {
				unpushed, uerr := git(ctx, dir, "rev-list", "HEAD", "--not", "--remotes=origin")
				if uerr != nil {
					return "", uerr
				}
				if unpushed == "" {
					continue
				}
			}
			if _, err := git(ctx, dir, "push", "origin", "HEAD:refs/heads/"+branch); err != nil {
				return "", err
			}
			_, _ = git(ctx, dir, "update-ref", "refs/remotes/origin/"+branch, head)
			lastHead = head
		}
	}
	if lastHead != "" {
		return lastHead, nil
	}
	return firstHead, nil
}
