package core

import (
	"context"
	"fmt"
)

// ReadFacts gathers fresh TaskFacts, EnvFacts, and all plugin FactProvider namespaces for one (environment, task).
func (e *Engine) ReadFacts(ctx context.Context, envName string, ref TaskRef, runFacts *RunFacts) (Facts, error) {
	facts := Facts{
		Run:        runFacts,
		Namespaces: map[string]any{},
		Extras:     map[string]any{},
	}
	var envSpec EnvironmentSpec
	var hasEnv bool
	if e.workflow != nil {
		envSpec, hasEnv = e.workflow.Definition.Factory.Environments[envName]
	}
	if hasEnv {
		facts.Env.Name = envName
		if wrs := envSpec.WriteRepos(); len(wrs) > 0 {
			facts.Env.WriteRepo = wrs[0].Name
			names := make([]string, len(wrs))
			for i, wr := range wrs {
				names[i] = wr.Name
			}
			facts.Env.WriteRepos = names
		}
		if ref.Tracker == "" {
			ref.Tracker = envSpec.Tracker
		}
	}

	if ref.ID != "" {
		tr, ok := e.trackers[ref.Tracker]
		if !ok {
			return Facts{}, fmt.Errorf("tracker %q not configured", ref.Tracker)
		}
		tf, err := tr.ReadTask(ctx, ref)
		if err != nil {
			return Facts{}, fmt.Errorf("read task %s: %w", ref, err)
		}
		facts.Task = tf
	}

	if hasEnv {
		for _, fp := range e.factProviders {
			val, err := fp.Read(ctx, envName, envSpec, ref, facts)
			if err != nil {
				return Facts{}, fmt.Errorf("read facts %s: %w", fp.Namespace(), err)
			}
			if val != nil {
				facts.SetNamespace(fp.Namespace(), val)
			}
		}
	}

	if e.runStats != nil && facts.Task.ID != "" && e.workflow != nil {
		taskRef := TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		if taskRef.Tracker == "" {
			taskRef.Tracker = ref.Tracker
		}
		usage, err := e.runStats.TaskUsage(ctx, envName, taskRef, e.workflow.Definition.Workflow.Settings.Limits.FixNodes)
		if err != nil {
			return Facts{}, fmt.Errorf("read run stats for %s: %w", taskRef, err)
		}
		var merged RunFacts
		if facts.Run != nil {
			merged = *facts.Run
		}
		merged.AgentRuns = usage.AgentRuns
		merged.FixRounds = usage.FixRounds
		merged.CostUSD = usage.CostUSD
		facts.Run = &merged
	}

	return facts, nil
}
