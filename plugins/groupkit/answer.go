package groupkit

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const (
	// FactPeople maps each step that people may finish to what they were asked and answered.
	FactPeople = "people"
	// EffectAsk asks the people of a group on the task.
	EffectAsk = "people.ask"
	// EffectAnswer applies the answer of a person as the outcome of the step.
	EffectAnswer = "people.answer"
	// EffectUsed records an answer that left the step under way, so that it does not count again.
	EffectUsed = "people.used"

	askSlot   = "people."
	usedSlot  = "people.used."
	attrSince = "since"

	answerHint = "\nReply with one of these"
)

func effectSpecs() []core.EffectSpec {
	str := func(text string) core.ArgSpec { return core.ArgSpec{Type: core.ArgString, Description: text} }
	return []core.EffectSpec{{
		Kind: EffectAsk, DefaultTarget: "task", Description: "ask the people of a group to finish a step",
		Args: map[string]core.ArgSpec{"node": str("step"), "group": str("group"), "text": str("what to decide, and what is known"),
			"seen":   str("ID of the last comment the agent has read"),
			"people": {Type: core.ArgJSON, Description: "the logins that a process value names"}},
		ResolveTarget: func(ref core.Ref, facts core.Facts, _ core.Event) core.Ref {
			ref.Attrs = maps.Clone(ref.Attrs)
			if ref.Attrs == nil {
				ref.Attrs = map[string]string{}
			}
			ref.Attrs[attrSince] = core.StageSinceText(facts.Task)
			return ref
		},
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, arg(eff, "node"), eff.Target.Attr(attrSince), arg(eff, "seen"))
		},
	}, {
		Kind: EffectAnswer, DefaultTarget: "task", Description: "finish a step with the answer of a person",
		Args: map[string]core.ArgSpec{"node": str("step"), "group": str("group"), "outcome": str("outcome"), "by": str("who answered"),
			"text": str("the reason"), "comment": str("ID of the comment"), "stage": str("stage of the step"),
			"shared": {Type: core.ArgBool, Description: "an answer has to name the step"}},
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, arg(eff, "node"), arg(eff, "comment"))
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			text := strings.TrimSpace(fmt.Sprintf("Decided by %s: %s.\n\n%s", arg(eff, "by"), arg(eff, "outcome"), arg(eff, "text")))
			rep := core.OutcomeReport{Node: arg(eff, "node"), Outcome: arg(eff, "outcome"), Note: text, Data: map[string]any{"summary": text}}
			return []core.DerivedEventSpec{{Kind: core.EventRunFinished, Run: rep.ToRunFacts(), Data: map[string]any{
				"node": rep.Node, "outcome": rep.Outcome, "launch_stage": arg(eff, "stage"), vcs.DataPerson: arg(eff, "by"), "comment": arg(eff, "comment")}}}
		},
	}, {
		Kind: EffectUsed, DefaultTarget: "task", Description: "record an answer that left the step under way",
		Args: map[string]core.ArgSpec{"node": str("step"), "outcome": str("outcome"), "by": str("who answered"), "comment": str("ID of the comment")},
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, arg(eff, "node"), arg(eff, "comment"))
		},
	}}
}

func arg(eff core.Effect, name string) string { return trackerkit.Str(eff.Args[name]) }

// step is a node that people may finish.
type step struct {
	group   Group
	name    string // of the group
	shared  bool   // an answer names the step, because its stage has others
	answers []core.OutcomeDescription
	calls   map[string]string // agent -> the only outcome that leads to its step
	agent   bool              // an agent works on the step, and reads what people write
}

// stepsOf finds the steps by the effects that Expand gave them.
func stepsOf(cw *core.CompiledWorkflow) (map[string]step, error) {
	groups, err := Of(cw.Definition.Factory)
	if err != nil {
		return nil, err
	}
	out := map[string]step{}
	for _, r := range cw.Rules {
		for _, eff := range r.Do {
			if eff.Kind != EffectAnswer {
				continue
			}
			node, group := trackerkit.Str(eff.Args["node"]), trackerkit.Str(eff.Args["group"])
			desc, err := core.DescribeNode(cw, node)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", EffectAnswer, err)
			}
			s := step{group: groups[group], name: group, shared: eff.Args["shared"] == true, agent: len(groups[group].Agents) > 0, answers: slices.DeleteFunc(desc.Outcomes, func(o core.OutcomeDescription) bool {
				return o.Name == OutcomeHandOver || slices.ContainsFunc(o.Inputs, func(in core.InputSpec) bool { return in.Field != "summary" && in.Field != "note" })
			})}
			s.calls = callsOf(cw, s.answers)
			out[node] = s
		}
	}
	return out, nil
}

