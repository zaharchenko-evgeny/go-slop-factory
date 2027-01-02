package processkit

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// FactSubtasks is the namespace of the subtasks the current step of a task waits for, by state key.
const FactSubtasks = "subtasks"

// The record of a step that opened subtasks, a process value on the task. `started` ties it to one
// visit of the stage: a record of an earlier visit does not count.
const (
	recordStarted = "started"
	recordTask    = "task"  // the only subtask
	recordTasks   = "tasks" // one for each item
	recordOf      = "of"    // how many there will be

	argBlockers = "blocked_by" // refs on the tracker of the subtask
)

// partOf is the line of the text of a subtask that names the task which opened it.
var partOf = regexp.MustCompile(`(?m)^Part of (\S+)\.\s*$`)

func (h handler) startSubtasks(ctx context.Context, disp core.EffectDispatcher, eff core.Effect) error {
	step, since := text(eff, "step"), text(eff, "since")
	if eff.Args["parts"] != nil {
		return h.startParts(ctx, disp, eff)
	}
	if step == "" { // nobody waits for it
		_, err := h.openSubtask(ctx, disp, eff, nil, 1, 1, false)
		return err
	}
	if since == "" { // the tracker lags behind, or a person wrote the stage: confirm it, the next pass opens the subtasks
		tr, ok := disp.Tracker(eff.Target.Tracker)
		if !ok {
			return fmt.Errorf("step %s: no tracker %q", step, eff.Target.Tracker)
		}
		ref := core.TaskRef{Tracker: eff.Target.Tracker, ID: eff.Target.ID}
		tf, err := tr.ReadTask(ctx, ref)
		if err != nil || !tf.StageSince.IsZero() {
			return err
		}
		return tr.Apply(ctx, core.Effect{Kind: core.EffectStageSet, Target: taskTarget(ref), Args: map[string]any{"value": tf.Stage}})
	}
	refs := trackerkit.StrList(eff.Args["tasks"])
	each, multiple := eff.Args["each"]
	items, err := itemsOf(each, eff.Args["max"])
	if err != nil {
		return fmt.Errorf("step %s: %w", step, err)
	}
	if !multiple {
		items = []any{nil}
	}
	todo := items[min(len(refs), len(items)):]
	if seq, _ := eff.Args["sequential"].(bool); seq && len(todo) > 1 {
		todo = todo[:1]
	}
	for _, item := range todo {
		ref, err := h.openSubtask(ctx, disp, eff, item, len(refs)+1, len(items), multiple)
		if err != nil {
			return fmt.Errorf("step %s: subtask %d: %w", step, len(refs)+1, err)
		}
		refs = append(refs, trackerkit.RefText(ref, eff.Target.Tracker))
	}
	record := map[string]any{recordStarted: since, recordTasks: refs, recordOf: len(items)}
	if !multiple {
		record = map[string]any{recordStarted: since, recordTask: refs[0]}
	}
	return disp.DispatchEffect(ctx, core.Effect{Key: eff.Key + "|record", Kind: EffectStateSet, Target: eff.Target, Args: map[string]any{"key": step, "value": record}})
}

