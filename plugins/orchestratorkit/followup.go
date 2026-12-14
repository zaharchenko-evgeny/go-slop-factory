package orchestratorkit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type resolvedFollowupAgent struct {
	nodeName  string
	resolved  runtimekit.Resolved
	agentSpec runtimekit.AgentSpec
	role      runtimekit.RoleSpec
	harness   runtimekit.Agent
}

func (tw *taskWorkContext) resolveFollowupAgent(ctx context.Context, opts runtimekit.FollowupOpts) (resolvedFollowupAgent, error) {
	d := tw.d
	rk := runtimekit.Config(d.def)
	nodeName := opts.Node
	var resolved runtimekit.Resolved
	if last := tw.lastResolved(); last != nil && opts.Node == "" && opts.Agent == "" {
		// A follow-up continues the session its last run started, so it keeps that run's inputs
		// instead of rereading a trusted definition the run may have moved past.
		resolved, nodeName = last.WithDefinitionDir(d.def.Dir), last.Node
	} else {
		if nodeName != "" {
			if _, ok := d.def.Workflow.Nodes[nodeName]; !ok {
				return resolvedFollowupAgent{}, fmt.Errorf("unknown node %q", nodeName)
			}
		} else if opts.Agent == "" {
			nodeName = tw.inferNode()
			if nodeName == "" {
				return resolvedFollowupAgent{}, errors.New("could not infer workflow node; pass --node or --agent")
			}
		}
		var err error
		resolved, err = runtimekit.Resolve(ctx, d.def, d.s.reg, runtimekit.ResolveInput{
			Environment: tw.envName, Node: nodeName, Agent: opts.Agent,
			Harness: d.s.cfg.Harness, Executor: d.exName,
			ProjectRoot: d.wm.FactoryRoot(d.def.Factory.Name),
		})
		if err != nil {
			return resolvedFollowupAgent{}, err
		}
	}
	harness, _ := runtimekit.LookupAgent(d.s.reg, resolved.Harness)
	if nodeName != "" {
		node := d.def.Workflow.Nodes[nodeName]
		if minIso := common.MinIsolation(node); minIso != "" && runtimekit.IsolationRank(minIso) > runtimekit.IsolationRank(d.ex.Caps().Isolation) {
			return resolvedFollowupAgent{}, fmt.Errorf("node %q needs isolation %q, executor %q provides %q", nodeName, minIso, d.exName, d.ex.Caps().Isolation)
		}
	}
	if opts.Outcome != "" {
		if nodeName == "" {
			return resolvedFollowupAgent{}, errors.New("--outcome requires --node or a task with a known node")
		}
		if err := core.ValidateOutcome(d.cw, nodeName, opts.Outcome); err != nil {
			return resolvedFollowupAgent{}, err
		}
	}
	return resolvedFollowupAgent{
		nodeName: nodeName, resolved: resolved, agentSpec: rk.Agents[resolved.Agent],
		role: rk.Roles[resolved.Role], harness: harness,
	}, nil
}

// lastResolved is the inputs the task's last run in this environment resolved, which a follow-up
// that names no node or agent of its own continues.
func (tw *taskWorkContext) lastResolved() *runtimekit.Resolved {
	if tw.latest == nil || tw.latest.Environment != tw.envName || tw.latest.Recovery == nil {
		return nil
	}
	return tw.latest.Recovery.Resolved
}

func (tw *taskWorkContext) inferNode() string {
	d := tw.d
	if tw.latest != nil && tw.latest.Node != "" {
		if node, ok := d.def.Workflow.Nodes[tw.latest.Node]; ok && d.identify(tw.latest.Node).Harness != runtimekit.HarnessHuman && node.Agent != "" {
			return tw.latest.Node
		}
	}
	for _, ev := range core.ProbeEvents(d.cw, tw.envName, tw.ref, tw.facts.Task.Stage, "followup") {
		effs, _ := core.Decide(d.cw, tw.facts, ev)
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart {
				n := str(ef.Args["node"])
				if n != "" && d.identify(n).Harness != runtimekit.HarnessHuman {
					return n
				}
			}
		}
	}
	var candidates []string
	for name, node := range d.def.Workflow.Nodes {
		if node.Agent != "" && d.identify(name).Harness != runtimekit.HarnessHuman {
			candidates = append(candidates, name)
		}
	}
	sort.Strings(candidates)
	if len(candidates) == 1 {
		return candidates[0]
	}
	return ""
}

