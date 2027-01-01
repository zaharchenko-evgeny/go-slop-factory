package orchestratorkit

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type repoPublication struct {
	Repo    core.RepoSpec `json:"repo"`
	WorkDir string        `json:"work_dir"`
}

type runPublication struct {
	VCS       string            `json:"vcs"`
	Targets   []repoPublication `json:"targets"`
	ConfigDir string            `json:"config_dir,omitempty"`
	Branch    string            `json:"branch"`
	OpenPR    bool              `json:"open_pr,omitempty"`
	Title     string            `json:"title,omitempty"`
	Body      string            `json:"body,omitempty"`
}

func (d *driver) runPublication(ctx context.Context, envName string, repos []core.RepoSpec, ws runtimekit.Workspace, branch string, openPR bool, facts core.Facts, out *agentOutput) (*runPublication, error) {
	name, _, ok := vcs.Resolve(d.eng, envName)
	if !ok {
		return nil, fmt.Errorf("no vcs %q configured to push %s", name, branch)
	}
	var targets []repoPublication
	if len(repos) == 1 {
		dir := ws.RepoDirs[repos[0].Name]
		if dir == "" {
			dir = ws.WorkDir
		}
		targets = []repoPublication{{Repo: repos[0], WorkDir: dir}}
	} else {
		// The agent's own push leaves nothing unpushed, but a repo it changed still needs its PR.
		pre, post := strings.Split(d.readPreWriteHead(ws, out.preHead), "\n"), strings.Split(d.workspaceHead(ctx, ws), "\n")
		moved := func(name string) bool {
			return slices.ContainsFunc(post, func(head string) bool { return strings.HasPrefix(head, name+"=") && !slices.Contains(pre, head) })
		}
		for _, r := range repos {
			dir := ws.RepoDirs[r.Name]
			if dir == "" {
				continue
			}
			ahead, err := d.repoHasUnpushed(ctx, ws, r.Name, dir)
			if err == nil && !ahead && openPR && moved(r.Name) {
				ahead, err = d.repoAheadOfBase(ctx, ws, r, dir)
			}
			if err != nil {
				return nil, err
			}
			if ahead {
				targets = append(targets, repoPublication{Repo: r, WorkDir: dir})
			}
		}
		if len(targets) == 0 {
			return nil, nil
		}
	}
	body := runtimekit.FinalMessage(out.Stdout)
	if strings.HasPrefix(facts.Task.URL, "http://") || strings.HasPrefix(facts.Task.URL, "https://") {
		body += "\n\nTask: " + facts.Task.URL
	}
	title := facts.Task.Title
	return &runPublication{
		VCS: name, Targets: targets, ConfigDir: ws.ConfigDir, Branch: branch, OpenPR: openPR,
		Title: title, Body: strings.TrimSpace(body),
	}, nil
}

func (d *driver) repoHasUnpushed(ctx context.Context, ws runtimekit.Workspace, repoName, dir string) (bool, error) {
	if cex, ok := d.containerExecutor(); ok {
		single := runtimekit.Workspace{
			RunID:      ws.RunID,
			WorkDir:    dir,
			WriteRepo:  repoName,
			WriteRepos: []string{repoName},
			RepoDirs:   map[string]string{repoName: dir},
			ConfigDir:  ws.ConfigDir,
		}
		return cex.HasUnpushedCommits(ctx, single)
	}
	ahead, err := gitOut(ctx, dir, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return false, err
	}
	return ahead != "0", nil
}

func (d *driver) repoAheadOfBase(ctx context.Context, ws runtimekit.Workspace, repo core.RepoSpec, dir string) (bool, error) {
	if cex, ok := d.containerExecutor(); ok {
		return cex.AheadOfBase(ctx, ws, repo)
	}
	base := repo.Branch
	if base == "" {
		mirror, err := gitOut(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return false, err
		}
		if base, err = gitOut(ctx, mirror, "symbolic-ref", "--short", "HEAD"); err != nil {
			return false, err
		}
	}
	ahead, err := gitOut(ctx, dir, "rev-list", "--count", "HEAD", "--not", "refs/remotes/origin/"+base)
	return err == nil && ahead != "0", err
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
		// Skip publication only if the task was closed externally without reaching a workflow final stage
		// (an agent's own `factory outcome` moving to a final stage such as `done` still publishes its commits).
		if task.Closed && d.cw.Stages[task.Stage].Kind != core.StageFinal {
			return nil
		}
	}
	rt, ok := vcs.RuntimeFromEngine(d.eng)
	if !ok || rt.Adapters()[p.VCS] == nil {
		return fmt.Errorf("vcs %q unavailable for publication", p.VCS)
	}
	adapter := rt.Adapters()[p.VCS]
	for _, target := range p.Targets {
		if cex, ok := d.containerExecutor(); ok {
			ws := runtimekit.Workspace{
				RunID:      run.RunID,
				WorkDir:    target.WorkDir,
				WriteRepo:  target.Repo.Name,
				WriteRepos: []string{target.Repo.Name},
				RepoDirs:   map[string]string{target.Repo.Name: target.WorkDir},
				ConfigDir:  p.ConfigDir,
			}
			if _, err := cex.PushBranch(ctx, ws, p.Branch); err != nil {
				return fmt.Errorf("push %s (%s): %w", p.Branch, target.Repo.Name, err)
			}
		} else if _, err := adapter.PushBranch(ctx, target.WorkDir, p.Branch); err != nil {
			return fmt.Errorf("push %s (%s): %w", p.Branch, target.Repo.Name, err)
		}
		if !p.OpenPR {
			continue
		}
		pr, err := adapter.ReadPR(ctx, target.Repo, p.Branch)
		if err != nil {
			return fmt.Errorf("read PR for %s (%s): %w", p.Branch, target.Repo.Name, err)
		}
		if pr != nil && !pr.Merged {
			continue
		}
		args := map[string]any{"title": p.Title, "body": p.Body}
		if target.Repo.Branch != "" {
			args["base"] = target.Repo.Branch
		}
		if err := adapter.Apply(ctx, core.Effect{
			Key: core.EffectKey(vcs.EffectPROpen, target.Repo.Name, p.Branch), Kind: vcs.EffectPROpen,
			Target: vcs.PRTargetForRepo(run.Environment, target.Repo, p.Branch), Args: args,
		}); err != nil {
			return err
		}
	}
	return nil
}