func itemsOf(each, limit any) ([]any, error) {
	var items []any
	switch v := each.(type) {
	case nil:
	case []any:
		items = v
	case []string:
		for _, s := range v {
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("each must be a list, it is %v", each)
	}
	most := maxSubtasks
	if limit != nil {
		if _, err := fmt.Sscan(trackerkit.Str(limit), &most); err != nil {
			return nil, fmt.Errorf("max must be a number, it is %v", limit)
		}
	}
	if len(items) > most {
		return nil, fmt.Errorf("%d items, and max is %d", len(items), most)
	}
	return items, nil
}

// openSubtask creates one subtask with a copy of the process values. The stage comes last, because a
// task with a stage may start at once; a repeat after a crash finds the same task by its key.
func (h handler) openSubtask(ctx context.Context, disp core.EffectDispatcher, eff core.Effect, item any, n, total int, multiple bool) (core.TaskRef, error) {
	env := text(eff, "environment")
	if env == "" {
		env = eff.Target.Env
	}
	trackerName, tr, err := h.tracker(disp, env)
	if err != nil {
		return core.TaskRef{}, err
	}
	creator, ok := tr.(core.TaskCreator)
	if !ok {
		return core.TaskRef{}, fmt.Errorf("tracker %q cannot create tasks", trackerName)
	}
	title := text(eff, "title")
	if parent := text(eff, "parent"); parent != "" && !multiple {
		title += ": " + parent
	}
	if strings.Contains(title, "$item") {
		title = strings.ReplaceAll(title, "$item", shortItem(item, n))
	} else if multiple {
		title += fmt.Sprintf(" (%d/%d)", n, total)
	}
	body := strings.TrimSpace(trackerkit.NoMarkers(text(eff, "body")) + "\n\nPart of " + link(ctx, disp, core.TaskRef{Tracker: eff.Target.Tracker, ID: eff.Target.ID}, trackerName) + ".")
	fields, _ := eff.Args["fields"].(map[string]any)
	given := make(map[string]string, len(fields))
	for k, v := range fields {
		given[k] = trackerkit.Str(v)
	}
	key := core.EffectKey("subtask", eff.Target.Tracker, eff.Target.ID, text(eff, "step"), text(eff, "since"), fmt.Sprint(n))
	if text(eff, "step") == "" {
		key = eff.Key
	}
	ref, err := creator.CreateTask(ctx, core.NewTaskSpec{Title: title, Body: body, Labels: trackerkit.StrList(eff.Args["labels"]),
		Fields:    trackerkit.ScopedFields(given, h.cw.Definition.Factory.Environments[env].Scope),
		BlockedBy: trackerkit.StrList(eff.Args[argBlockers]), Key: key})
	if err != nil {
		return ref, err
	}
	if tf, err := tr.ReadTask(ctx, ref); err != nil || tf.Stage != "" || tf.Closed {
		return ref, err
	}
	if linker, ok := tr.(trackerkit.SubtaskLinker); ok {
		if parents, ok := disp.Tracker(eff.Target.Tracker); ok {
			if err := linker.LinkSubtask(ctx, ref.ID, parents, eff.Target.ID); err != nil {
				return ref, err
			}
		}
	}
	values, _ := eff.Args["state"].(map[string]any)
	copies := map[string]any{}
	for k, v := range values {
		if _, isRecord := recordRefs(v); !isRecord {
			copies[k] = v
		}
	}
	if multiple {
		copies["item"] = item
	}
	for _, k := range slices.Sorted(maps.Keys(copies)) {
		note, err := trackerkit.StateComment(taskTarget(ref), k, copies[k])
		if err != nil {
			return ref, err
		}
		if err := tr.Apply(ctx, note); err != nil {
			return ref, err
		}
	}
	return ref, tr.Apply(ctx, core.Effect{Kind: core.EffectStageSet, Target: taskTarget(ref), Args: map[string]any{"value": text(eff, "stage")}})
}

// validateSubtasks refuses a subtask.start that would fail on its first task.
func validateSubtasks(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	var errs []error
	split := slices.ContainsFunc(cw.Rules, func(r core.CompiledRule) bool {
		return slices.ContainsFunc(r.Do, func(eff core.CompiledEffect) bool { return eff.Kind == EffectSubtaskStart && eff.Args["parts"] != nil })
	})
	for _, rule := range cw.Rules {
		for _, eff := range rule.Do {
			if eff.Kind != EffectSubtaskStart {
				continue
			}
			arg := func(name string) string { return trackerkit.Str(eff.Args[name]) }
			if _, ok := cw.Stages[arg("stage")]; !ok {
				errs = append(errs, fmt.Errorf("rule %q: %s needs the stage its tasks start in, %q is none", rule.ID, eff.Kind, arg("stage")))
			}
			if step := arg("step"); split && (step == FactParts || step == FactEarlier) {
				errs = append(errs, fmt.Errorf("rule %q: rename the step %s: where an agent splits a task, subtasks.%s has a meaning of its own", rule.ID, step, step))
			}
			if arg("title") == "" && eff.Args["parts"] == nil {
				errs = append(errs, fmt.Errorf("rule %q: %s needs a title", rule.ID, eff.Kind))
			}
			if eff.Args["each"] != nil && arg("step") == "" {
				errs = append(errs, fmt.Errorf("rule %q: %s with each needs the step that waits for the subtasks", rule.ID, eff.Kind))
			}
		}
	}
	return errs
}

// reportToParent writes a comment on the task that the target of eff is a part of.
func (h handler) reportToParent(ctx context.Context, disp core.EffectDispatcher, eff core.Effect) error {
	tr, ok := disp.Tracker(eff.Target.Tracker)
	if !ok {
		return fmt.Errorf("%s: no tracker %q", eff.Kind, eff.Target.Tracker)
	}
	tf, err := tr.ReadTask(ctx, core.TaskRef{Tracker: eff.Target.Tracker, ID: eff.Target.ID})
	if err != nil {
		return err
	}
	named, body := partOf.FindAllStringSubmatch(trackerkit.Body(tf), -1), text(eff, "value")
	if len(named) == 0 || body == "" {
		return nil
	}
	parent := parseLink(named[len(named)-1][1], eff.Target.Tracker) // the text before it may quote another
	if tr, ok = disp.Tracker(parent.Tracker); !ok {
		return fmt.Errorf("%s: no tracker %q", eff.Kind, parent.Tracker)
	}
	return tr.Apply(ctx, core.Effect{Key: eff.Key, Kind: trackerkit.EffectCommentPut, Target: taskTarget(parent), Args: map[string]any{"body": trackerkit.NoMarkers(body)}})
}

// shortItem names an item in a title: a text or a number as it is, anything else by its position.
func shortItem(item any, n int) string {
	switch item.(type) {
	case string, float64, int, bool:
		s := strings.Join(strings.Fields(trackerkit.Str(item)), " ")
		if r := []rune(s); len(r) > 80 {
			s = string(r[:80]) + "…"
		}
		return s
	}
	return fmt.Sprintf("#%d", n)
}

// recordRefs returns the subtasks of v when v is the record of a step that opened some.
func recordRefs(v any) (refs []string, ok bool) {
	m, _ := v.(map[string]any)
	if _, started := m[recordStarted].(string); !started {
		return nil, false
	}
	if one, ok := m[recordTask]; ok {
		return []string{trackerkit.Str(one)}, true
	}
	list, ok := m[recordTasks]
	return trackerkit.StrList(list), ok
}

// cancelSubtasks moves the open subtasks of a step of parent, or of all its steps when step is empty,
// to the cancelled stage, and those below them.
func (h handler) cancelSubtasks(ctx context.Context, disp core.EffectDispatcher, parent core.TaskRef, step string) error {
	tr, ok := disp.Tracker(parent.Tracker)
	if !ok {
		return fmt.Errorf("subtask.cancel: no tracker %q", parent.Tracker)
	}
	tf, err := tr.ReadTask(ctx, parent)
	if err != nil {
		return err
	}
	values, err := trackerkit.StateValues(tf)
	if err != nil {
		return err
	}
	var all []string
	if step == "" {
		if all, err = partRefs(tf); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if refs, ok := recordRefs(values[key]); ok && (step == "" || key == step) {
			all = append(all, refs...)
		}
	}
	for _, text := range all {
		if err := h.cancelTask(ctx, disp, trackerkit.ParseRef(text, parent.Tracker)); err != nil {
			return err
		}
	}
	return nil
}

func (h handler) cancelTask(ctx context.Context, disp core.EffectDispatcher, ref core.TaskRef) error {
	tr, ok := disp.Tracker(ref.Tracker)
	if !ok {
		return fmt.Errorf("subtask.cancel: no tracker %q", ref.Tracker)
	}
	tf, err := tr.ReadTask(ctx, ref)
	if err != nil || tf.Closed || h.cw.IsFinalStage(tf.Stage) {
		return err
	}
	if err := tr.Apply(ctx, core.Effect{Kind: core.EffectStageSet, Target: taskTarget(ref), Args: map[string]any{"value": StageCancelled}}); err != nil {
		return err
	}
	return h.cancelSubtasks(ctx, disp, ref, "")
}

// subtaskFacts reads the subtasks that the current visit of a stage opened.
type subtaskFacts struct{ cw *core.CompiledWorkflow }

func (subtaskFacts) Name() string      { return name }
func (subtaskFacts) Namespace() string { return FactSubtasks }

func (s subtaskFacts) Read(ctx context.Context, _ string, _ core.EnvironmentSpec, _ core.TaskRef, current core.Facts) (any, error) {
	out := map[string]any{}
	values, err := trackerkit.StateValues(current.Task)
	if err != nil {
		return nil, err
	}
	parts, err := partRefs(current.Task)
	if err != nil {
		return nil, err
	}
	for key, refs := range map[string][]string{FactParts: parts, FactEarlier: earlierRefs(ctx, current.Task)} {
		if len(refs) == 0 {
			continue
		}
		if out[key], err = s.subtasks(ctx, current.Task.Tracker, refs); err != nil {
			return nil, err
		}
	}
	for key, v := range values {
		refs, ok := recordRefs(v)
		if !ok || current.Task.StageSince.IsZero() || v.(map[string]any)[recordStarted] != core.StageSinceText(current.Task) {
			continue
		}
		step, err := s.subtasks(ctx, current.Task.Tracker, refs)
		if err != nil {
			return nil, err
		}
		if n, ok := v.(map[string]any)[recordOf]; ok {
			step[recordOf] = n
		}
		out[key] = step
	}
	return out, nil
}

// Watched implements core.Watcher: the facts change with the subtasks that are still open.
func (subtaskFacts) Watched(_ string, facts core.Facts) (on []core.TaskRef, ok bool) {
	steps, _ := facts.Namespaces[FactSubtasks].(map[string]any)
	for _, step := range steps {
		open, _ := step.(map[string]any)["open"].([]any)
		for _, ref := range open {
			on = append(on, trackerkit.ParseRef(fmt.Sprint(ref), facts.Task.Tracker))
		}
	}
	return on, true
}

func (s subtaskFacts) subtasks(ctx context.Context, home string, refs []string) (map[string]any, error) {
	items, results, open := []any{}, []any{}, []any{}
	for _, text := range refs {
		ref := trackerkit.ParseRef(text, home)
		tr, ok := core.TrackerFrom(ctx, ref.Tracker)
		if !ok {
			return nil, fmt.Errorf("no tracker %q for the subtask %s", ref.Tracker, text)
		}
		tf, err := tr.ReadTask(ctx, ref)
		if err != nil {
			return nil, err
		}
		values, err := trackerkit.StateValues(tf)
		if err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"task": text, "title": tf.Title, "stage": tf.Stage, "closed": tf.Closed, "state": values})
		if !tf.Closed && !s.cw.IsFinalStage(tf.Stage) {
			open = append(open, text)
		}
		result := map[string]any{"task": text, "end": tf.Stage}
		if r, ok := values["result"]; ok {
			result["result"] = r
		}
		results = append(results, result)
	}
	return map[string]any{"items": items, "tasks": refs, "open": open, "results": results, "of": len(refs)}, nil
}