// callsOf finds who takes over after each answer: the process says it already.
func callsOf(cw *core.CompiledWorkflow, answers []core.OutcomeDescription) map[string]string {
	calls := map[string]string{}
	for _, o := range answers {
		next := cw.Definition.Workflow.Nodes[cw.Stages[o.Stage].OwnerNode].Agent
		if _, twice := calls[next]; twice {
			calls[next] = ""
		} else if next != "" {
			calls[next] = o.Name
		}
	}
	maps.DeleteFunc(calls, func(_, outcome string) bool { return outcome == "" })
	return calls
}

func extension(cw *core.CompiledWorkflow, _ *core.Registry) (core.Extension, error) {
	steps, err := stepsOf(cw)
	if err != nil || len(steps) == 0 {
		return core.Extension{}, err
	}
	return core.Extension{Facts: peopleFacts(steps), Effects: handler(steps)}, nil
}

type peopleFacts map[string]step

func (peopleFacts) Name() string      { return FactPeople }
func (peopleFacts) Namespace() string { return FactPeople }

// Watched is true: the facts come from the task alone.
func (peopleFacts) Watched(string, core.Facts) ([]core.TaskRef, bool) { return nil, true }

func (p peopleFacts) Read(_ context.Context, _ string, _ core.EnvironmentSpec, _ core.TaskRef, facts core.Facts) (any, error) {
	comments := trackerkit.Comments(facts.Task)
	out := make(map[string]any, len(p))
	for node, s := range p {
		question, since, seen := asked(node, facts.Task, comments)
		s.group = s.group.For(facts.Task)
		c, outcome, text := s.answer(node, facts.Task.Tracker, comments, since)
		out[node] = map[string]any{"asked": question >= 0, "outcome": outcome, "text": text, "by": c.Author, "comment": c.ID, "heard": ""}
		if question >= 0 && outcome == "" && s.agent {
			out[node].(map[string]any)["heard"] = p.heard(s, facts.Task.Tracker, comments[seen+1:], since)
		}
	}
	return out, nil
}

// heard returns the ID of the last comment of a person of the group that the agent of s has to read.
func (p peopleFacts) heard(s step, tracker string, unread []trackerkit.Comment, since time.Time) string {
	for _, c := range slices.Backward(unread) {
		if c.IsBot || !c.CreatedAt.After(since) || !s.group.HasPerson(tracker, c.Author, c.Outsider) {
			continue
		}
		for node, other := range p {
			if outcome, _ := other.chosen(node, c.Body); outcome != "" {
				return ""
			}
		}
		return c.ID
	}
	return ""
}

// asked finds the comment that last asked people in the current stage, -1 without one, the time after
// which a comment can answer, and the last comment that the agent had read when it asked.
func asked(node string, task core.TaskFacts, comments []trackerkit.Comment) (question int, since time.Time, seen int) {
	slot := askSlot + node + "." + core.StageSinceText(task)
	asks := func(c trackerkit.Comment) bool {
		return c.Trusted && (c.Slot == slot || strings.HasPrefix(c.Slot, slot+"."))
	}
	question = lastIndex(comments, asks)
	seen = question
	if question >= 0 {
		if id := strings.TrimPrefix(comments[question].Slot[len(slot):], "."); id == trackerkit.NoComment {
			seen = -1
		} else if i := lastIndex(comments, func(c trackerkit.Comment) bool { return c.ID == id }); id != "" && i >= 0 {
			seen = i
		}
	}
	since = task.StageSince
	if since.IsZero() && question >= 0 { // somebody wrote the stage by hand
		since = comments[slices.IndexFunc(comments, asks)].CreatedAt
	}
	return question, since, seen
}

func lastIndex(comments []trackerkit.Comment, match func(trackerkit.Comment) bool) int {
	for i, c := range slices.Backward(comments) {
		if match(c) {
			return i
		}
	}
	return -1
}

// answer is the last comment of a person of the group that names an outcome, written after since. There is
// none while since is unknown, because an old comment could then finish the step.
func (s step) answer(node, tracker string, comments []trackerkit.Comment, since time.Time) (found trackerkit.Comment, outcome, text string) {
	if since.IsZero() {
		return found, "", ""
	}
	for _, c := range slices.Backward(comments) {
		if c.IsBot || !c.CreatedAt.After(since) || !s.group.HasPerson(tracker, c.Author, c.Outsider) {
			continue
		}
		if outcome, text = s.chosen(node, c.Body); outcome == "" {
			continue
		}
		if slices.ContainsFunc(comments, func(u trackerkit.Comment) bool { return u.Trusted && u.Slot == usedSlot+node+"."+c.ID }) {
			return found, "", ""
		}
		return c, outcome, text
	}
	return found, "", ""
}

