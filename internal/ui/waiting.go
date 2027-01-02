package ui

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Who a task waits for.
const (
	WaitPerson    = "person"    // somebody has to act, How says in which way
	WaitAgent     = "agent"     // a run works on it
	WaitFactory   = "factory"   // no run works on it: the factory starts or retries the step itself
	WaitCondition = "condition" // the wait condition of its stage, such as CI or a label
)

// How a person ends a wait.
const (
	HowComment = "comment" // a comment on the task, one of Replies when there are any
	HowReview  = "review"  // a review of the pull request
	HowWork    = "work"    // the step itself, which has no agent
)

// Wait is one thing that a task waits for.
type Wait struct {
	Who       string      `json:"who"`
	How       string      `json:"how,omitempty"`
	Node      string      `json:"node,omitempty"`
	Group     string      `json:"group,omitempty"`
	Question  string      `json:"question,omitempty"`
	Replies   []WaitReply `json:"replies,omitempty"`
	Condition string      `json:"condition,omitempty"`
	RunID     string      `json:"run_id,omitempty"`
	Since     *time.Time  `json:"since,omitempty"`
}

// WaitReply is a comment that ends a wait: Text has to stand alone on its first line.
type WaitReply struct {
	Text        string `json:"text"`
	Description string `json:"description,omitempty"`
}

var factoryMarker = regexp.MustCompile(`(?s)<!-- factory:.*?-->`)

// PlainText is a comment without the marks that only the factory reads.
func PlainText(body string) string {
	return groupkit.WithoutChoice(factoryMarker.ReplaceAllString(body, ""))
}

// waitsOf returns what a task waits for, people first. runs are the active runs of the task, and
// knowsRuns is false on a surface that keeps no runs.
func waitsOf(cw *core.CompiledWorkflow, f core.Facts, runs []runtimekit.RunRecord, knowsRuns bool) []Wait {
	st, ok := cw.Stages[f.Task.Stage]
	if !ok || st.Kind == core.StageFinal {
		return nil
	}
	out := personWaits(cw, st, f)
	if st.Kind == core.StageWaiting {
		if len(out) == 0 {
			out = append(out, Wait{Who: WaitCondition, Condition: st.WaitSource, Since: sinceOf(f.Task)})
		}
		return out
	}
	for _, r := range runs {
		if !slices.ContainsFunc(out, func(w Wait) bool { return w.Node == r.Node }) {
			since := r.StartedAt
			out = append(out, Wait{Who: WaitAgent, Node: r.Node, RunID: string(r.RunID), Since: &since})
		}
	}
	if len(out) > 0 || st.OwnerNode == "" {
		return out
	}
	w := Wait{Who: WaitFactory, Node: st.OwnerNode, Since: sinceOf(f.Task)}
	agent := cw.Definition.Workflow.Nodes[st.OwnerNode].Agent
	groups, _ := groupkit.Of(cw.Definition.Factory) // validation reports the error
	_, isGroup := groups[agent]
	switch {
	case isGroup: // the next pass asks its people
	case runtimekit.Config(cw.Definition).IsHuman(agent):
		w.Who, w.How = WaitPerson, HowWork
	case !knowsRuns:
		w.Who = WaitAgent
	}
	return append(out, w)
}

// activeRuns returns the active runs by tracker/task, and false when they are not known.
func (s *Server) activeRuns(ctx context.Context) (map[string][]runtimekit.RunRecord, bool) {
	if s.opts.Journal == nil {
		return nil, false
	}
	recs, err := s.opts.Journal.ListActiveRuns(ctx)
	if err != nil {
		return nil, false
	}
	out := map[string][]runtimekit.RunRecord{}
	for _, r := range recs {
		key := r.Tracker + "/" + r.TaskID
		out[key] = append(out[key], r)
	}
	return out, true
}

