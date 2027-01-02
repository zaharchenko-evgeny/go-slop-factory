package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func waitWorkflow(t *testing.T) *core.CompiledWorkflow {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": `
name: f
surface: local
trackers: { t: { adapter: markdown, path: tasks } }
vcs: { code: { adapter: local-git, base_dir: repos } }
environments: { main: { tracker: t, vcs: code } }
agents:
  dev: { harness: claude }
  me: { harness: human }
groups:
  owners: { people: { logins: [alice] } }
`, "workflow.yaml": `
stages:
  final: [done]
  waiting:
    needs-answers: { wait: task.last_human_comment_after_bot }
    ci: { wait: 'pr != null && pr.ci == "green"' }
    merge: { wait: 'pr != null && (pr.merged || approvedByPerson("owners"))' }
  working:
    in-dev: { node: implement, timeout: 60m }
    by-hand: { node: paint, timeout: 60m }
    approval: { node: approve, timeout: 60m }
nodes:
  implement: { agent: dev, on: [stage.changed], when: task.stage == "in-dev", output: read-only, outcomes: { ok: { do: [{ stage.set: done }] } } }
  paint: { agent: me, output: read-only, outcomes: { ok: { do: [{ stage.set: done }] } } }
  approve: { agent: owners, on: [stage.changed], when: task.stage == "approval", output: read-only, outcomes: { merge: { description: Safe., do: [{ stage.set: done }] } } }
`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	def, err := plugins.LoadDefinition(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	return cw
}

func TestWaitsOf(t *testing.T) {
	cw := waitWorkflow(t)
	since := now.Add(-3 * time.Hour)
	bot := func(at time.Time, body string) trackerkit.Comment {
		return trackerkit.Comment{ID: "b", IsBot: true, Trusted: true, Body: body, CreatedAt: at}
	}
	person := func(at time.Time, body string) trackerkit.Comment {
		return trackerkit.Comment{ID: "p", Author: "alice", Body: body, CreatedAt: at}
	}
	facts := func(stage string, comments ...trackerkit.Comment) core.Facts {
		f := core.Facts{Env: core.EnvFacts{Name: "main"}, Namespaces: map[string]any{}}
		f.Task = core.TaskFacts{Tracker: "t", ID: "1", Stage: stage, StageSince: since, Data: map[string]any{"comments": comments}}
		return f
	}
	asked := bot(now, "<!-- factory:slot:x -->\n**approve** needs a person of the group owners: @alice\n\nIs it safe?\n\nTo answer, write a comment with one of these")
	asked.Slot = "people.approve." + core.StageSinceText(facts("approval").Task)
	ask := bot(now, askkit.FormatAskComment(askkit.AskMarker{ID: "a1", At: now.Format(time.RFC3339), Node: "implement"}, "Which DB engine?"))
	withPR := facts("merge")
	vcs.SetPRFacts(&withPR, &vcs.PRFacts{Head: "abc", CI: "green"})
	run := runtimekit.RunRecord{RunID: "r1", Node: "implement", StartedAt: now}

	for _, tc := range []struct {
		name  string
		facts core.Facts
		runs  []runtimekit.RunRecord
		blind bool // the surface keeps no runs
		want  string
		reply bool
	}{
		{name: "an agent works", facts: facts("in-dev"), runs: []runtimekit.RunRecord{run}, want: "agent node=implement run=r1"},
		{name: "no run yet", facts: facts("in-dev"), want: "factory node=implement"},
		{name: "runs are not known", facts: facts("in-dev"), blind: true, want: "agent node=implement"},
		{name: "the agent asked", facts: facts("in-dev", ask), runs: []runtimekit.RunRecord{run}, want: `person how=comment node=implement q="Which DB engine?"`, reply: true},
		{name: "and was answered", facts: facts("in-dev", ask, person(now.Add(time.Minute), "SQLite")), runs: []runtimekit.RunRecord{run}, want: "agent node=implement run=r1"},
		{name: "a step without an agent", facts: facts("by-hand"), want: "person how=work node=paint"},
		{name: "the group is not asked yet", facts: facts("approval"), want: "factory node=approve"},
		{name: "the group was asked", facts: facts("approval", asked), want: "person how=comment node=approve group=owners q=\"**approve** needs a person of the group owners: @alice\\n\\nIs it safe?\" replies=merge", reply: true},
		{name: "a question ended the run", facts: facts("needs-answers", bot(now, "Red or blue?")), want: `person how=comment q="Red or blue?"`, reply: true},
		{name: "answered, the factory goes on", facts: facts("needs-answers", bot(now, "Red?"), person(now.Add(time.Minute), "red")), want: "condition"},
		{name: "ci", facts: facts("ci"), want: "condition"},
		{name: "a review without a pull request", facts: facts("merge"), want: "condition"},
		{name: "a review", facts: withPR, want: "person how=review group=owners"},
		{name: "final", facts: facts("done"), want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waits := waitsOf(cw, tc.facts, tc.runs, !tc.blind)
			var got []string
			for _, w := range waits {
				s := w.Who
				for _, kv := range [][2]string{{"how", w.How}, {"node", w.Node}, {"group", w.Group}, {"run", w.RunID}} {
					if kv[1] != "" {
						s += " " + kv[0] + "=" + kv[1]
					}
				}
				if w.Question != "" {
					s += " q=" + strings.ReplaceAll("\""+w.Question+"\"", "\n", `\n`)
				}
				for _, r := range w.Replies {
					s += " replies=" + r.Text
				}
				if w.Since == nil {
					t.Errorf("no time in %+v", w)
				}
				if w.Who == WaitCondition && w.Condition == "" {
					t.Errorf("no condition in %+v", w)
				}
				got = append(got, s)
			}
			if g := strings.Join(got, "; "); g != tc.want {
				t.Errorf("waits\n got %s\nwant %s", g, tc.want)
			}
			c := card(tc.facts, "main", cw, now, waits)
			if c.NeedsReply != tc.reply {
				t.Errorf("needs_reply %v, want %v", c.NeedsReply, tc.reply)
			}
			if tc.name == "the group was asked" && c.Overdue {
				t.Error("a step that waits for people has no timeout")
			}
			if tc.name == "an agent works" && !c.Overdue {
				t.Error("the agent is over its timeout")
			}
		})
	}
}

// A second question in the same stage is a new wait.
func TestNewQuestionIsANewWait(t *testing.T) {
	cw := waitWorkflow(t)
	f := core.Facts{Task: core.TaskFacts{Stage: "needs-answers", StageSince: now}}
	wait := func(comments ...trackerkit.Comment) string {
		f.Task.Data = map[string]any{"comments": comments}
		waits := waitsOf(cw, f, nil, true)
		if len(waits) != 1 || waits[0].Who != WaitPerson {
			t.Fatalf("waits %+v", waits)
		}
		return waits[0].key()
	}
	first := trackerkit.Comment{IsBot: true, Trusted: true, Body: "Red?", CreatedAt: now.Add(time.Minute)}
	second := trackerkit.Comment{IsBot: true, Trusted: true, Body: "Dark red?", CreatedAt: now.Add(3 * time.Minute)}
	if wait(first) != wait(first) || wait(first) == wait(first, trackerkit.Comment{Body: "red", CreatedAt: now.Add(2 * time.Minute)}, second) {
		t.Fatal("the key does not tell the questions apart")
	}
}
