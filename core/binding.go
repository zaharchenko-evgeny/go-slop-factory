package core

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// sortedEnvNames lists environment names in a stable order.
func (e *Engine) sortedEnvNames() []string {
	envs := e.Workflow.Definition.Factory.Environments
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
	fc := e.Workflow.Definition.Factory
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
			tr, found := e.Trackers[env.Tracker]
			if !found {
				continue
			}
			var err error
			if tf, err = tr.ReadTask(ctx, TaskRef{Tracker: env.Tracker, ID: taskID}); err != nil {
				return "", EnvironmentSpec{}, "", err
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

// ResolveVCS returns the VCS of an environment, else the first configured one in sorted order.
func (e *Engine) ResolveVCS(envName string) (string, VCS, bool) {
	name := e.Workflow.Definition.Factory.Environments[envName].VCS
	if name == "" {
		if names := sortedKeysOf(e.VCS); len(names) > 0 {
			name = names[0]
		}
	}
	v, ok := e.VCS[name]
	return name, v, ok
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

// PRBranch resolves the canonical pull-request branch for a task in envName.
func (e *Engine) PRBranch(envName string, task TaskFacts) string {
	pattern, _ := EnvSettings(e.Workflow.Definition, envName)["branch_pattern"].(string)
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
	node := e.Workflow.Definition.Workflow.Nodes[nodeName]
	if node.Output == "push-to-new-branch" && node.ResultsBranchPrefix != "" {
		prefix := strings.TrimRight(node.ResultsBranchPrefix, "/")
		if task.ID != "" {
			return prefix + "/" + Slugify(task.ID+"-"+task.Title, 48)
		}
		if runID != "" {
			return prefix + "/" + string(runID)
		}
		return prefix + "/run"
	}
	pattern, _ := NodeSettings(e.Workflow.Definition, envName, nodeName)["branch_pattern"].(string)
	return FormatNodeBranch(pattern, task.ID, task.Title, nodeName)
}

// BranchFor is the run branch of a task, from defaults.settings.branch_pattern.
func (e *Engine) BranchFor(task TaskFacts) string {
	return e.PRBranch("", task)
}

// DefaultProbeKinds are the events a surface tries, in order, to find what a task needs next.
var DefaultProbeKinds = []string{
	EventStageChanged, EventLabelAdded, EventPRPush, EventPRReviewed, EventCIUpdated, EventScheduleTick,
}

// ProbeEvents builds one event per kind (DefaultProbeKinds when none is given) for a task.
// nonce keeps the event keys of repeated probes apart.
func ProbeEvents(envName string, ref TaskRef, stage, nonce string, kinds ...string) []Event {
	if len(kinds) == 0 {
		kinds = DefaultProbeKinds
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
