package orchestratorkit

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EnsureStages makes every tracker of eng know the stages of its workflow.
func EnsureStages(ctx context.Context, eng *core.Engine) error {
	stages := slices.Sorted(maps.Keys(eng.Workflow().Stages))
	for _, n := range eng.TrackerNames() {
		tr, _ := eng.Tracker(n)
		if err := tr.EnsureStages(ctx, stages); err != nil {
			return fmt.Errorf("ensure stages on tracker %q: %w", n, err)
		}
	}
	return nil
}

// StagesInUseError refuses a version of the definition that drops stages which still have tasks: no
// rule would ever move them again.
type StagesInUseError struct {
	Tasks []string // "stage: task", one per task
}

func (e *StagesInUseError) Error() string {
	return fmt.Sprintf("the new version has no stage for %d task(s) (%s): move them to another stage first, or keep the stage until it is empty", len(e.Tasks), strings.Join(e.Tasks, ", "))
}

// CheckRemovedStages returns a *StagesInUseError when next lacks a stage of eng's workflow that still
// has open tasks. It asks through eng, because a tracker opened for next no longer sees the stage.
func CheckRemovedStages(ctx context.Context, eng *core.Engine, next *core.CompiledWorkflow) error {
	cw := eng.Workflow()
	gone := removedStages(cw, next)
	if len(gone) == 0 {
		return nil
	}
	var held []string
	for _, envName := range core.OrderedEnvironments(cw.Definition.Factory.Environments) {
		env := cw.Definition.Factory.Environments[envName]
		tr, ok := eng.Tracker(env.Tracker)
		if !ok {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			return fmt.Errorf("look for tasks in the removed stages: list %s: %w", env.Tracker, err)
		}
		for _, ref := range refs {
			ref.Tracker = firstNonEmpty(ref.Tracker, env.Tracker)
			task, err := tr.ReadTask(ctx, ref)
			if err != nil {
				return fmt.Errorf("look for tasks in the removed stages: read %s: %w", ref, err)
			}
			if !task.Closed && gone[task.Stage] {
				held = append(held, task.Stage+": "+ref.String())
			}
		}
	}
	return stagesInUse(held)
}

func stagesInUse(held []string) error {
	if len(held) == 0 {
		return nil
	}
	slices.Sort(held)
	return &StagesInUseError{Tasks: slices.Compact(held)}
}

// removedStages are the stages of cw that next lacks. A final stage does not count: nothing waits in it.
func removedStages(cw, next *core.CompiledWorkflow) map[string]bool {
	gone := map[string]bool{}
	for name, st := range cw.Stages {
		if _, ok := next.Stages[name]; !ok && st.Kind != core.StageFinal {
			gone[name] = true
		}
	}
	return gone
}

// checkRunsReach refuses next while an agent runs whose outcome moves its task to a stage that next
// lacks: the run ends by the rules it started with.
func (d *driver) checkRunsReach(ctx context.Context, next *core.CompiledWorkflow) error {
	gone := removedStages(d.cw, next)
	if len(gone) == 0 {
		return nil
	}
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return err
	}
	var held []string
	for _, r := range runs {
		targets := []string{d.cw.Stages[r.Stage].NextOnEvidence}
		for _, rule := range d.cw.Rules {
			if rule.Node != r.Node {
				continue
			}
			for _, eff := range rule.Do {
				if eff.Kind == core.EffectStageSet {
					targets = append(targets, str(eff.Args["value"]))
				}
			}
		}
		for _, stage := range targets {
			if gone[stage] {
				held = append(held, fmt.Sprintf("%s: %s, where the running %s may move it", stage, core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}, r.Node))
			}
		}
	}
	return stagesInUse(held)
}
