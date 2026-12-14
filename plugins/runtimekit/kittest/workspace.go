package kittest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// observedType is the fixture's executor type: the host executor plus a snapshot of the checkouts
// the run works in, which the runtime deletes when the run finishes.
const observedType = "observed"

type observing struct {
	runtimekit.Executor
	f     *Fixture
	nodes map[core.RunID]runNodeInfo
}

type runNodeInfo struct {
	node, env, stage string
}

func (o *observing) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	ws, err := o.Executor.Prepare(ctx, spec)
	if err != nil {
		return ws, err
	}
	o.f.observe(ws, true)
	return ws, nil
}

func (o *observing) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	o.f.mu.Lock()
	if o.nodes == nil {
		o.nodes = map[core.RunID]runNodeInfo{}
	}
	o.nodes[ws.RunID] = runNodeInfo{
		node:  cmd.Env["FACTORY_NODE"],
		env:   cmd.Env["FACTORY_ENV"],
		stage: cmd.Env["FACTORY_STAGE"],
	}
	o.f.mu.Unlock()
	return o.Executor.Start(ctx, ws, cmd)
}

func (o *observing) Collect(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	out, err := o.Executor.Collect(ctx, ws)
	o.f.observe(ws, false)
	if err == nil && out.State == core.RunStateSucceeded {
		o.f.mu.Lock()
		info := o.nodes[ws.RunID]
		o.f.mu.Unlock()
		if info.node != "" {
			if raw, rerr := os.ReadFile(filepath.Join(o.f.outcomes, info.node+".reported")); rerr == nil {
				if aerr := o.f.applyReportedOutcome(ctx, info, strings.TrimSpace(string(raw))); aerr != nil {
					out.State = core.RunStateFailed
					out.Stderr += "\n" + aerr.Error()
				}
			}
		}
	}
	return out, err
}

func (f *Fixture) applyReportedOutcome(ctx context.Context, info runNodeInfo, outcome string) error {
	cw, err := core.Compile(f.Def, f.Reg)
	if err != nil {
		return err
	}
	if err := core.ValidateOutcome(cw, info.node, outcome); err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, f.Reg, core.EngineOptions{})
	if err != nil {
		return err
	}
	defer eng.Close()
	rep := core.OutcomeReport{
		Node:        info.node,
		Outcome:     outcome,
		LaunchStage: info.stage,
		Data: map[string]any{
			"summary":   "ran " + info.node,
			"questions": "Question from " + info.node,
			"reason":    "Reason from " + info.node,
		},
	}
	envName := info.env
	if envName == "" {
		envName = "main"
	}
	dl := core.OutcomeDelivery(envName, f.Tracker.Ref(), rep, time.Now().UTC())
	_, err = eng.ProcessEvent(ctx, dl.Event, dl.Run, core.ProcessOpts{})
	return err
}

// observe records the checkouts of ws. Executors are safe for concurrent use, so the record is
// guarded.
func (f *Fixture) observe(ws runtimekit.Workspace, before bool) {
	snaps := make(map[string]Snapshot, len(ws.RepoDirs))
	var errs []string
	for name, dir := range ws.RepoDirs {
		snap, err := snapshotDir(dir)
		if err != nil {
			errs = append(errs, fmt.Sprintf("snapshot %s: %v", name, err))
		}
		snaps[name] = snap
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.runs[ws.RunID]
	if c == nil {
		c = &checkouts{}
		f.runs[ws.RunID] = c
	}
	c.errs = append(c.errs, errs...)
	if before {
		c.before = snaps
		return
	}
	c.after = snaps
}

// WorkspaceDiff reports what the runs left in the checkouts they worked in, or why the fixture
// could not tell: the runtime deletes a run's checkout when the run finishes.
func (f *Fixture) WorkspaceDiff() []string {
	f.T.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) == 0 {
		return []string{"no run prepared a workspace"}
	}
	set := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(f.runs)) {
		c := f.runs[id]
		for _, e := range c.errs {
			set[e] = true
		}
		if c.before == nil || c.after == nil {
			set[string(id)+": workspace not observed"] = true
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(c.before)) {
			for _, d := range c.before[name].Diff(c.after[name]) {
				set[name+": "+d] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// Leak makes the roleless executable misbehave on node the way a real run can: it writes each
// plain path inside its checkout, and for a "config:<key>=<value>" entry it sets that local git
// config key.
func (f *Fixture) Leak(node string, leaks ...string) {
	f.T.Helper()
	body := ""
	if len(leaks) > 0 {
		body = strings.Join(leaks, "\n") + "\n"
	}
	if err := os.WriteFile(filepath.Join(f.outcomes, node+".leak"), []byte(body), 0o644); err != nil {
		f.T.Fatal(err)
	}
}

// Snapshot records what a checkout holds before or after a run: the files on disk with their
// content, the ignored files git reports and the local git configuration.
type Snapshot struct {
	Files   map[string]string // path → content digest
	Ignored []string
	Config  []string
}

// TakeSnapshot records dir. It reads git status and git config, so dir must be a git checkout.
func TakeSnapshot(tb testing.TB, dir string) Snapshot {
	tb.Helper()
	snap, err := snapshotDir(dir)
	if err != nil {
		tb.Fatalf("snapshot %s: %v", dir, err)
	}
	return snap
}

func snapshotDir(dir string) (Snapshot, error) {
	snap := Snapshot{Files: map[string]string{}}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		snap.Files[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:8])
		return nil
	})
	if err != nil {
		return snap, err
	}
	status, err := gitOutput(dir, "status", "--ignored", "--porcelain")
	if err != nil {
		return snap, fmt.Errorf("git status: %w: %s", err, status)
	}
	for _, line := range strings.Split(status, "\n") {
		if p, ok := strings.CutPrefix(line, "!! "); ok {
			snap.Ignored = append(snap.Ignored, strings.TrimSpace(p))
		}
	}
	slices.Sort(snap.Ignored)
	config, err := gitOutput(dir, "config", "--list", "--local")
	if err != nil {
		return snap, fmt.Errorf("git config: %w: %s", err, config)
	}
	snap.Config = strings.Split(config, "\n")
	return snap, nil
}

// Diff reports every difference between two snapshots, so a leaked Factory artifact is named
// instead of silently ignored, and so is a temporary write that vanished from git's view.
func (s Snapshot) Diff(after Snapshot) []string {
	var out []string
	for p, sum := range after.Files {
		switch prev, ok := s.Files[p]; {
		case !ok:
			out = append(out, "added: "+p)
		case prev != sum:
			out = append(out, "modified: "+p)
		}
	}
	for p := range s.Files {
		if _, ok := after.Files[p]; !ok {
			out = append(out, "removed: "+p)
		}
	}
	for _, p := range after.Ignored {
		if !slices.Contains(s.Ignored, p) {
			out = append(out, "ignored: "+p)
		}
	}
	for _, p := range s.Ignored {
		if !slices.Contains(after.Ignored, p) {
			out = append(out, "no longer ignored: "+p)
		}
	}
	for _, c := range after.Config {
		if !slices.Contains(s.Config, c) {
			out = append(out, "git config: "+c)
		}
	}
	for _, c := range s.Config {
		if !slices.Contains(after.Config, c) {
			out = append(out, "git config removed: "+c)
		}
	}
	slices.Sort(out)
	return out
}
