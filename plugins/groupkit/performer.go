package groupkit

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// OutcomeHandOver is the outcome that the agent of a group reports when people have to decide.
const OutcomeHandOver = "hand-over"

// HasPeople reports whether people of the named group may finish its steps, and agents whether an agent
// of it starts them.
func HasPeople(fc core.FactoryConfig, group string) (people, agents bool) {
	groups, _ := Of(fc) // Expand reports the error
	g := groups[group]
	return g.People != nil, len(g.Agents) > 0
}

// Expand turns each node whose agent is a group into what the kernel runs: the node of the group's agent,
// and rules that ask the people of the group and take their answer as the outcome of the node. Every way
// to describe a process gets it, because it works on the stages, nodes and rules they all become.
func Expand(def *core.Definition) error {
	groups, err := Of(def.Factory)
	if err != nil || len(groups) == 0 {
		return err
	}
	rk := runtimekit.Config(*def)
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		if _, clash := rk.Agents[name]; clash {
			errs = append(errs, fmt.Errorf("group %q: an agent has the same name", name))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	def.Workflow.Nodes = maps.Clone(def.Workflow.Nodes)
	def.Workflow.Stages.Working = maps.Clone(def.Workflow.Stages.Working)
	waits := map[string]int{} // stage -> steps in it that people may finish
	for name, spec := range def.Workflow.Nodes {
		if groups[spec.Agent].People != nil {
			_, stages, _ := scopeOf(def.Workflow, name) // expandNode reports the error
			for _, s := range stages {
				waits[s]++
			}
		}
	}
	for _, node := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
		group := def.Workflow.Nodes[node].Agent
		if g, ok := groups[group]; ok {
			if err := expandNode(def, node, group, g, waits); err != nil {
				errs = append(errs, fmt.Errorf("node %q of the group %q: %w", node, group, err))
			}
		}
	}
	return errors.Join(errs...)
}

func expandNode(def *core.Definition, name, group string, g Group, waits map[string]int) error {
	spec := def.Workflow.Nodes[name]
	if len(g.Agents) > 1 {
		return errors.New("only one agent of a group can start a step: name the agent, or use a group with one")
	}
	if len(g.Agents) == 1 {
		spec.Agent = g.Agents[0]
	} else {
		declarePerson(&def.Factory, group)
	}
	if g.People != nil {
		if strings.Contains(name, ".") {
			return errors.New("the name of a step that people answer must not contain a dot")
		}
		scope, stages, err := scopeOf(def.Workflow, name)
		if err != nil {
			return err
		}
		asked := fmt.Sprintf("holds(people[%q].asked)", name)
		paused := fmt.Sprintf("(%s && !%s)", asked, heard(name))
		shared := slices.ContainsFunc(stages, func(s string) bool { return waits[s] > 1 })
		for _, s := range stages {
			w := def.Workflow.Stages.Working[s]
			w.PausedWhen = orCond(w.PausedWhen, paused)
			def.Workflow.Stages.Working[s] = w
		}
		if len(g.Agents) == 1 {
			if err := addHandOver(&spec, name, group, g, shared); err != nil {
				return err
			}
			spec.When = scope + " && !" + paused
		}
		def.Workflow.Rules = append(slices.Clone(def.Workflow.Rules), peopleRules(spec, name, group, g, scope, asked, shared)...)
	}
	def.Workflow.Nodes[name] = spec
	return nil
}

func orCond(a, b string) string {
	if a == "" {
		return b
	}
	return fmt.Sprintf("(%s) || %s", a, b)
}

// declarePerson adds the group as an agent that is a person: its steps start no run.
func declarePerson(fc *core.FactoryConfig, group string) {
	agents := map[string]any{}
	if old, ok := fc.Config[runtimekit.SectionAgents].(map[string]any); ok {
		agents = maps.Clone(old)
	}
	agents[group] = map[string]any{"harness": runtimekit.HarnessHuman}
	fc.Config = maps.Clone(fc.Config)
	fc.Config[runtimekit.SectionAgents] = agents
}

var readsEvent = regexp.MustCompile(`\bevent\.`)

