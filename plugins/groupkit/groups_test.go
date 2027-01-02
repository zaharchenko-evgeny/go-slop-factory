package groupkit_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const factoryYAML = `
name: f
surface: local
trackers: { t: { adapter: markdown, path: tasks } }
vcs: { code: { adapter: local-git } }
environments: { main: { tracker: t, vcs: code } }
agents:
  checker: { harness: claude }
  other: { harness: claude }
  boss: { harness: human }
`

const groups = `
groups:
  approvers: { agents: [checker], people: { logins: [Alice] } }
  team: { people: { access: member } }
  public: { people: { access: anyone } }
  by-service: { people: { logins: { t: [tracker-name], code: [code-name] } } }
  bots: { agents: [checker] }
  owner: { people: { state: owner } }
`

func load(t *testing.T, groups, when string) (*core.CompiledWorkflow, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": factoryYAML + groups, "workflow.yaml": `
stages: { final: [done], waiting: { review: { wait: 'true' } } }
rules: [{ id: r, on: [stage.changed], when: '` + when + `', do: [{ stage.set: done }] }]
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
		return nil, err
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		return nil, err
	}
	return cw, errors.Join(core.ValidateAgainstRegistry(cw, reg, "local")...)
}

func TestConditions(t *testing.T) {
	since := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	person := func(login, verdict string) vcs.Review { return vcs.Review{Author: login, Verdict: verdict, Head: "h"} }
	agent := func(name, verdict string) vcs.Review {
		return vcs.Review{Author: "factory", IsBot: true, Agent: name, Verdict: verdict, Head: "h"}
	}
	outsider := person("eve", "approve")
	outsider.Outsider = true
	stale := person("alice", "approve")
	stale.Head = "old"
	comment := func(login string, at time.Duration) trackerkit.Comment {
		return trackerkit.Comment{Author: login, CreatedAt: since.Add(at)}
	}
	stranger := comment("eve", time.Minute)
	stranger.Outsider = true
	bot := comment("alice", time.Minute)
	bot.IsBot = true
	for name, tc := range map[string]struct {
		when     string
		reviews  []vcs.Review
		comments []trackerkit.Comment
		want     bool
	}{
		"listed person":                {`approvedBy("approvers")`, []vcs.Review{person("alice", "approve")}, nil, true},
		"person not in the group":      {`approvedBy("approvers")`, []vcs.Review{person("bob", "approve")}, nil, false},
		"agent of the group":           {`approvedBy("approvers")`, []vcs.Review{agent("checker", "approve")}, nil, true},
		"another agent":                {`approvedBy("approvers")`, []vcs.Review{agent("other", "approve")}, nil, false},
		"agent where a person decides": {`approvedByPerson("approvers")`, []vcs.Review{agent("checker", "approve")}, nil, false},
		"person who decides":           {`approvedByPerson("approvers")`, []vcs.Review{agent("checker", "approve"), person("alice", "approve")}, nil, true},
		"old commit":                   {`approvedBy("approvers")`, []vcs.Review{stale}, nil, false},
		"last verdict counts":          {`approvedBy("approvers")`, []vcs.Review{person("alice", "request_changes"), person("alice", "approve")}, nil, true},
		"another member objects":       {`approvedBy("approvers")`, []vcs.Review{person("alice", "approve"), agent("checker", "request_changes")}, nil, false},
		"someone else objects":         {`approvedBy("approvers")`, []vcs.Review{person("alice", "approve"), person("bob", "request_changes")}, nil, true},
		"member by access":             {`approvedBy("team")`, []vcs.Review{person("bob", "approve")}, nil, true},
		"outsider":                     {`approvedBy("team")`, []vcs.Review{outsider}, nil, false},
		"outsider where anyone may":    {`approvedBy("public")`, []vcs.Review{outsider}, nil, true},
		"login of the vcs":             {`approvedBy("by-service")`, []vcs.Review{person("code-name", "approve")}, nil, true},
		"login of the tracker":         {`approvedBy("by-service")`, []vcs.Review{person("tracker-name", "approve")}, nil, false},
		"no pull request":              {`approvedBy("approvers")`, nil, nil, false},
		"answer":                       {`answeredBy("approvers")`, nil, []trackerkit.Comment{comment("ALICE", time.Minute)}, true},
		"answer before the stage":      {`answeredBy("approvers")`, nil, []trackerkit.Comment{comment("alice", -time.Minute)}, false},
		"comment of the factory":       {`answeredBy("approvers")`, nil, []trackerkit.Comment{bot}, false},
		"answer of a stranger":         {`answeredBy("team")`, nil, []trackerkit.Comment{stranger}, false},
		"stranger where anyone may":    {`answeredBy("public")`, nil, []trackerkit.Comment{stranger}, true},
		"with other conditions":        {`!answeredBy("team") && approvedBy("team") && task.stage == "review"`, []vcs.Review{person("bob", "approve")}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			cw, err := load(t, groups, tc.when)
			if err != nil {
				t.Fatal(err)
			}
			facts := core.Facts{Task: core.TaskFacts{ID: "1", Tracker: "t", Stage: "review", StageSince: since}, Env: core.EnvFacts{Name: "main"}}
			trackerkit.SetTaskData(&facts.Task, trackerkit.TaskInfo{Comments: tc.comments})
			if tc.reviews != nil {
				vcs.SetPRFacts(&facts, &vcs.PRFacts{Number: 1, Head: "h", Reviews: tc.reviews})
			}
			effs, _ := core.Decide(cw, facts, core.Event{Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "1"}})
			if got := len(effs) == 1; got != tc.want {
				t.Fatalf("%s is %v: %+v", tc.when, got, effs)
			}
		})
	}
}

