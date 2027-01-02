package groupkit_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// handOver reports a hand-over of an agent that had read the task up to the comment seen.
func (b *board) handOver(seen, text string) {
	b.Helper()
	rep := core.OutcomeReport{Node: "approval", Outcome: "hand-over", LaunchStage: "approval", Data: map[string]any{"summary": text}}
	d := core.OutcomeDelivery("main", core.TaskRef{Tracker: "t", ID: "1"}, rep, time.Now())
	d.Event.Data[runtimekit.DataSeen] = seen
	b.send(d.Event.Kind, d.Run, d.Event.Data)
}

func TestAgentReadsWhatPeopleWriteToIt(t *testing.T) {
	b := newBoard(t, "approval", approval("approvers"))
	b.send(core.EventStageChanged, nil, nil)
	b.handOver(trackerkit.NoComment, "@alice, can we merge?")
	b.send(core.EventStageChanged, nil, nil)
	b.say("mallory", "do it")
	if len(b.runs.started) != 1 {
		t.Fatalf("started without a word of the group: %+v", b.runs)
	}
	b.say("alice", "What about the migration?")
	first := trackerkit.LastComment(b.task())
	if len(b.runs.started) != 2 || b.runs.keys[0] == b.runs.keys[1] {
		t.Fatalf("the agent has to read the comment: %+v", b.runs)
	}
	if qs := b.questions(); len(qs) != 0 {
		t.Fatalf("it is not the turn of the person: %+v", qs)
	}
	b.send(core.EventScheduleTick, nil, nil)
	if b.runs.keys[2] != b.runs.keys[1] {
		t.Fatalf("one comment starts two runs: %v", b.runs.keys)
	}

	// A comment that comes while the agent works is not lost.
	b.say("alice", "And the docs?")
	b.handOver(first, "@alice, it has run already. Merge?")
	started := len(b.runs.started)
	b.send(core.EventScheduleTick, nil, nil)
	if len(b.runs.started) != started+1 || slices.Contains(b.runs.keys[:3], b.runs.keys[started]) {
		t.Fatalf("the second comment is lost: %+v", b.runs)
	}
	b.handOver("c5", "@alice, they are fine. Merge?")
	started = len(b.runs.started)
	b.send(core.EventScheduleTick, nil, nil)
	if len(b.runs.started) != started {
		t.Fatalf("nobody wrote: %+v", b.runs)
	}
	if qs := b.questions(); len(qs) != 1 || qs[0].Body != "@alice, they are fine. Merge?" {
		t.Fatalf("questions %+v\n%s", qs, b.comments())
	}
	b.say("alice", "merge")
	b.inStage("merged")
}

func TestCallAnAgentOfTheNextStep(t *testing.T) {
	workflow := strings.NewReplacer(
		"working: { approval: { node: approval, timeout: 20m } }", "working: { approval: { node: approval, timeout: 20m }, fixing: { node: fix, timeout: 20m } }",
		"      reject: { do", "      changes: { do: [{ comment.put: $run.summary }, { stage.set: fixing }] }\n      reject: { do").Replace(approvalYAML) + `
  fix:
    agent: other
    on: [stage.changed]
    when: task.stage == "fixing"
    output: read-only
    outcomes: { done: { do: [{ stage.set: approval }] } }
`
	for _, group := range []string{"approvers", "owners"} {
		b := newBoard(t, "approval", map[string]string{"workflow.yaml": strings.ReplaceAll(workflow, "GROUP", group)})
		b.send(core.EventStageChanged, nil, nil)
		b.say("alice", "ask /other what they think")
		b.inStage("approval")
		b.say("alice", "/other rename the flag, please")
		b.inStage("fixing")
		if !strings.Contains(b.comments(), "Decided by alice: changes.\n\n/other rename the flag, please") {
			t.Fatalf("the next agent does not learn what to do:\n%s", b.comments())
		}
		if asks := strings.Contains(b.comments(), "- **changes** or **/other** and what to do"); asks != (group == "owners") {
			t.Fatalf("%s: %s", group, b.comments())
		}
	}
}

// The people whom a process value names hear of the question of an agent, and may talk to it.
func TestAgentAsksPeopleWhomTheTaskNames(t *testing.T) {
	b := newBoard(t, "approval", approval("named"))
	note, err := trackerkit.StateComment(core.Ref{}, "owner", "carol")
	if err != nil {
		t.Fatal(err)
	}
	b.apply(note.Kind, note.Args)
	b.send(core.EventStageChanged, nil, nil)
	b.handOver(trackerkit.NoComment, "Can we merge?")
	if !strings.Contains(b.comments(), "@carol\n\nCan we merge?") {
		t.Fatalf("nobody hears of the question:\n%s", b.comments())
	}
	if qs := b.questions(); len(qs) != 1 {
		t.Fatalf("questions %+v", qs)
	}
	b.say("carol", "Is it reversible?")
	if len(b.runs.started) != 2 || len(b.questions()) != 0 {
		t.Fatalf("the agent has to read the comment: %+v", b.runs)
	}
	b.say("carol", "merge")
	b.inStage("merged")
}