// scopeOf returns when the step is under way, which is when an answer counts, and the stages it is in.
func scopeOf(w core.WorkflowConfig, name string) (string, []string, error) {
	when := strings.TrimSpace(w.Nodes[name].When)
	if readsEvent.MatchString(when) {
		return "", nil, errors.New("its `when` reads the event that starts it, so an answer that comes later cannot be told from an old one: test the task instead")
	}
	var owned, stages []string
	for _, s := range slices.Sorted(maps.Keys(w.Stages.Working)) {
		switch {
		case w.Stages.Working[s].Node == name:
			owned = append(owned, fmt.Sprintf("task.stage == %q", s))
			stages = append(stages, s)
		case strings.Contains(when, `"`+s+`"`) || strings.Contains(when, `'`+s+`'`):
			stages = append(stages, s)
		}
	}
	switch {
	case when == "" && len(owned) == 0:
		return "", nil, errors.New("say when it is under way: make it the node of a working stage, or test the task in its `when`")
	case when == "":
		return "(" + strings.Join(owned, " || ") + ")", stages, nil
	case len(owned) == 0 || len(owned) == 1 && strings.Contains(when, owned[0]):
		return "(" + when + ")", stages, nil
	}
	return fmt.Sprintf("(%s) && (%s)", strings.Join(owned, " || "), when), stages, nil
}

// addHandOver gives the agent the outcome that asks people. What workflow.yaml says under the same name,
// such as a notification, goes first.
func addHandOver(spec *core.NodeSpec, name, group string, g Group, shared bool) error {
	spec.Outcomes = maps.Clone(spec.Outcomes)
	if len(spec.Outcomes) == 0 {
		return errors.New("declare its outcomes: they are the answers people can give")
	}
	o := spec.Outcomes[OutcomeHandOver]
	for _, eff := range o.Do {
		if eff[core.EffectStageSet] != nil {
			return fmt.Errorf("remove stage.set from the outcome %s: the step stays where it is until a person answers", OutcomeHandOver)
		}
	}
	o.Description = strings.TrimSpace(cmp.Or(o.Description, fmt.Sprintf("You cannot decide this: a person of the group %s decides.", group)) + " " + handOverRules(spec, name, g, shared))
	o.Do = append(slices.Clone(o.Do), ask(name, group, g, "$run.summary"))
	spec.Outcomes[OutcomeHandOver] = o
	return nil
}

var readsRun = regexp.MustCompile(`\$run\.(\w+)`)

// handOverRules tells the agent what its question needs to work. How to word it is up to its role.
func handOverRules(spec *core.NodeSpec, name string, g Group, shared bool) string {
	var answers []string
	for _, o := range slices.Sorted(maps.Keys(spec.Outcomes)) {
		if o == OutcomeHandOver || slices.ContainsFunc(readsRun.FindAllStringSubmatch(fmt.Sprint(spec.Outcomes[o].Do), -1), func(m []string) bool { return m[1] != "summary" && m[1] != "note" }) {
			continue
		}
		answers = append(answers, "`"+step{shared: shared}.reply(name, o)+"`")
	}
	rules := "Your summary is posted on the task word for word as the question to them, and nothing is added to it."
	logins := slices.Clone(g.People.Logins.All)
	for _, p := range slices.Sorted(maps.Keys(g.People.Logins.By)) {
		logins = append(logins, g.People.Logins.By[p]...)
	}
	if g.People.State != "" {
		rules += " Those whom only the task names are mentioned in front of it if you do not."
	}
	if len(logins) > 0 {
		rules += " Mention them, so that they hear of it: @" + strings.Join(slices.Compact(logins), ", @") + "."
	}
	return rules + " Tell them what to answer: a comment with one of these alone on its first line, a reason may follow below it: " + strings.Join(answers, ", ") +
		". If they wrote something else after an earlier question, it is their reply to you: report the outcome they mean, or hand over again with your answer."
}

// ask is the effect that asks the people of g to finish a step. text is what the agent wrote, if one asks.
func ask(node, group string, g Group, text string) map[string]any {
	args := map[string]any{"node": node, "group": group}
	if text != "" {
		args["text"], args["seen"] = text, "$event."+runtimekit.DataSeen
	}
	if g.People.State != "" {
		args["people"] = "$state." + g.People.State
	}
	return map[string]any{EffectAsk: args}
}

