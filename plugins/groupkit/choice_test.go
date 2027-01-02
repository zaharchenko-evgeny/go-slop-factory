package groupkit_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
)

// An answer in free words finishes the step by its mark, and readers and agents see only the words.
func TestAnswerInFreeWords(t *testing.T) {
	b := newBoard(t, "approval", approval("owners"))
	b.send(core.EventStageChanged, nil, nil)
	b.say("alice", "Looks good to me, please merge it.")
	b.inStage("approval")
	body, err := groupkit.WithChoice(b.cw, "Checked the invoices, go ahead.", "merge")
	if err != nil {
		t.Fatal(err)
	}
	if got := groupkit.WithoutChoice(body); got != "Checked the invoices, go ahead." {
		t.Fatalf("people read %q", got)
	}
	b.say("mallory", body)
	b.say("alice", "> "+strings.ReplaceAll(body, "\n", "\n> "))
	b.say("alice", body+"\n\nNo, wait.")
	b.inStage("approval")
	b.say("alice", body)
	b.inStage("merged")
	if !strings.Contains(b.comments(), "factory: Decided by alice: merge.\n\nChecked the invoices, go ahead.") {
		t.Fatalf("the reason is lost:\n%s", b.comments())
	}
	if _, err := groupkit.WithChoice(b.cw, "x", "ship"); err == nil || !strings.Contains(err.Error(), "possible: merge, reject") {
		t.Fatalf("an unknown answer: %v", err)
	}
}