func (tw *taskWorkContext) resolveResumeSession(opts runtimekit.FollowupOpts, harnessName string) string {
	if opts.SessionID != "" {
		return opts.SessionID
	}
	wantResume := opts.Resume == nil || *opts.Resume
	if !wantResume || !tw.d.ex.Caps().RestoreWorkspace {
		return ""
	}
	if tw.latest != nil && tw.latest.Recovery != nil && tw.latest.Recovery.SessionID != "" && tw.latest.Harness == harnessName {
		return tw.latest.Recovery.SessionID
	}
	return ""
}

func followupPrompt(facts core.TaskFacts, branch, prompt string, resumed bool) string {
	if resumed {
		return prompt
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Follow-up request for task %s:%s — %s\n", facts.Tracker, facts.ID, facts.Title)
	if branch != "" {
		fmt.Fprintf(&b, "Branch: %s\n", branch)
	}
	fmt.Fprintf(&b, "\n%s\n", prompt)
	return b.String()
}

func scanSessionFromOutput(stdout string, parse func([]byte) string) string {
	if parse == nil || stdout == "" {
		return ""
	}
	sc := bufio.NewScanner(strings.NewReader(stdout))
	for sc.Scan() {
		if id := parse(sc.Bytes()); id != "" {
			return id
		}
	}
	return ""
}

func (tw *taskWorkContext) buildFollowupCmd(ctx context.Context, runID core.RunID, ag resolvedFollowupAgent, ws runtimekit.Workspace, prompt, resumeID string) (runtimekit.AgentCmd, error) {
	rk := runtimekit.Config(tw.d.def)
	var mcps map[string]runtimekit.LocalMCPBinding
	if ag.resolved.Role != "" {
		var err error
		if mcps, err = runtimekit.ResolveLocalMCPs(tw.d.def, ag.resolved.Role, os.Getenv); err != nil {
			return runtimekit.AgentCmd{}, fmt.Errorf("resolve mcps: %w", err)
		}
	}
	promptFile := filepath.Join(ws.ConfigDir, "prompt.md")
	if err := os.WriteFile(promptFile, []byte(followupPrompt(tw.facts.Task, tw.branch, prompt, resumeID != "")), 0o644); err != nil {
		return runtimekit.AgentCmd{}, err
	}
	env, err := agentEnv(ctx, tw.d.def.Dir, rk.Defaults, ag.role)
	if err != nil {
		return runtimekit.AgentCmd{}, err
	}
	if tw.d.def.Dir != "" {
		env["FACTORY_DIR"] = tw.d.def.Dir
	}
	env["FACTORY_ENV"] = tw.envName
	env["FACTORY_TASK"] = tw.ref.ID
	env["FACTORY_TRACKER"] = tw.ref.Tracker
	var nodeSettings map[string]any
	if ag.nodeName != "" {
		nodeSettings = tw.d.def.Workflow.Nodes[ag.nodeName].Settings
	}
	settings := runtimekit.MergeSettings(
		rk.Defaults.Settings,
		tw.envSpec.Settings,
		ag.role.Settings,
		ag.agentSpec.Settings,
		tw.d.def.Workflow.Settings.Extra,
		nodeSettings,
	)
	return ag.harness.BuildCommand(runtimekit.AgentRunSpec{
		RunID: runID, Node: ag.nodeName, Model: ag.resolved.Model, Reasoning: ag.agentSpec.Reasoning,
		TrackSession: true, ResumeSessionID: resumeID,
		PromptText: prompt, PromptFile: promptFile,
		WorkDir: ws.WorkDir, SkillsDir: ws.SkillsDir, ConfigDir: ws.ConfigDir, OutDir: ws.OutDir,
		MCPs: mcps, Env: env, Settings: settings,
	})
}

// FollowupTask runs one follow-up agent turn inside the task's executor, reusing the task
// container/sandbox and resuming the prior agent session when available.
func (s *Runtime) FollowupTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts runtimekit.FollowupOpts) (runtimekit.FollowupResult, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return runtimekit.FollowupResult{}, errors.New("followup requires a non-empty prompt")
	}
	tw, err := s.openTaskWork(ctx, def, ref, opts.Environment, opts.Branch)
	if err != nil {
		return runtimekit.FollowupResult{}, err
	}
	defer tw.close(ctx)

	runID := core.RunID("followup-" + strings.TrimPrefix(newRunID(), "run-"))
	ag, err := tw.resolveFollowupAgent(ctx, opts)
	if err != nil {
		return runtimekit.FollowupResult{}, err
	}
	resumeID := tw.resolveResumeSession(opts, ag.resolved.Harness)
	ws, err := tw.prepareWorkspace(ctx, runID, &ag.resolved)
	if err != nil {
		return runtimekit.FollowupResult{}, fmt.Errorf("prepare workspace: %w", err)
	}
	res, err := tw.runFollowup(ctx, runID, ag, ws, opts, resumeID)
	tw.d.cleanupRun(context.WithoutCancel(ctx), runID)
	tw.d.stopTaskWorkspace(context.WithoutCancel(ctx), tw.envName, tw.ref.ID)
	if err != nil {
		return res, err
	}
	// Release task lock before Submit so Submit applies the outcome immediately instead of queueing.
	tw.close(ctx)
	if opts.Outcome != "" && res.State == core.RunStateSucceeded {
		rep := followupReport(ag.nodeName, opts.Outcome, opts.OutcomeNote, res.Stdout)
		sub, serr := s.Submit(ctx, def, core.OutcomeDelivery(tw.envName, tw.ref, rep, time.Now().UTC()))
		if serr != nil {
			return res, fmt.Errorf("submit followup outcome: %w", serr)
		}
		res.Tick, res.Queued = sub.Tick, sub.Queued
	}
	return res, nil
}