func personWaits(cw *core.CompiledWorkflow, st core.CompiledStage, f core.Facts) []Wait {
	comments := trackerkit.Comments(f.Task)
	var out []Wait
	m, text, open := openQuestion(comments)
	if open {
		w := Wait{Who: WaitPerson, How: HowComment, Node: m.Node, Question: text}
		if at, err := time.Parse(time.RFC3339, m.At); err == nil {
			w.Since = &at
		}
		out = append(out, w)
	}
	questions, _ := groupkit.Questions(cw, f.Task) // validation reports the error
	for _, q := range questions {
		at := q.AskedAt
		w := Wait{Who: WaitPerson, How: HowComment, Node: q.Node, Group: q.Group, Question: PlainText(q.Body), Since: &at}
		for _, a := range q.Answers {
			w.Replies = append(w.Replies, WaitReply{Text: a.Reply, Description: a.Description})
		}
		out = append(out, w)
	}
	if st.Kind != core.StageWaiting {
		return out
	}
	awaited, _ := groupkit.AwaitedBy(cw, st.WaitSource, f)
	for _, a := range awaited {
		w := Wait{Who: WaitPerson, How: HowComment, Group: a.Group, Condition: st.WaitSource, Since: sinceOf(f.Task)}
		if a.Review {
			w.How = HowReview
		} else {
			w.Question, w.Since = factoryAsked(f.Task, comments)
		}
		out = append(out, w)
	}
	if !open && stageWaitsForReply(st) && !lastCommentIsHuman(comments) {
		w := Wait{Who: WaitPerson, How: HowComment}
		w.Question, w.Since = factoryAsked(f.Task, comments)
		out = append(out, w)
	}
	return out
}

func sinceOf(t core.TaskFacts) *time.Time {
	if t.StageSince.IsZero() {
		return nil
	}
	since := t.StageSince
	return &since
}

// factoryAsked returns the last comment of the factory, which is the question of a stage that waits for a
// reply, and when the wait for its answer began.
func factoryAsked(t core.TaskFacts, comments []trackerkit.Comment) (string, *time.Time) {
	var last trackerkit.Comment
	for _, c := range comments {
		if c.IsBot && c.Trusted && !c.CreatedAt.Before(last.CreatedAt) {
			last = c
		}
	}
	since := sinceOf(t)
	if !last.CreatedAt.IsZero() && (since == nil || last.CreatedAt.After(*since)) {
		since = &last.CreatedAt
	}
	return PlainText(last.Body), since
}

// needsReply reports whether a comment of a person ends one of the waits.
func needsReply(waits []Wait) bool {
	return slices.ContainsFunc(waits, func(w Wait) bool { return w.Who == WaitPerson && w.How == HowComment })
}

// asksForDecision reports whether a step waits for people, which stops the timeout of its stage.
func asksForDecision(waits []Wait) bool {
	return slices.ContainsFunc(waits, func(w Wait) bool { return len(w.Replies) > 0 })
}

// openQuestion returns the latest unanswered askkit question comment, if any.
func openQuestion(comments []trackerkit.Comment) (*askkit.AskMarker, string, bool) {
	m, ok := askkit.LatestAskMarker(comments)
	if !ok {
		return nil, "", false
	}
	var askedAt time.Time
	if m.At != "" {
		askedAt, _ = time.Parse(time.RFC3339, m.At)
	}
	if len(askkit.HumanRepliesAfter(comments, m.ID, askedAt)) > 0 {
		return nil, "", false
	}
	for i := len(comments) - 1; i >= 0; i-- {
		if cm, ok := askkit.ParseAskMarker(comments[i].Body); ok && cm.ID == m.ID {
			return &m, PlainText(comments[i].Body), true
		}
	}
	return &m, "", true
}

// stageWaitsForReply reports whether st is a waiting stage that a comment of any person ends.
func stageWaitsForReply(st core.CompiledStage) bool {
	w := strings.ToLower(st.WaitSource)
	return st.Kind == core.StageWaiting && (strings.Contains(w, "human_comment") || strings.Contains(w, "human_reply"))
}

func lastCommentIsHuman(comments []trackerkit.Comment) bool {
	if len(comments) == 0 {
		return false
	}
	sorted := slices.Clone(comments)
	slices.SortStableFunc(sorted, func(a, b trackerkit.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return !sorted[len(sorted)-1].IsBot
}
