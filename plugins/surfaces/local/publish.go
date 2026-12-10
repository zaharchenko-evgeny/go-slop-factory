package local

import (
	"context"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type runPublication struct {
	VCS       string        `json:"vcs"`
	Repo      core.RepoSpec `json:"repo"`
	WorkDir   string        `json:"work_dir"`
	ConfigDir string        `json:"config_dir,omitempty"`
	Branch    string        `json:"branch"`
	OpenPR    bool          `json:"open_pr,omitempty"`
	Title     string        `json:"title,omitempty"`
	Body      string        `json:"body,omitempty"`
}

func (d *driver) runPublication(envName string, repo core.RepoSpec, ws runtimekit.Workspace, branch string, openPR bool, facts core.Facts, rep *core.OutcomeReport) (*runPublication, error) {
	name, _, ok := vcs.Resolve(d.eng, envName)
	if !ok {
		return nil, fmt.Errorf("no vcs %q configured to push %s", name, branch)
	}
	body := firstNonEmpty(rep.DataString("summary"), rep.Note)
	if strings.HasPrefix(facts.Task.URL, "http://") || strings.HasPrefix(facts.Task.URL, "https://") {
		body += "\n\nTask: " + facts.Task.URL
	}
	title := firstNonEmpty(rep.DataString("title"), facts.Task.Title)
	return &runPublication{
		VCS: name, Repo: repo, WorkDir: ws.WorkDir, ConfigDir: ws.ConfigDir, Branch: branch, OpenPR: openPR,
		Title: title, Body: strings.TrimSpace(body),
	}, nil
}

func (d *driver) publish(ctx context.Context, run runtimekit.RunRecord, p runPublication) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.checkHalt(ctx, run.StartKey); err != nil {
		return err
	}
	if run.TaskID != "" {
		tracker, _ := d.eng.Tracker(run.Tracker)
		if tracker == nil {
			return fmt.Errorf("tracker %q unavailable for publication", run.Tracker)
		}
		task, err := tracker.ReadTask(ctx, core.TaskRef{Tracker: run.Tracker, ID: run.TaskID})
		if err != nil {
			return fmt.Errorf("read task %s for publication: %w", run.TaskID, err)
		}
		if task.Closed || task.Stage != run.Stage {
			return nil
		}
	}
	rt, ok := vcs.RuntimeFromEngine(d.eng)
	if !ok || rt.Adapters()[p.VCS] == nil {
		return fmt.Errorf("vcs %q unavailable for publication", p.VCS)
	}
	adapter := rt.Adapters()[p.VCS]
	if cex, ok := d.containerExecutor(); ok {
		ws := runtimekit.Workspace{RunID: run.RunID, WorkDir: p.WorkDir, ConfigDir: p.ConfigDir}
		if _, err := cex.PushBranch(ctx, ws, p.Branch); err != nil {
			return fmt.Errorf("push %s: %w", p.Branch, err)
		}
	} else if _, err := adapter.PushBranch(ctx, p.WorkDir, p.Branch); err != nil {
		return fmt.Errorf("push %s: %w", p.Branch, err)
	}
	if !p.OpenPR {
		return nil
	}
	pr, err := adapter.ReadPR(ctx, p.Repo, p.Branch)
	if err != nil {
		return fmt.Errorf("read PR for %s: %w", p.Branch, err)
	}
	if pr != nil && !pr.Merged {
		return nil
	}
	args := map[string]any{"title": p.Title, "body": p.Body}
	if p.Repo.Branch != "" {
		args["base"] = p.Repo.Branch
	}
	return adapter.Apply(ctx, core.Effect{
		Key: core.EffectKey(vcs.EffectPROpen, p.Repo.Name, p.Branch), Kind: vcs.EffectPROpen,
		Target: vcs.PRTargetForRepo(run.Environment, p.Repo, p.Branch), Args: args,
	})
}
