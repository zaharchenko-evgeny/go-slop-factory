package processkit

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	// FactParts are the tasks that an agent split this one into.
	FactParts = "parts"
	// FactEarlier are the tasks of other trackers that must be done before this one. Those of its own
	// tracker are its blockers.
	FactEarlier = "earlier"

	// slotParts is the comment that lists FactParts. It is no process value, whose names belong to the workflow.
	slotParts  = "process.parts"
	titleParts = "Parts"
)

// startsAfter is the line of the text of a part that names its FactEarlier.
var startsAfter = regexp.MustCompile(`(?m)^Starts after (.+)\.\s*$`)

// part is one piece of a task, as the agent that split it reports it.
type part struct {
	title, body, env string
	labels, after    []string
}

// partsOf reads the whole list before a task exists, so that the agent can correct and repeat it.
func (h handler) partsOf(v any, home string) ([]part, error) {
	list, _ := v.([]any)
	if len(list) == 0 || len(list) > maxSubtasks {
		return nil, fmt.Errorf("parts must be a list of 1 to %d parts", maxSubtasks)
	}
	envs, earlier := h.cw.Definition.Factory.Environments, map[string]bool{}
	out := make([]part, 0, len(list))
	for i, item := range list {
		m, _ := item.(map[string]any)
		str := func(key string) string { return strings.TrimSpace(trackerkit.Str(m[key])) }
		p := part{title: str("title"), body: str("body"), env: str("environment"), labels: trackerkit.StrList(m["labels"]), after: trackerkit.StrList(m["after"])}
		if p.env == "" {
			p.env = home
		}
		if _, ok := envs[p.env]; !ok {
			return nil, fmt.Errorf("part %q: unknown environment %q, choose one of %s", p.title, p.env, strings.Join(slices.Sorted(maps.Keys(envs)), ", "))
		}
		if p.title == "" {
			return nil, fmt.Errorf("part %d has no title", i+1)
		}
		if earlier[p.title] {
			return nil, fmt.Errorf("two parts have the title %q", p.title)
		}
		for _, title := range p.after {
			if !earlier[title] {
				return nil, fmt.Errorf("part %q comes after %q, which is the title of no earlier part", p.title, title)
			}
		}
		earlier[p.title] = true
		out = append(out, p)
	}
	return out, nil
}

// startParts opens a task for each part, in the tracker of its environment, and lists them on the parent.
// A part is known by its title, so a repeat finds those that exist.
func (h handler) startParts(ctx context.Context, disp core.EffectDispatcher, eff core.Effect) error {
	parts, err := h.partsOf(eff.Args["parts"], eff.Target.Env)
	if err != nil {
		return fmt.Errorf("%s: %w", eff.Kind, err)
	}
	refs, lines := map[string]core.TaskRef{}, make([]any, 0, len(parts))
	for _, p := range parts {
		home := trackerkit.EnvTracker(h.cw.Definition, p.env)
		var blockers, others []string
		for _, title := range p.after {
			if ref := refs[title]; ref.Tracker == home {
				blockers = append(blockers, ref.ID)
			} else {
				others = append(others, link(ctx, disp, ref, home))
			}
		}
		body := p.body
		if len(others) > 0 {
			body += "\n\nStarts after " + strings.Join(others, ", ") + "."
		}
		one := eff
		one.Key = core.EffectKey("part", eff.Target.Tracker, eff.Target.ID, p.title)
		one.Args = map[string]any{"stage": eff.Args["stage"], "title": p.title, "body": body, "environment": p.env, "labels": p.labels, argBlockers: blockers}
		ref, err := h.openSubtask(ctx, disp, one, nil, 1, 1, false)
		if err != nil {
			return fmt.Errorf("part %q: %w", p.title, err)
		}
		if err := h.refuseFinished(ctx, disp, ref); err != nil {
			return fmt.Errorf("part %q: %w", p.title, err)
		}
		refs[p.title] = ref
		lines = append(lines, address(ctx, disp, ref, trackerkit.RefText(ref, eff.Target.Tracker))+" "+p.title)
	}
	list, err := trackerkit.FormatValue(titleParts, lines)
	if err != nil {
		return err
	}
	return disp.DispatchEffect(ctx, core.Effect{Key: eff.Key + "|parts", Kind: trackerkit.EffectCommentUpsert, Target: eff.Target, Args: map[string]any{"slot": slotParts, "body": list}})
}

