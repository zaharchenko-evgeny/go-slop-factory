package groupkit_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func (b *board) questions() []groupkit.Question {
	b.Helper()
	qs, err := groupkit.Questions(b.cw, b.task())
	if err != nil {
		b.Fatal(err)
	}
	return qs
}

func TestQuestionsAreOpenUntilAPersonOfTheGroupAnswers(t *testing.T) {
	files := approval("approvers")
	files["workflow.yaml"] += "      later: { do: [{ comment.put: noted }] }\n"
	b := newBoard(t, "approval", files)
	if qs := b.questions(); len(qs) != 0 {
		t.Fatalf("nobody was asked: %+v", qs)
	}
	b.outcome("approval", "hand-over", "It touches billing.")
	b.say("mallory", "merge")
	b.say("alice", "later") // leaves the step where it is
	qs := b.questions()
	if len(qs) != 1 || qs[0].Node != "approval" || qs[0].Group != "approvers" || qs[0].AskedAt.IsZero() {
		t.Fatalf("questions %+v", qs)
	}
	if !strings.Contains(qs[0].Body, "It touches billing.") || strings.Contains(qs[0].Body, "To answer") {
		t.Fatalf("body %q", qs[0].Body)
	}
	if a := qs[0].Answers; len(a) != 3 || a[1].Reply != "merge" || a[1].Description != "The change is safe." || a[2].Reply != "reject" {
		t.Fatalf("answers %+v", a)
	}
	b.say("alice", "merge")
	b.inStage("merged")
	if qs := b.questions(); len(qs) != 0 {
		t.Fatalf("still open: %+v", qs)
	}
}

func TestQuestionOfAParallelStepStaysOpen(t *testing.T) {
	bpmn := strings.NewReplacer(`<flowNodeRef>sign</flowNodeRef>`, `<flowNodeRef>sign</flowNodeRef><flowNodeRef>tell</flowNodeRef>`, `<sendTask id="tell"/>`, `<userTask id="tell"/>`).Replace(laneBPMN)
	b := newBoard(t, "both", map[string]string{"p.bpmn": bpmn, "workflow.yaml": "{}\n"})
	b.send(core.EventStageChanged, nil, nil)
	if qs := b.questions(); len(qs) != 2 {
		t.Fatalf("questions %+v", qs)
	}
	b.say("bob", "done sign")
	if qs := b.questions(); len(qs) != 1 || qs[0].Node != "tell" || qs[0].Answers[0].Reply != "done tell" {
		t.Fatalf("questions %+v", qs)
	}
}

func TestAwaitedBy(t *testing.T) {
	cw, _, err := loadFiles(t, approval("owners"))
	if err != nil {
		t.Fatal(err)
	}
	const cond = `pr != null && (pr.merged || approvedByPerson("owners") || approvedBy("robots")) && answeredBy("approvers")`
	pr := &vcs.PRFacts{Head: "abc"}
	with := func(pr *vcs.PRFacts) core.Facts {
		f := core.Facts{Env: core.EnvFacts{Name: "main"}, Namespaces: map[string]any{}}
		if pr != nil {
			vcs.SetPRFacts(&f, pr)
		}
		return f
	}
	names := func(f core.Facts) string {
		t.Helper()
		got, err := groupkit.AwaitedBy(cw, cond, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range got {
			if a.Review {
				a.Group += " by review"
			}
			out = append(out, a.Group)
		}
		return strings.Join(out, ", ")
	}
	if got := names(with(nil)); got != "approvers" {
		t.Errorf("without a pull request: %q", got)
	}
	if got := names(with(pr)); got != "owners by review, approvers" {
		t.Errorf("before the review: %q", got)
	}
	pr.Reviews = []vcs.Review{{Author: "alice", Head: "abc", Verdict: "approve"}}
	if got := names(with(pr)); got != "approvers" {
		t.Errorf("after the review: %q", got)
	}
}

func TestTakesAnswers(t *testing.T) {
	for group, want := range map[string]bool{"approvers": true, "owners": true, "robots": false} {
		cw, _, err := loadFiles(t, approval(group))
		if err != nil {
			t.Fatal(err)
		}
		if got := groupkit.TakesAnswers(cw, "approval"); got != want {
			t.Errorf("%s: %v", group, got)
		}
		if groupkit.TakesAnswers(cw, "later") {
			t.Errorf("%s: no step is in this stage", group)
		}
	}
}