// chosen returns the outcome that a comment names, or that leads to the agent it begins with, as in
// "/dev rename it", and the rest of the comment.
func (s step) chosen(node, body string) (outcome, text string) {
	choice, rest := chosen(body)
	for _, o := range s.answers {
		if strings.EqualFold(choice, s.reply(node, o.Name)) {
			return o.Name, rest
		}
	}
	if m := callRe.FindStringSubmatch(body); m != nil && !s.shared {
		for agent, outcome := range s.calls {
			if strings.EqualFold(agent, m[1]) {
				return outcome, strings.TrimSpace(body)
			}
		}
	}
	return "", ""
}

var callRe = regexp.MustCompile(`^\s*[/@]([\w-]+)`)

// reply is what a person writes to choose the outcome.
func (s step) reply(node, outcome string) string {
	if s.shared {
		return outcome + " " + node
	}
	return outcome
}

type handler map[string]step

func (handler) Name() string    { return Section }
func (handler) Kinds() []string { return []string{EffectAsk, EffectAnswer, EffectUsed} }

// Apply posts the question, or the record of an answer. An answer itself needs no call: the event derived from it applies the outcome.
func (h handler) Apply(ctx context.Context, eff core.Effect) error {
	if eff.Kind == EffectAnswer {
		return nil
	}
	disp := core.EffectDispatcherFrom(ctx)
	if disp == nil {
		return fmt.Errorf("%s needs an engine", eff.Kind)
	}
	node := arg(eff, "node")
	s, ok := h[node]
	if !ok {
		return fmt.Errorf("%s: no group answers for %q", eff.Kind, node)
	}
	slot, body := askSlot+node+"."+eff.Target.Attr(attrSince), ""
	if seen := arg(eff, "seen"); seen != "" {
		slot += "." + seen
	}
	if eff.Kind == EffectUsed {
		slot, body = usedSlot+node+"."+arg(eff, "comment"), fmt.Sprintf("Noted from %s: %s.", arg(eff, "by"), s.reply(node, arg(eff, "outcome")))
	} else {
		named := loginsOf(eff.Args["people"])
		body = arg(eff, "text") // of the agent: its role says how to write
		if strings.TrimSpace(body) == "" {
			body = s.question(node, eff.Target.Tracker, named)
		} else {
			body = mention(named, body)
		}
	}
	return disp.DispatchEffect(ctx, core.Effect{Key: eff.Key + "|comment", Kind: trackerkit.EffectCommentUpsert, Target: eff.Target,
		Args: map[string]any{"slot": slot, "body": trackerkit.NoMarkers(body)}})
}

// mention puts the people whom only the task names, and whom text leaves out, in front of it.
func mention(named []string, text string) string {
	missing := slices.DeleteFunc(slices.Clone(named), func(login string) bool {
		return regexp.MustCompile(`(?i)@` + regexp.QuoteMeta(login) + `(?:[^\w-]|$)`).MatchString(text)
	})
	if len(missing) == 0 {
		return text
	}
	return "@" + strings.Join(missing, ", @") + "\n\n" + text
}

// question asks for a step that no agent works on, in the words of the factory if it has some. named are
// the people whom only the task names.
func (s step) question(node, tracker string, named []string) string {
	var people, answers string
	if p := s.group.People; p != nil {
		if logins := slices.Concat(p.Logins.All, p.Logins.By[tracker], named); len(logins) > 0 {
			people = "@" + strings.Join(logins, ", @")
		}
		for _, o := range s.answers {
			answers += "- **" + s.reply(node, o.Name) + "**"
			for _, agent := range slices.Sorted(maps.Keys(s.calls)) {
				if s.calls[agent] == o.Name && !s.shared {
					answers += " or **/" + agent + "** and what to do"
				}
			}
			if o.Description != "" {
				answers += ": " + o.Description
			}
			answers += "\n"
		}
		if p.Question != "" {
			return strings.NewReplacer("{people}", people, "{step}", node, "{answers}", strings.TrimSpace(answers)).Replace(p.Question)
		}
	}
	if people == "" {
		people = s.name
	}
	return fmt.Sprintf("%s: please decide on “%s”.\n%s on the first line. A reason can follow below it.\n\n%s", people, node, answerHint, answers)
}

// checkSteps reports a step that people are asked to finish but cannot.
func checkSteps(cw *core.CompiledWorkflow) []error {
	steps, err := stepsOf(cw)
	if err != nil {
		return []error{err}
	}
	rk := runtimekit.Config(cw.Definition)
	var errs []error
	for _, node := range slices.Sorted(maps.Keys(steps)) {
		if len(steps[node].answers) == 0 {
			errs = append(errs, fmt.Errorf("node %q: people of the group %q cannot answer, because every outcome needs more than a summary", node, steps[node].name))
		}
		if cw.NodeTaskless(node) && !rk.IsHuman(cw.Definition.Workflow.Nodes[node].Agent) {
			errs = append(errs, fmt.Errorf("node %q: it can start without a task, where people of the group %q cannot answer: name its agent", node, steps[node].name))
		}
	}
	return errs
}
