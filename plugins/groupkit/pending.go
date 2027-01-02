package groupkit

import (
	"maps"
	"slices"
	"strings"
	"time"

	"cel.dev/cel-go/cel"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// Question is a step that the people of a group were asked to finish and did not finish yet.
type Question struct {
	Node    string
	Group   string
	Body    string // the comment that asks, without the list of answers
	Answers []Answer
	AskedAt time.Time
}

// Answer is one way to finish the step.
type Answer struct {
	Reply       string // what WithChoice takes, or the first line of the comment that chooses it
	Description string
}

// Questions returns the open questions of a task in its current stage.
func Questions(cw *core.CompiledWorkflow, task core.TaskFacts) ([]Question, error) {
	steps, err := stepsOf(cw)
	if err != nil {
		return nil, err
	}
	comments := trackerkit.Comments(task)
	var out []Question
	for _, node := range slices.Sorted(maps.Keys(steps)) {
		s := steps[node]
		s.group = s.group.For(task)
		i, since, seen := asked(node, task, comments)
		if i < 0 {
			continue
		}
		if _, outcome, _ := s.answer(node, task.Tracker, comments, since); outcome != "" || s.agent && peopleFacts(steps).heard(s, task.Tracker, comments[seen+1:], since) != "" {
			continue
		}
		body, _, _ := strings.Cut(comments[i].Body, answerHint)
		q := Question{Node: node, Group: s.name, Body: strings.TrimSpace(body), AskedAt: comments[i].CreatedAt}
		for _, o := range s.answers {
			q.Answers = append(q.Answers, Answer{Reply: s.reply(node, o.Name), Description: o.Description})
		}
		out = append(out, q)
	}
	return out, nil
}

// Awaited is a group whose people a condition still needs.
type Awaited struct {
	Group  string
	Review bool // a review of the pull request, otherwise a comment on the task
}

// AwaitedBy returns the groups with people that the condition src names and that have not fulfilled their
// part of it. A review is awaited only once there is a pull request.
func AwaitedBy(cw *core.CompiledWorkflow, src string, facts core.Facts) ([]Awaited, error) {
	groups, err := Of(cw.Definition.Factory)
	if err != nil || len(groups) == 0 || src == "" {
		return nil, err
	}
	fulfilled, _ := celVars(cw, facts)[Section].(map[string]map[string]bool)
	var out []Awaited
	env, err := cel.NewCustomEnv(cel.Macros(cel.StandardMacros...), cel.Macros(macros(func(cond, group string) {
		a := Awaited{Group: group, Review: cond != condAnswered}
		if groups[group].People == nil || fulfilled[group][cond] || a.Review && vcs.PRFromFacts(facts) == nil || slices.Contains(out, a) {
			return
		}
		out = append(out, a)
	})...))
	if err != nil {
		return nil, err
	}
	env.Parse(src) // Compile has accepted it already
	return out, nil
}

// TakesAnswers reports whether a comment of a person can finish a step in the stage, also before people are
// asked. A step that does not name its stage counts for every one.
func TakesAnswers(cw *core.CompiledWorkflow, stage string) bool {
	names := func(src, stage string) bool {
		return strings.Contains(src, `"`+stage+`"`) || strings.Contains(src, `'`+stage+`'`)
	}
	return slices.ContainsFunc(cw.Rules, func(r core.CompiledRule) bool {
		if !slices.ContainsFunc(r.Do, func(e core.CompiledEffect) bool { return e.Kind == EffectAnswer }) {
			return false
		}
		if names(r.WhenSource, stage) {
			return true
		}
		for other := range cw.Stages {
			if names(r.WhenSource, other) {
				return false
			}
		}
		return true
	})
}