// refuseFinished refuses a part that an earlier split opened and that is over. To list it again would end
// the wait at once, and with a rejected part the task would go back to the agent for ever.
func (h handler) refuseFinished(ctx context.Context, disp core.EffectDispatcher, ref core.TaskRef) error {
	tr, _ := disp.Tracker(ref.Tracker)
	tf, err := tr.ReadTask(ctx, ref)
	if err == nil && (tf.Closed || h.cw.IsFinalStage(tf.Stage)) {
		err = fmt.Errorf("%s has this title and is over: leave it out, or give what is still missing a title of its own", ref)
	}
	return err
}

// link writes a reference to ref for people who read it on tracker home. Trackers make a link of their own
// tasks only, so that of another tracker gets its address.
func link(ctx context.Context, disp core.EffectDispatcher, ref core.TaskRef, home string) string {
	text := trackerkit.RefText(ref, home)
	if ref.Tracker == home {
		return text
	}
	return address(ctx, disp, ref, text)
}

// address makes text a link to ref where the tracker has a page for it.
func address(ctx context.Context, disp core.EffectDispatcher, ref core.TaskRef, text string) string {
	if tr, ok := disp.Tracker(ref.Tracker); ok {
		if tf, err := tr.ReadTask(ctx, ref); err == nil && tf.URL != "" {
			return "[" + text + "](" + tf.URL + ")"
		}
	}
	return text
}

// parseLink reads what link and address wrote.
func parseLink(text, home string) core.TaskRef {
	if name, _, ok := strings.Cut(strings.TrimPrefix(text, "["), "]("); ok {
		text = name
	}
	return trackerkit.ParseRef(text, home)
}

// partRefs returns the parts that the comment on task lists. Like a process value, it counts only when the
// factory wrote it, or someone who may change the task.
func partRefs(task core.TaskFacts) (refs []string, err error) {
	for _, c := range trackerkit.Comments(task) {
		if c.Slot != slotParts || !c.Trusted {
			continue
		}
		value, _, err := trackerkit.ParseValue(titleParts, c.Body)
		if err != nil {
			return nil, fmt.Errorf("the comment that lists the parts cannot be read: %w", err)
		}
		refs = nil
		lines, _ := value.([]any)
		for _, line := range lines {
			first, _, _ := strings.Cut(trackerkit.Str(line), " ")
			refs = append(refs, trackerkit.RefText(parseLink(first, task.Tracker), task.Tracker))
		}
	}
	return refs, nil
}

// earlierRefs returns the tasks that the text of task says it starts after. Anyone may have written such a
// line, so what names no task of a known tracker is only text.
func earlierRefs(ctx context.Context, task core.TaskFacts) (refs []string) {
	named := startsAfter.FindAllStringSubmatch(trackerkit.Body(task), -1)
	if len(named) == 0 {
		return nil
	}
	for _, text := range strings.Split(named[len(named)-1][1], ", ") {
		ref := parseLink(text, "")
		if _, ok := core.TrackerFrom(ctx, ref.Tracker); ok && ref.Tracker != task.Tracker {
			refs = append(refs, ref.String())
		}
	}
	return refs
}

// Expand tells each agent that may split a task which other projects it can give a part to.
func Expand(def *core.Definition) {
	envs := def.Factory.Environments
	if len(envs) < 2 {
		return
	}
	var projects []string
	for _, name := range slices.Sorted(maps.Keys(envs)) {
		text := "\n  - `" + name + "`"
		var repos []string
		for _, r := range envs[name].Repos {
			repos = append(repos, r.Name)
		}
		if len(repos) > 0 {
			text += " (" + strings.Join(repos, ", ") + ")"
		}
		if rt, err := runtimekit.EnvironmentRuntime(envs[name]); err == nil && rt.Description != "" {
			text += ": " + rt.Description
		}
		projects = append(projects, text)
	}
	def.Workflow.Nodes = maps.Clone(def.Workflow.Nodes)
	for name, spec := range def.Workflow.Nodes {
		spec.Outcomes = maps.Clone(spec.Outcomes)
		for key, o := range spec.Outcomes {
			if slices.ContainsFunc(o.Do, splits) {
				o.Description = strings.TrimSpace(o.Description + " A part goes to this project, or to another one with `environment`:" + strings.Join(projects, ""))
				spec.Outcomes[key] = o
			}
		}
		def.Workflow.Nodes[name] = spec
	}
}

func splits(eff map[string]any) bool {
	args, _ := eff[EffectSubtaskStart].(map[string]any)
	return args["parts"] != nil
}