func TestValidateNamesTheMistake(t *testing.T) {
	for name, tc := range map[string]struct{ groups, when, want string }{
		"unknown group":        {groups, `approvedBy("nobody")`, `rule r: approvedBy names the unknown group "nobody"`},
		"no people":            {groups, `answeredBy("bots")`, `rule r: answeredBy needs people in the group "bots"`},
		"not a literal":        {groups, `approvedBy(task.stage)`, `approvedBy needs the name of a group`},
		"empty group":          {"groups: { g: {} }", `true`, `group "g": it has neither agents nor people`},
		"unknown agent":        {"groups: { g: { agents: [x] } }", `true`, `group "g": unknown agent "x"`},
		"person as agent":      {"groups: { g: { agents: [boss] } }", `true`, `agent "boss" is a person`},
		"question of an agent": {"groups: { g: { agents: [checker], people: { logins: [a], question: q } } }", `true`, `its agent asks`},
		"misspelled people":    {"groups: { g: { people: { login: [a] } } }", `true`, `people needs access, logins or state`},
		"unknown access":       {"groups: { g: { people: { access: write } } }", `true`, `people.access is "write"`},
		"unknown service":      {"groups: { g: { people: { logins: { x: [a] } } } }", `true`, `unknown tracker or vcs "x"`},
		"name of an agent":     {"groups: { checker: { people: { access: member } } }", `true`, `an agent has the same name`},
		"section of a shape":   {"groups: [a]", `true`, `factory.yaml groups`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := load(t, tc.groups, tc.when); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHeardDropsStrangersThatNoGroupTakes(t *testing.T) {
	comments := []trackerkit.Comment{{Author: "bob"}, {Author: "eve", Outsider: true}, {Author: "Alice", Outsider: true}}
	def := func(g string) core.Definition {
		cw, err := load(t, g, "true")
		if err != nil {
			t.Fatal(err)
		}
		return cw.Definition
	}
	for g, want := range map[string]int{"": 1, "groups: { g: { people: { logins: [alice] } } }": 2, groups: 3} {
		task := core.TaskFacts{Tracker: "t"}
		trackerkit.SetTaskData(&task, trackerkit.TaskInfo{Comments: comments})
		if got := groupkit.Heard(def(g), task); len(got) != want {
			t.Errorf("%q: heard %+v", g, got)
		}
	}
}

func TestPeopleOfAProcessValue(t *testing.T) {
	since := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		owner   any
		trusted bool
		want    bool
	}{
		"login":                     {"alice", true, true},
		"text with logins":          {"@bob, @Alice", true, true},
		"list":                      {[]any{"bob", "alice"}, true, true},
		"someone else":              {"bob", true, false},
		"nobody":                    {"", true, false},
		"a comment that anyone put": {"alice", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			cw, err := load(t, groups, `answeredBy("owner")`)
			if err != nil {
				t.Fatal(err)
			}
			note, err := trackerkit.StateComment(core.Ref{}, "owner", c.owner)
			if err != nil {
				t.Fatal(err)
			}
			facts := core.Facts{Task: core.TaskFacts{ID: "1", Tracker: "t", Stage: "review", StageSince: since}, Env: core.EnvFacts{Name: "main"}}
			trackerkit.SetTaskData(&facts.Task, trackerkit.TaskInfo{Comments: []trackerkit.Comment{
				{Slot: trackerkit.Str(note.Args["slot"]), Body: trackerkit.Str(note.Args["body"]), Trusted: c.trusted, IsBot: c.trusted},
				{Author: "alice", CreatedAt: since.Add(time.Minute)}}})
			effs, _ := core.Decide(cw, facts, core.Event{Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "1"}})
			if got := len(effs) == 1; got != c.want {
				t.Fatalf("%v: %+v", got, effs)
			}
		})
	}
}
