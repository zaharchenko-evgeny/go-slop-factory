package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/local"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func TestFollowupTaskResumesSessionPushesAndSubmitsOutcome(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	root := t.TempDir()
	rwBare := bareRepo(t, root, "app")
	defDir := filepath.Join(root, "factory")
	if err := os.MkdirAll(filepath.Join(defDir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defDir, "roles", "dev.md"), []byte("implement"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defDir, "roles", "extra.md"), []byte("extra"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Command harness prints a session line, writes a file based on stdin prompt + resume args, and commits.
	agentBin := filepath.Join(root, "fake-agent.sh")
	script := `#!/bin/sh
set -eu
prompt="$(cat)"
if [ "${1:-}" = "--resume" ] && [ -n "${2:-}" ]; then
  echo "resumed=$2"
  printf '%s\n' "$prompt" > followup.txt
  git add followup.txt
  git commit -q -m "followup: $2"
  echo "SESSION:sess-2"
else
  echo "SESSION:sess-1"
  printf '%s\n' "$prompt" > initial.txt
  git add initial.txt
  git commit -q -m "initial"
  factory outcome done --note 'initial'
fi
`
	if err := os.WriteFile(agentBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	writeYAML(t, filepath.Join(defDir, "factory.yaml"), map[string]any{
		"name":    "followup-demo",
		"surface": "local",
		"trackers": map[string]any{
			"md": map[string]any{"adapter": "markdown", "path": filepath.Join(root, "tasks")},
		},
		"vcs": map[string]any{
			"git": map[string]any{"adapter": "local-git", "base_dir": filepath.Join(root, "prs")},
		},
		"models":   map[string]any{"m": "test-model"},
		"defaults": map[string]any{"model": "m", "harness": "command"},
		"roles": map[string]any{
			"dev":   map[string]any{"prompt": "roles/dev.md"},
			"extra": map[string]any{"prompt": "roles/extra.md"},
		},
		"agents": map[string]any{
			"dev": map[string]any{
				"role": "dev", "model": "m", "harness": "command",
				"settings": map[string]any{
					"binary":        agentBin,
					"stdin":         true,
					"session_regex": `SESSION:([a-z0-9-]+)`,
					"resume_args":   []string{"--resume", "{session_id}"},
				},
			},
			"extra": map[string]any{
				"role": "extra", "model": "m", "harness": "command",
				"settings": map[string]any{
					"binary":        agentBin,
					"stdin":         true,
					"session_regex": `SESSION:([a-z0-9-]+)`,
					"resume_args":   []string{"--resume", "{session_id}"},
				},
			},
		},
		"environments": map[string]any{
			"app": map[string]any{
				"tracker": "md", "vcs": "git",
				"repos": []map[string]any{
					{"name": "app", "url": rwBare, "branch": "main", "write": true},
				},
			},
		},
		"surfaces": map[string]any{
			"local": map[string]any{"type": "local", "executor": "wt"},
		},
		"executors": map[string]any{
			"wt": map[string]any{"type": "worktree"},
		},
	})
	writeYAML(t, filepath.Join(defDir, "workflow.yaml"), map[string]any{
		"stages": map[string]any{
			"final":   []string{"done"},
			"waiting": map[string]any{"review": map[string]any{"wait": "task.last_human_comment_after_bot"}},
			"working": map[string]any{"todo": map[string]any{"node": "implement", "timeout": "30m"}},
		},
		"nodes": map[string]any{
			"implement": map[string]any{
				"agent": "dev", "output": "create-pr",
				"on":   []string{"stage.changed"},
				"when": `task.stage == "todo"`,
				"outcomes": map[string]any{
					"done": map[string]any{"do": []map[string]any{{"stage.set": "review"}}},
					"ship": map[string]any{"do": []map[string]any{
						{"stage.set": "done"},
						{"comment.put": map[string]any{"body": "$run.summary"}},
					}},
				},
			},
		},
	})

	taskFile := filepath.Join(root, "tasks", "T-1.md")
	if err := os.MkdirAll(filepath.Dir(taskFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(taskFile, []byte("---\nid: T-1\ntitle: Build feature\nstage: todo\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := newRegistry()
	if err != nil {
		t.Fatal(err)
	}
	def, err := core.LoadDefinition(defDir)
	if err != nil {
		t.Fatal(err)
	}
	surf, err := local.New("local", def.Factory.Surfaces["local"], reg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref := core.TaskRef{Tracker: "md", ID: "T-1"}

	// Initial workflow run moves task todo -> review and captures SESSION:sess-1.
	if _, err := surf.RunTask(ctx, def, ref, core.RunOpts{}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}

	// Follow-up resumes sess-1, commits followup.txt, pushes, and transitions review -> done via outcome "ship".
	res, err := surf.FollowupTask(ctx, def, ref, runtimekit.FollowupOpts{
		Prompt:  "Add unit tests",
		Push:    true,
		Outcome: "ship",
	})
	if err != nil {
		t.Fatalf("FollowupTask: %v", err)
	}
	if res.State != core.RunStateSucceeded {
		t.Fatalf("State = %q, want succeeded (stderr=%s)", res.State, res.Stderr)
	}
	if !res.Resumed {
		t.Fatalf("expected Resumed=true")
	}
	if !strings.Contains(res.Stdout, "resumed=sess-1") {
		t.Fatalf("expected agent to receive resumed session sess-1, stdout=%q", res.Stdout)
	}
	if res.SessionID != "sess-2" {
		t.Fatalf("SessionID = %q, want sess-2", res.SessionID)
	}
	if !res.Pushed || res.HeadSHA == "" {
		t.Fatalf("expected Pushed=true with HeadSHA, got %+v", res)
	}
	if res.Tick == nil || res.Queued {
		t.Fatalf("expected outcome applied immediately, tick=%v queued=%v", res.Tick, res.Queued)
	}
	branchLog := git(t, rwBare, "log", "-1", "--format=%s", res.Branch)
	if branchLog != "followup: sess-1" {
		t.Fatalf("remote branch HEAD commit = %q, want %q", branchLog, "followup: sess-1")
	}

	// The verdict reported no --note, so its comment must carry the agent's final message
	// instead of landing empty (issues:51).
	tr, err := reg.NewTracker("md", def.Factory.Trackers["md"])
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	facts, err := tr.ReadTask(ctx, ref)
	if err != nil {
		t.Fatalf("ReadTask: %v", err)
	}
	cs := trackerkit.Comments(facts)
	if len(cs) != 1 || !strings.Contains(cs[0].Body, "resumed=sess-1") {
		t.Fatalf("verdict comment must hold the agent's final message, got %+v", cs)
	}

	// --no-resume forces a fresh session and allows switching to another agent ("extra").
	noResume := false
	res2, err := surf.FollowupTask(ctx, def, ref, runtimekit.FollowupOpts{
		Prompt: "Second fresh check",
		Agent:  "extra",
		Resume: &noResume,
	})
	if err != nil {
		t.Fatalf("FollowupTask (--no-resume): %v", err)
	}
	if res2.Resumed || res2.Agent != "extra" {
		t.Fatalf("got Resumed=%v Agent=%q, want false and extra", res2.Resumed, res2.Agent)
	}

	// ExecTask runs an arbitrary command on the pushed branch inside the executor workspace.
	execRes, err := surf.ExecTask(ctx, def, ref, runtimekit.ExecOpts{
		Command: []string{"sh", "-c", "cat followup.txt"},
	})
	if err != nil {
		t.Fatalf("ExecTask: %v", err)
	}
	if execRes.ExitCode != 0 || strings.TrimSpace(execRes.Stdout) != "Add unit tests" {
		t.Fatalf("ExecTask unexpected output: %+v", execRes)
	}
}

type fakeContainerExec struct {
	mu          sync.Mutex
	specs       []runtimekit.WorkspaceSpec
	cmds        []runtimekit.AgentCmd
	pushed      []string
	teardowns   []core.RunID
	stopped     []string
	reusedCount int
}

func (f *fakeContainerExec) Name() string { return "fake-ctr" }
func (f *fakeContainerExec) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "microvm", RestoreWorkspace: true}
}
func (f *fakeContainerExec) ContainerCheckout() bool { return true }
func (f *fakeContainerExec) ReusesTask() bool        { return true }
func (f *fakeContainerExec) Prepare(_ context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, spec)
	return runtimekit.Workspace{
		RunID: spec.RunID, RootDir: "/workspace", WorkDir: "/workspace/app",
		WriteRepo: "app", RepoDirs: map[string]string{"app": "/workspace/app"},
		SkillsDir: spec.SkillsDir, ConfigDir: spec.ConfigDir,
	}, nil
}
func (f *fakeContainerExec) Start(_ context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, cmd)
	f.reusedCount++
	return runtimekit.RunHandle{RunID: ws.RunID, ExternalID: "factory-fake-task-app-T-1", StartedAt: time.Now()}, nil
}
func (f *fakeContainerExec) Collect(_ context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	return runtimekit.RunOutput{RunID: ws.RunID, State: core.RunStateSucceeded, ExitCode: 0, Stdout: "in-sandbox-ok\n"}, nil
}
func (f *fakeContainerExec) Stop(context.Context, core.RunID) error { return nil }
func (f *fakeContainerExec) Teardown(_ context.Context, id core.RunID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.teardowns = append(f.teardowns, id)
	return nil
}
func (f *fakeContainerExec) List(context.Context) ([]core.RunID, error) { return nil, nil }
func (f *fakeContainerExec) HeadSHA(context.Context, runtimekit.Workspace) (string, error) {
	return "abc123", nil
}
func (f *fakeContainerExec) HasUnpushedCommits(context.Context, runtimekit.Workspace) (bool, error) {
	return true, nil
}
func (f *fakeContainerExec) AheadOfBase(context.Context, runtimekit.Workspace, core.RepoSpec) (bool, error) {
	return true, nil
}
func (f *fakeContainerExec) VerifyHygiene(context.Context, runtimekit.Workspace) error { return nil }
func (f *fakeContainerExec) PushBranch(_ context.Context, _ runtimekit.Workspace, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushed = append(f.pushed, branch)
	return "deadbeef", nil
}
func (f *fakeContainerExec) StopTask(_ context.Context, taskKey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, taskKey)
	return nil
}
func (f *fakeContainerExec) ReleaseTask(context.Context, string) error        { return nil }
func (f *fakeContainerExec) PruneIdle(context.Context, []string) (int, error) { return 0, nil }
func (f *fakeContainerExec) EvictIdle(context.Context) ([]string, error)      { return nil, nil }

func TestExecTaskUsesContainerExecutorRestoreAndPush(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	root := t.TempDir()
	defDir := filepath.Join(root, "factory")
	fake := &fakeContainerExec{}

	reg, err := newRegistry()
	if err != nil {
		t.Fatal(err)
	}
	runtimekit.RegisterExecutor(reg, "fake-ctr", func(string, runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		return fake, nil
	})
	writeYAML(t, filepath.Join(defDir, "factory.yaml"), map[string]any{
		"name":    "ctr-demo",
		"surface": "local",
		"trackers": map[string]any{
			"md": map[string]any{"adapter": "markdown", "path": filepath.Join(root, "tasks")},
		},
		"environments": map[string]any{
			"app": map[string]any{
				"tracker": "md",
				"repos": []map[string]any{
					{"name": "app", "url": "https://example.com/app.git", "branch": "main", "write": true},
				},
			},
		},
		"surfaces":  map[string]any{"local": map[string]any{"type": "local", "executor": "sbx"}},
		"executors": map[string]any{"sbx": map[string]any{"type": "fake-ctr"}},
	})
	writeYAML(t, filepath.Join(defDir, "workflow.yaml"), map[string]any{
		"stages": map[string]any{
			"final":   []string{"done"},
			"waiting": map[string]any{"todo": map[string]any{"wait": "task.last_human_comment_after_bot"}},
		},
		"nodes": map[string]any{},
	})
	taskFile := filepath.Join(root, "tasks", "T-1.md")
	_ = os.MkdirAll(filepath.Dir(taskFile), 0o755)
	_ = os.WriteFile(taskFile, []byte("---\nid: T-1\ntitle: Sandbox task\nstage: todo\n---\nBody\n"), 0o644)

	def, err := core.LoadDefinition(defDir)
	if err != nil {
		t.Fatal(err)
	}
	surf, err := local.New("local", def.Factory.Surfaces["local"], reg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := surf.ExecTask(context.Background(), def, core.TaskRef{Tracker: "md", ID: "T-1"}, runtimekit.ExecOpts{
		Command: []string{"go", "test", "./..."},
		Push:    true,
	})
	if err != nil {
		t.Fatalf("ExecTask: %v", err)
	}
	if res.Container != "factory-fake-task-app-T-1" || res.WorkDir != "/workspace/app" {
		t.Fatalf("unexpected container metadata: %+v", res)
	}
	if !res.Pushed || res.HeadSHA != "deadbeef" {
		t.Fatalf("expected container push, got %+v", res)
	}
	if len(fake.specs) != 1 || !fake.specs[0].Restore || fake.specs[0].TaskKey != "app-T-1" {
		t.Fatalf("expected Restore=true with TaskKey=app-T-1, got %+v", fake.specs)
	}
	if len(fake.stopped) != 1 || fake.stopped[0] != "app-T-1" {
		t.Fatalf("expected StopTask(app-T-1) after ExecTask, got %v", fake.stopped)
	}
}