// stays reports whether the step is still under way after the effects: they set neither the stage nor a
// label that the step tests. An answer that gives them is then marked as used.
func stays(spec core.NodeSpec, do []map[string]any) bool {
	return !slices.ContainsFunc(do, func(eff map[string]any) bool {
		label := eff[trackerkit.EffectLabelSet]
		if m, ok := label.(map[string]any); ok {
			label = m["value"]
		}
		return eff[core.EffectStageSet] != nil || label != nil && strings.Contains(spec.When, fmt.Sprintf("%q", label))
	})
}

// answerKinds are the events after which a comment of a person may be new.
func answerKinds() []string {
	return []string{core.EventStageChanged, core.EventScheduleTick, trackerkit.EventLabelAdded, trackerkit.EventHumanComment}
}

// heard is true when a person wrote something to the agent of the step that is not an answer yet.
func heard(node string) string { return fmt.Sprintf("holds(people[%q].heard != \"\")", node) }

// hearComments starts the agent of a step that asked people again for a comment in free words.
func hearComments(_ core.Definition, name string, spec core.NodeSpec) (core.NodePlan, error) {
	if !slices.ContainsFunc(spec.Outcomes[OutcomeHandOver].Do, func(eff map[string]any) bool { return eff[EffectAsk] != nil }) {
		return core.NodePlan{}, nil
	}
	return core.NodePlan{Triggers: []core.NodeTrigger{{Suffix: "comment", On: answerKinds(), When: heard(name)}}}, nil
}

// heardKey lets a step run again in the same stage, once for each comment it has to read.
func heardKey(facts core.Facts) string {
	people, _ := facts.Namespaces[FactPeople].(map[string]any)
	var ids []string
	for _, node := range slices.Sorted(maps.Keys(people)) {
		if p, _ := people[node].(map[string]any); p["heard"] != "" {
			ids = append(ids, trackerkit.Str(p["heard"]))
		}
	}
	return strings.Join(ids, ",")
}

// peopleRules take an answer, also while the agent works, and ask the people of a group without an agent
// as soon as the step is under way. shared is for a stage with several such steps, where an answer names
// its step.
func peopleRules(spec core.NodeSpec, name, group string, g Group, scope, asked string, shared bool) []core.RawRule {
	envs := spec.Environments
	if spec.Environment != "" {
		envs = []string{spec.Environment}
	}
	on := answerKinds()
	fact := func(key string) string { return fmt.Sprintf("$people.%s.%s", name, key) }
	answer := map[string]any{EffectAnswer: map[string]any{"node": name, "group": group, "outcome": fact("outcome"),
		"by": fact("by"), "text": fact("text"), "comment": fact("comment"), "stage": "$task.stage", "shared": shared}}
	answered := fmt.Sprintf("holds(people[%q].outcome != \"\")", name)
	take := core.RawRule{ID: "people:" + name + ":answer", Environments: envs, On: on, When: scope + " && " + answered, Do: []map[string]any{answer}}
	var rules []core.RawRule
	for _, o := range slices.Sorted(maps.Keys(spec.Outcomes)) {
		if out := spec.Outcomes[o]; o != OutcomeHandOver && (stays(spec, out.Do) || out.Else != "" && stays(spec, spec.Outcomes[out.Else].Do)) {
			rules = append(rules, core.RawRule{ID: "people:" + name + ":used:" + o, Environments: envs, On: []string{core.EventRunFinished},
				When: fmt.Sprintf("event.node == %q && event.outcome == %q && holds(event.comment != \"\")", name, o),
				Do:   []map[string]any{{EffectUsed: map[string]any{"node": name, "outcome": o, "by": "$event.person", "comment": "$event.comment"}}}})
		}
	}
	if len(g.Agents) == 0 {
		question := core.RawRule{ID: "people:" + name + ":ask", Environments: envs, On: on, When: fmt.Sprintf("%s && !%s && !%s", scope, asked, answered),
			Do: []map[string]any{ask(name, group, g, "")}}
		return append(rules, question, take)
	}
	take.On = append(slices.Clone(on), core.EventRunActive)
	take.Do = []map[string]any{{core.EffectRunCancel: map[string]any{"node": name}}, answer}
	return append(rules, take)
}