// followupReport builds the report for a followup verdict. The agent usually reports the outcome
// itself without --note, so the agent's final message becomes the note and $run.summary: a
// verdict must carry its findings instead of posting a marker-only comment.
func followupReport(node, outcome, note, stdout string) core.OutcomeReport {
	rep := core.OutcomeReport{Node: node, Outcome: outcome, Note: strings.TrimSpace(note)}
	if rep.Note == "" {
		rep.Note = runtimekit.FinalMessage(stdout)
	}
	if rep.Note != "" {
		rep.Data = map[string]any{"summary": rep.Note}
	}
	return rep
}

func (tw *taskWorkContext) finalizeFollowupRun(runID core.RunID, ag resolvedFollowupAgent, cmd runtimekit.AgentCmd, recovery *runtimekit.RunRecovery, capturedSession string, out *runtimekit.RunOutput, requestedOutcome string) string {
	d := tw.d
	bg := context.WithoutCancel(context.Background())
	if capturedSession == "" {
		if parsed := scanSessionFromOutput(out.Stdout, cmd.SessionFromLine); parsed != "" {
			capturedSession = parsed
			recovery.SessionID = parsed
			_ = d.checkpoint(bg, runID, recovery)
		}
	}
	if parsed, ok := d.parseRunUsage(ag.harness, runID, *out); ok {
		out.Usage = parsed
	}
	if rec, ok := d.j.(runtimekit.UsageRecorder); ok && !out.Usage.IsZero() {
		_ = rec.RecordRunUsage(bg, runID, out.Usage)
	}
	outcome := requestedOutcome
	if outcome == "" && out.State == core.RunStateSucceeded {
		outcome = "followup"
	} else if out.State != core.RunStateSucceeded {
		outcome = failedOutcome
	}
	_ = d.j.FinishRun(bg, runID, out.State, outcome, tail(out.Stderr, 200))
	return capturedSession
}

