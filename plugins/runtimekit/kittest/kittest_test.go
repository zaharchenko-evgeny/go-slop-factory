package kittest

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/ask"
)

func TestOutcomeMatrix(t *testing.T) {
	f := New(t)
	cw, err := f.Validate()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		node, outcome string
		want          bool
	}{
		{"implement-small", "error", true},
		{"implement-small", "ask-human", true},
		{"implement-medium", "ask-human", true},
		{"implement-medium", "error", false},
		{"review", "error", false},
	} {
		err := core.ValidateOutcome(cw, tc.node, tc.outcome)
		if got := err == nil; got != tc.want {
			t.Errorf("ValidateOutcome(%q, %q) = %v, want accepted=%v", tc.node, tc.outcome, err, tc.want)
		}
	}
}

func TestRunsLeaveCheckoutsAndTmpDirClean(t *testing.T) {
	f := New(t)
	project, team := TakeSnapshot(t, f.Project), TakeSnapshot(t, f.TeamDir)

	f.Report("implement-small", "done-low", true)
	f.Report("review", "approve", false)
	if err := f.Run(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if diff := project.Diff(TakeSnapshot(t, f.Project)); len(diff) > 0 {
		t.Errorf("run changed the project checkout: %v", diff)
	}
	if diff := team.Diff(TakeSnapshot(t, f.TeamDir)); len(diff) > 0 {
		t.Errorf("run changed the team checkout: %v", diff)
	}
	if left := f.EmptyTmp(); len(left) > 0 {
		t.Errorf("agent left files in the fixture TMPDIR: %v", left)
	}
	// The intended edit happened in the run's workspace, not in the checkout.
	if log := f.EditLog("implement-small"); !strings.Contains(log, "M app.txt") || !strings.Contains(log, "agent edit") {
		t.Errorf("run workspace edit log = %q, want a modified app.txt", log)
	}
}

func TestSnapshotReportsAFactoryArtifactInTheProjectCheckout(t *testing.T) {
	f := New(t)
	before := TakeSnapshot(t, f.Project)
	artifact := filepath.Join(f.Project, ".factory", "journal.db")
	if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifact, []byte("state"), 0o644); err != nil {
		t.Fatal(err)
	}
	diff := before.Diff(TakeSnapshot(t, f.Project))
	if !slices.Contains(diff, "added: .factory/journal.db") {
		t.Fatalf("snapshot diff = %v, want the Factory artifact named", diff)
	}
}

func TestAskAndAskHumanReachDifferentStages(t *testing.T) {
	for _, tc := range []struct {
		outcome, stage, slot string
	}{
		{"ask", "blocked", "blocked"},
		{"ask-human", "needs-answers", "questions"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			f := New(t)
			f.Report("implement-small", tc.outcome, false)
			if err := f.Run(); err != nil {
				t.Fatal(err)
			}
			stage, _, comments := f.Tracker.State()
			if stage != tc.stage {
				t.Fatalf("stage = %q, want %q (comments %v)", stage, tc.stage, comments)
			}
			if _, ok := f.Tracker.Comment(tc.slot); !ok {
				t.Fatalf("no %q comment: %v", tc.slot, comments)
			}
			other := "questions"
			if tc.slot == other {
				other = "blocked"
			}
			if _, ok := f.Tracker.Comment(other); ok {
				t.Fatalf("outcome %q also wrote the %q slot", tc.outcome, other)
			}
		})
	}
}

func TestGuardedFixFallsBackWithoutTheLowRiskLabel(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		slot   string
	}{
		{nil, "fix-high"},
		{[]string{"risk:low"}, "fix-low"},
	} {
		t.Run(strings.Join(tc.labels, ",")+tc.slot, func(t *testing.T) {
			f := New(t)
			for _, l := range tc.labels {
				f.Tracker.AddLabel(l)
			}
			f.Tracker.SetStage("in-fix")
			f.Report("fix", "done-low", false)
			f.Report("review", "approve", false)
			if err := f.Run(); err != nil {
				t.Fatal(err)
			}
			_, _, comments := f.Tracker.State()
			if _, ok := f.Tracker.Comment(tc.slot); !ok {
				t.Fatalf("labels %v: want the %q comment, got %v", tc.labels, tc.slot, comments)
			}
		})
	}
}

func TestAskedQuestionReachesTheFakeChannel(t *testing.T) {
	f := New(t)
	if _, err := f.Surf.Submit(context.Background(), f.Def, core.Delivery{Event: core.Event{
		Key: "ask-1", Kind: ask.EventAskRequested, Environment: "main", Task: f.Tracker.Ref(),
		Data: map[string]any{
			"question":    "Which database?",
			"question_id": "q-1",
			"channels":    []string{f.Channel.Name()},
			"node":        "implement-small",
		},
	}}); err != nil {
		t.Fatalf("submit ask: %v", err)
	}
	sent := f.Channel.Sent()
	if len(sent) != 1 || !strings.Contains(sent[0].Body, "Which database?") {
		t.Fatalf("fake channel got %v, want the question", sent)
	}
}

// TestNoOfflineEvalPath keeps the fixture self-contained: it models those nodes from the ticket
// text and must never point at another repository's checkout.
func TestNoOfflineEvalPath(t *testing.T) {
	err := fs.WalkDir(os.DirFS("."), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, banned := range []string{"offline-eval", "offline_eval", "Offline Eval"} {
			if strings.Contains(string(raw), banned) && !strings.HasSuffix(path, "_test.go") {
				t.Errorf("%s names %q", path, banned)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
