package core

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// sortedEnvNames lists environment names in a stable order.
func (e *Engine) sortedEnvNames() []string {
	envs := e.workflow.Definition.Factory.Environments
	names := make([]string, 0, len(envs))
	for n := range envs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ResolveEnvironment is the one authority that binds a task to an environment and tracker.
//
//  1. preferredEnv, when set, wins (its tracker fills preferredTracker when that is empty).
//  2. Else, with a taskID, the task is read and the first environment (sorted) on the tracker whose
//     Scope fully matches the task fields wins; a scoped match beats an unscoped fallback.
//  3. Else the first environment (sorted) on preferredTracker, or the first overall.
//
// A definition with no environments yields an empty name and the preferred (or first sorted) tracker.
func (e *Engine) ResolveEnvironment(ctx context.Context, preferredEnv, preferredTracker, taskID string) (string, EnvironmentSpec, string, error) {
	if e == nil || e.workflow == nil {
		return "", EnvironmentSpec{}, "", fmt.Errorf("engine workflow is nil")
	}
	fc := e.workflow.Definition.Factory
	if preferredEnv != "" {
		spec, ok := fc.Environments[preferredEnv]
		if !ok {
			return "", EnvironmentSpec{}, "", fmt.Errorf("unknown environment %q", preferredEnv)
		}
		if preferredTracker == "" {
			preferredTracker = spec.Tracker
		}
		return preferredEnv, spec, preferredTracker, nil
	}
	names := e.sortedEnvNames()
	if len(names) == 0 {
		return "", EnvironmentSpec{}, firstOr(preferredTracker, sortedKeysOf(fc.Trackers)), nil
	}
	var candidates []string
	for _, n := range names {
		if preferredTracker == "" || fc.Environments[n].Tracker == preferredTracker {
			candidates = append(candidates, n)
		}
	}
	if len(candidates) == 0 {
		return "", EnvironmentSpec{}, "", fmt.Errorf("no environment uses tracker %q", preferredTracker)
	}
	pick := func(n string) (string, EnvironmentSpec, string, error) {
		spec := fc.Environments[n]
		return n, spec, firstOr(preferredTracker, []string{spec.Tracker}), nil
	}
	if taskID == "" {
		return pick(candidates[0])
	}
	unscoped := ""
	facts := map[string]TaskFacts{} // per tracker: one read serves every candidate
	for _, n := range candidates {
		env := fc.Environments[n]
		if len(env.Scope) == 0 {
			if unscoped == "" {
				unscoped = n
			}
			continue
		}
		tf, ok := facts[env.Tracker]
		if !ok {
			tr, found := e.trackers[env.Tracker]
			if !found {
				continue
			}
			var err error
			if tf, err = tr.ReadTask(ctx, TaskRef{Tracker: env.Tracker, ID: taskID}); err != nil {
				return "", EnvironmentSpec{}, "", fmt.Errorf("read task %s from tracker %q: %w", taskID, env.Tracker, err)
			}
			facts[env.Tracker] = tf
		}
		match := true
		for k, v := range env.Scope {
			match = match && tf.Fields[k] == v
		}
		if match {
			return pick(n)
		}
	}
	if unscoped != "" {
		return pick(unscoped)
	}
	return "", EnvironmentSpec{}, "", fmt.Errorf("task %s matches the scope of none of the environments %v", taskID, candidates)
}

func sortedKeysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstOr(preferred string, list []string) string {
	if preferred != "" || len(list) == 0 {
		return preferred
	}
	return list[0]
}

// EnvSettings merges environment-level settings: defaults -> environment -> workflow.settings.extra.
func EnvSettings(def Definition, envName string) map[string]any {
	fc := def.Factory
	return MergeSettings(
		fc.Defaults.Settings,
		fc.Environments[envName].Settings,
		def.Workflow.Settings.Extra,
	)
}

// NodeSettings merges settings in inheritance order:
// defaults -> environment -> role -> agent -> workflow.settings.extra -> node.
func NodeSettings(def Definition, envName, nodeName string) map[string]any {
	fc := def.Factory
	env := fc.Environments[envName]
	node := def.Workflow.Nodes[nodeName]
	ag := fc.Agents[node.Agent]
	role := fc.Roles[ag.Role]
	return MergeSettings(
		fc.Defaults.Settings,
		env.Settings,
		role.Settings,
		ag.Settings,
		def.Workflow.Settings.Extra,
		node.Settings,
	)
}

// CanonicalBranch resolves the canonical branch for a task in envName from merged environment settings.
func CanonicalBranch(def Definition, envName string, task TaskFacts) string {
	pattern, _ := EnvSettings(def, envName)["branch_pattern"].(string)
	return FormatBranch(pattern, task.ID, task.Title)
}

// RunBranch resolves the run branch for one node, honoring push-to-new-branch results_branch_prefix
// and merged per-node branch_pattern with {node}.
func (e *Engine) RunBranch(envName, nodeName string, task TaskFacts) string {
	return e.RunBranchForRun(envName, nodeName, task, "")
}

// RunBranchForRun resolves the run branch for one node execution, using runID as fallback suffix
// when a taskless push-to-new-branch node runs.
func (e *Engine) RunBranchForRun(envName, nodeName string, task TaskFacts, runID RunID) string {
	node := e.workflow.Definition.Workflow.Nodes[nodeName]
	if node.Output == OutputPushToNewBranch && node.ResultsBranchPrefix != "" {
		prefix := strings.TrimRight(node.ResultsBranchPrefix, "/")
		if task.ID != "" {
			return prefix + "/" + Slugify(task.ID+"-"+task.Title, 48)
		}
		if runID != "" {
			return prefix + "/" + string(runID)
		}
		return prefix + "/run"
	}
	pattern, _ := NodeSettings(e.workflow.Definition, envName, nodeName)["branch_pattern"].(string)
	return FormatNodeBranch(pattern, task.ID, task.Title, nodeName)
}

// DisambiguateNodeBranch scopes a colliding writable branch by nodeName for same-task fan-out.
func DisambiguateNodeBranch(branch, nodeName string) string {
	return branch + "--" + Slugify(nodeName, 40)
}

// ProbeEvents builds one event per kind for a task. When kinds is empty, uses cw's registered
// probe kinds (or stage.changed + schedule.tick if cw is nil). nonce separates repeated probes.
func ProbeEvents(cw *CompiledWorkflow, envName string, ref TaskRef, stage, nonce string, kinds ...string) []Event {
	if len(kinds) == 0 {
		if cw != nil && len(cw.ProbeKinds) > 0 {
			kinds = cw.ProbeKinds
		} else {
			kinds = []string{EventStageChanged, EventScheduleTick}
		}
	}
	out := make([]Event, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, Event{
			Key: EffectKey("probe", k, envName, ref.String(), stage, nonce), Kind: k,
			Environment: envName, Task: ref, Data: map[string]any{"stage": stage},
		})
	}
	return out
}