func (tw *taskWorkContext) runFollowup(ctx context.Context, runID core.RunID, ag resolvedFollowupAgent, ws runtimekit.Workspace, opts runtimekit.FollowupOpts, resumeID string) (runtimekit.FollowupResult, error) {
	d := tw.d
	meta := runtimekit.RunMeta{
		RunID: runID, Factory: d.def.Factory.Name, Environment: tw.envName, Task: tw.ref,
		Stage: tw.facts.Task.Stage, Node: ag.nodeName, Agent: ag.resolved.Agent, Model: ag.resolved.Model,
		Harness: ag.resolved.Harness, Executor: d.exName,
		StartKey: core.EffectKey("followup", tw.ref.Tracker, tw.ref.ID, string(runID)), StartedAt: time.Now(),
	}
	if _, err := d.j.ClaimRun(ctx, meta.Record()); err != nil {
		return runtimekit.FollowupResult{}, fmt.Errorf("claim followup run: %w", err)
	}
	cmd, err := tw.buildFollowupCmd(ctx, runID, ag, ws, opts.Prompt, resumeID)
	if err != nil {
		_ = d.j.FinishRun(context.WithoutCancel(ctx), runID, core.RunStateFailed, "failed", err.Error())
		return runtimekit.FollowupResult{}, err
	}
	capturedSession := cmd.SessionID
	recovery := &runtimekit.RunRecovery{SessionID: capturedSession, Branch: tw.branch, DefinitionHash: ag.resolved.Hash, Resolved: &ag.resolved}
	_ = d.checkpoint(ctx, runID, recovery)
	if cmd.SessionFromLine != nil {
		cmd.Stdout = &sessionCapture{parse: cmd.SessionFromLine, save: func(id string) error {
			capturedSession = id
			recovery.SessionID = id
			return d.checkpoint(context.WithoutCancel(ctx), runID, recovery)
		}}
	}
	handle, err := d.ex.Start(ctx, ws, cmd)
	if err != nil {
		_ = d.j.FinishRun(context.WithoutCancel(ctx), runID, core.RunStateFailed, "failed", err.Error())
		return runtimekit.FollowupResult{}, fmt.Errorf("start followup agent: %w", err)
	}
	_ = d.j.UpdateRun(context.WithoutCancel(ctx), runID, runtimekit.RunUpdate{State: core.RunStateRunning, ExternalID: handle.ExternalID})
	out, err := d.ex.Collect(ctx, ws)
	if err != nil {
		_ = d.ex.Stop(context.WithoutCancel(ctx), runID)
		_ = d.j.FinishRun(context.WithoutCancel(ctx), runID, core.RunStateFailed, "failed", err.Error())
		return runtimekit.FollowupResult{}, fmt.Errorf("collect followup output: %w", err)
	}
	capturedSession = tw.finalizeFollowupRun(runID, ag, cmd, recovery, capturedSession, &out, opts.Outcome)
	res := runtimekit.FollowupResult{
		RunID: runID, Tracker: tw.ref.Tracker, TaskID: tw.ref.ID, Environment: tw.envName,
		Node: ag.nodeName, Agent: ag.resolved.Agent, Model: ag.resolved.Model, Harness: ag.resolved.Harness,
		Executor: d.exName, Branch: tw.branch, Container: handle.ExternalID,
		SessionID: capturedSession, Resumed: resumeID != "", State: out.State, ExitCode: out.ExitCode,
		Stdout: out.Stdout, Stderr: out.Stderr, LogPath: common.LogPath(d.sd.Root(), runID), Usage: out.Usage,
	}
	if out.State == core.RunStateSucceeded {
		pushed, sha, perr := tw.pushIfRequested(ctx, ws, opts.Push)
		if perr != nil {
			return res, perr
		}
		res.Pushed, res.HeadSHA = pushed, sha
	}
	return res, nil
}
