package github

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// The factory has to hear an answer sent through it exactly like one written on the site.
func TestCommentAsPersonCountsAsAnAnswer(t *testing.T) {
	f, tr := newFake(t)
	ref := core.TaskRef{Tracker: "gh", ID: strconv.Itoa(f.add("T", "b", "stage:blocked").Number)}
	ctx := t.Context()
	if err := tr.postComment(ctx, ref.ID, "Which database? "+putMarker); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALICE_TOKEN", "alice-token")
	tr.cfg.ReplyTokenEnv = "ALICE_TOKEN"
	since := time.Now().Add(-24 * time.Hour)
	c, err := tr.CommentAsPerson(ctx, ref, "Postgres")
	if err != nil {
		t.Fatal(err)
	}
	if c.Author != "alice" || c.ID == "" || c.CreatedAt.IsZero() {
		t.Fatalf("comment %+v", c)
	}
	facts, err := tr.ReadTask(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	info := trackerkit.ReadTaskData(facts)
	if last := info.Comments[len(info.Comments)-1]; !info.LastHumanCommentAfterBot || last.IsBot || last.Author != "alice" || last.Body != "Postgres" {
		t.Fatalf("the factory does not hear it: %+v", info.Comments)
	}
	events, err := tr.Poll(ctx, nil, since)
	if err != nil {
		t.Fatal(err)
	}
	heard := false
	for _, e := range events {
		heard = heard || e.Kind == trackerkit.EventHumanComment && e.Data["comment_id"] == c.ID && e.Data["author"] == "alice"
	}
	if !heard {
		t.Fatalf("no event: %+v", events)
	}
	if f.auth == "Bearer alice-token" {
		t.Fatal("the factory itself must not work with the token of the person")
	}
}

func TestCommentAsPersonRefusesWhoIsNoPerson(t *testing.T) {
	f, tr := newFake(t)
	ref := core.TaskRef{Tracker: "gh", ID: strconv.Itoa(f.add("T", "b", "stage:blocked").Number)}
	for _, tc := range []struct{ token, body, want string }{
		{"", "yes", "no GitHub token of a person: export ALICE_TOKEN"},
		{"app-token", "yes", "only a person can answer"},
		{"alice-token", "yes <!-- factory:put -->", "marker of the factory"},
		{"alice-token", " ", "body is required"},
	} {
		t.Setenv("ALICE_TOKEN", tc.token)
		tr.cfg.ReplyTokenEnv = "ALICE_TOKEN"
		if _, err := tr.CommentAsPerson(t.Context(), ref, tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q %q: %v", tc.token, tc.body, err)
		}
	}
	if facts, err := tr.ReadTask(t.Context(), ref); err != nil || len(trackerkit.ReadTaskData(facts).Comments) != 0 {
		t.Fatalf("something was written: %v %+v", err, facts)
	}
}
