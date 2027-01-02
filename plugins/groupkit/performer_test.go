package groupkit_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const performers = `
name: f
surface: local
workflow: [%FILES%]
trackers: { t: { adapter: markdown, path: tasks } }
vcs: { code: { adapter: local-git, base_dir: repos } }
environments: { main: { tracker: t, vcs: code } }
agents:
  checker: { harness: claude }
  other: { harness: claude }
groups:
  approvers: { agents: [checker], people: { logins: [alice] } }
  owners: { people: { logins: [alice, bob] } }
  bosses: { people: { logins: [alice], question: "{people}, please look at {step}:\n{answers}" } }
  named: { agents: [checker], people: { state: owner } }
  robots: { agents: [checker] }
  crowd: { agents: [checker, other], people: { access: member } }
`

const approvalYAML = `
stages:
  final: [merged, rejected]
  waiting: { later: { wait: 'false' } }
  working: { approval: { node: approval, timeout: 20m } }
nodes:
  approval:
    agent: GROUP
    on: [stage.changed]
    when: task.stage == "approval"
    output: read-only
    outcomes:
      merge: { description: The change is safe., do: [{ comment.put: $run.summary }, { stage.set: merged }] }
      reject: { do: [{ stage.set: rejected }] }
      estimate: { do: [{ state.set: { key: hours, value: $run.hours } }, { stage.set: later }] }
`

func loadFiles(t *testing.T, files map[string]string) (*core.CompiledWorkflow, *core.Registry, error) {
	t.Helper()
	dir := t.TempDir()
	names := []string{}
	for name := range files {
		names = append(names, name)
	}
	files["factory.yaml"] = strings.Replace(performers, "%FILES%", strings.Join(names, ", "), 1)
	for name, body := range files {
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
		return nil, reg, err
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		return nil, reg, err
	}
	for _, err := range core.ValidateAgainstRegistry(cw, reg, "local") {
		return nil, reg, err
	}
	return cw, reg, nil
}

// board drives one task through an engine without a surface.
type board struct {
	*testing.T
	cw     *core.CompiledWorkflow
	eng    *core.Engine
	runs   *recorder
	events int
}

type recorder struct{ started, cancelled, keys []string }

func (r *recorder) StartRun(_ context.Context, eff core.Effect, _ core.Facts) error {
	r.started = append(r.started, eff.Args["node"].(string))
	r.keys = append(r.keys, eff.Key)
	return nil
}

func (r *recorder) CancelRun(_ context.Context, eff core.Effect, _ core.Facts) error {
	r.cancelled = append(r.cancelled, eff.Args["node"].(string))
	return nil
}

func newBoard(t *testing.T, stage string, files map[string]string) *board {
	t.Helper()
	cw, reg, err := loadFiles(t, files)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b := &board{T: t, cw: cw, eng: eng, runs: &recorder{}}
	dir := filepath.Join(cw.Definition.Dir, "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "1.md"), []byte("---\nid: \"1\"\ntitle: T\nstage: new\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.apply(core.EffectStageSet, map[string]any{"value": stage})
	return b
}

func (b *board) tracker() core.Tracker {
	tr, ok := b.eng.Tracker("t")
	if !ok {
		b.Fatal("no tracker")
	}
	return tr
}

func (b *board) apply(kind string, args map[string]any) {
	b.Helper()
	if err := b.tracker().Apply(b.Context(), core.Effect{Kind: kind, Target: core.Ref{Kind: "task", Tracker: "t", ID: "1"}, Args: args}); err != nil {
		b.Fatal(err)
	}
}

func (b *board) task() core.TaskFacts {
	b.Helper()
	tf, err := b.tracker().ReadTask(b.Context(), core.TaskRef{Tracker: "t", ID: "1"})
	if err != nil {
		b.Fatal(err)
	}
	return tf
}

func (b *board) comments() string {
	var all []string
	for _, c := range trackerkit.Comments(b.task()) {
		all = append(all, c.Author+": "+c.Body)
	}
	return strings.Join(all, "\n---\n")
}

func (b *board) send(kind string, run *core.RunFacts, data map[string]any) {
	b.Helper()
	b.events++
	if _, err := b.eng.ProcessEvent(b.Context(), core.Event{Key: kind + strings.Repeat("i", b.events), Kind: kind, Environment: "main", Data: data,
		Task: core.TaskRef{Tracker: "t", ID: "1"}}, run, core.ProcessOpts{Runs: b.runs}); err != nil {
		b.Fatal(err)
	}
}

// outcome reports an outcome of the agent.
func (b *board) outcome(node, outcome, summary string) {
	b.Helper()
	rep := core.OutcomeReport{Node: node, Outcome: outcome, LaunchStage: b.task().Stage, Data: map[string]any{"summary": summary}}
	d := core.OutcomeDelivery("main", core.TaskRef{Tracker: "t", ID: "1"}, rep, time.Now())
	b.send(d.Event.Kind, d.Run, d.Event.Data)
}

func (b *board) say(author, text string) {
	b.Helper()
	c, ok := b.tracker().(trackerkit.HumanCommenter)
	if !ok {
		b.Fatal("the tracker takes no comments of people")
	}
	if _, err := c.AddHumanComment(b.Context(), core.TaskRef{Tracker: "t", ID: "1"}, author, text); err != nil {
		b.Fatal(err)
	}
	b.send(trackerkit.EventHumanComment, nil, nil)
}

func (b *board) inStage(want string) {
	b.Helper()
	if got := b.task().Stage; got != want {
		b.Fatalf("stage %q, want %q; runs %+v; comments:\n%s", got, want, b.runs, b.comments())
	}
}

func approval(group string) map[string]string {
	return map[string]string{"workflow.yaml": strings.ReplaceAll(approvalYAML, "GROUP", group)}
}

func TestAgentDecidesAndPeopleAreNotAsked(t *testing.T) {
	b := newBoard(t, "approval", approval("approvers"))
	b.send(core.EventStageChanged, nil, nil)
	if len(b.runs.started) != 1 {
		t.Fatalf("started %v", b.runs.started)
	}
	b.outcome("approval", "merge", "fine")
	b.inStage("merged")
	if strings.Contains(b.comments(), "please decide") {
		t.Fatal(b.comments())
	}
}

func TestAgentHandsOverToPeople(t *testing.T) {
	b := newBoard(t, "approval", approval("approvers"))
	b.outcome("approval", "hand-over", "It touches billing.")
	b.inStage("approval")
	if got := b.comments(); got != "factory: It touches billing." {
		t.Fatalf("the agent asks in its own words, got:\n%s", got)
	}
	rules := b.cw.Definition.Workflow.Nodes["approval"].Outcomes["hand-over"].Description
	if !strings.Contains(rules, "@alice.") || !strings.Contains(rules, ": `merge`, `reject`. ") {
		t.Fatalf("the agent does not know whom to ask or what they can answer: %s", rules)
	}
	// Neither another event nor the timeout of the stage starts the agent again.
	b.send(core.EventStageChanged, nil, nil)
	facts, err := b.eng.ReadFacts(t.Context(), "main", core.TaskRef{Tracker: "t", ID: "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if effs, _ := core.ReconcileDecide(b.cw, facts, "main", time.Now().Add(48*time.Hour)); len(effs) != 0 || len(b.runs.started) != 0 {
		t.Fatalf("effects %+v, started %v", effs, b.runs.started)
	}
	b.say("mallory", "merge")
	b.say("alice", "merge conflicts are not solved yet")
	b.inStage("approval")
	b.say("alice", "/Merge\n\nI checked the invoices.")
	b.inStage("merged")
	if !strings.Contains(b.comments(), "factory: Decided by alice: merge.\n\nI checked the invoices.") {
		t.Fatalf("the reason is lost:\n%s", b.comments())
	}
}

func TestPersonAnswersBeforeTheAgent(t *testing.T) {
	b := newBoard(t, "approval", approval("approvers"))
	b.send(core.EventStageChanged, nil, nil)
	b.say("alice", "reject")
	b.inStage("rejected")
	if len(b.runs.cancelled) != 1 {
		t.Fatalf("the agent goes on: %+v", b.runs)
	}
	// On the next visit the old answer does not count.
	b.apply(core.EffectStageSet, map[string]any{"value": "approval"})
	b.send(core.EventScheduleTick, nil, nil)
	b.inStage("approval")
}

func TestGroupWithoutAgentAsksAtOnce(t *testing.T) {
	b := newBoard(t, "approval", approval("owners"))
	b.send(core.EventStageChanged, nil, nil)
	b.send(core.EventScheduleTick, nil, nil)
	if n := strings.Count(b.comments(), "@alice, @bob: please decide on “approval”."); n != 1 || len(b.runs.started) != 0 {
		t.Fatalf("asked %d times, started %v:\n%s", n, b.runs.started, b.comments())
	}
	b.say("bob", "merge.")
	b.inStage("merged")
}

func TestGroupWithoutPeopleIsItsAgent(t *testing.T) {
	cw, _, err := loadFiles(t, approval("robots"))
	if err != nil {
		t.Fatal(err)
	}
	if n := cw.Definition.Workflow.Nodes["approval"]; n.Agent != "checker" || len(n.Outcomes) != 3 {
		t.Fatalf("node %+v", n)
	}
}

// A stage that somebody wrote by hand has no time, so only what follows the question is an answer.
func TestAnswerInAStageWithoutATime(t *testing.T) {
	b := newBoard(t, "new", approval("owners"))
	path := filepath.Join(b.cw.Definition.Dir, "tasks", "1.md")
	if err := os.WriteFile(path, []byte("---\nid: \"1\"\ntitle: T\nstage: approval\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if since := b.task().StageSince; !since.IsZero() {
		t.Skipf("the tracker knows the time: %v", since)
	}
	b.say("alice", "reject")
	b.inStage("approval")
	b.say("alice", "merge")
	b.inStage("merged")
}

// Where no agent asks, the factory can word the question.
func TestQuestionOfTheFactory(t *testing.T) {
	b := newBoard(t, "approval", approval("bosses"))
	b.send(core.EventStageChanged, nil, nil)
	if got := b.comments(); got != "factory: @alice, please look at approval:\n- **merge**: The change is safe.\n- **reject**" {
		t.Fatalf("got\n%s", got)
	}
}

// An answer whose outcome leaves the task where it is counts once, and the next one can finish the step.
func TestAnswerThatLeavesTheStepCountsOnce(t *testing.T) {
	files := approval("owners")
	files["workflow.yaml"] += "      later: { do: [{ comment.put: noted }] }\n"
	b := newBoard(t, "approval", files)
	b.say("alice", "later")
	for range 3 {
		b.send(core.EventScheduleTick, nil, nil)
	}
	if n := strings.Count(b.comments(), "factory: noted"); n != 1 || !strings.Contains(b.comments(), "Noted from alice: later.") {
		t.Fatalf("applied %d times:\n%s", n, b.comments())
	}
	b.say("bob", "merge")
	b.inStage("merged")
}

// Of two steps that wait in parallel, an answer finishes the one that it names.
func TestAnswerToOneOfTwoParallelSteps(t *testing.T) {
	bpmn := strings.NewReplacer(`<flowNodeRef>sign</flowNodeRef>`, `<flowNodeRef>sign</flowNodeRef><flowNodeRef>tell</flowNodeRef>`, `<sendTask id="tell"/>`, `<userTask id="tell"/>`).Replace(laneBPMN)
	b := newBoard(t, "both", map[string]string{"p.bpmn": bpmn, "workflow.yaml": "{}\n"})
	b.send(core.EventStageChanged, nil, nil)
	b.say("bob", "done")
	b.say("bob", "done sign")
	b.inStage("both")
	if labels := strings.Join(trackerkit.Labels(b.task()), " "); !strings.Contains(labels, "sign") || strings.Contains(labels, "tell") {
		t.Fatalf("labels %s", labels)
	}
	if !strings.Contains(b.comments(), "- **done tell**") || strings.Contains(b.comments(), "Noted from") {
		t.Fatal(b.comments())
	}
	b.say("alice", "done tell")
	b.send(core.EventScheduleTick, nil, nil)
	b.inStage("merged")
}

// What a person decides is not the review of the agent that the step has.
func TestAnswerOfAPersonIsNoReviewOfTheAgent(t *testing.T) {
	cw, _, err := loadFiles(t, approval("approvers"))
	if err != nil {
		t.Fatal(err)
	}
	spec := cw.EffectSpecs[vcs.EffectReviewPut]
	for person, want := range map[string]string{"": "approval", "alice": ""} {
		ev := core.Event{Kind: core.EventRunFinished, Data: map[string]any{"node": "approval"}}
		if person != "" {
			ev.Data[vcs.DataPerson] = person
		}
		if got := spec.ResolveTarget(core.Ref{}, core.Facts{}, ev).Attr("node"); got != want {
			t.Errorf("person %q: node %q, want %q", person, got, want)
		}
	}
}

func TestGroupThatCannotPerformAStep(t *testing.T) {
	edit := func(old, text string) map[string]string {
		return map[string]string{"workflow.yaml": strings.Replace(approval("approvers")["workflow.yaml"], old, text, 1)}
	}
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"two agents":           {approval("crowd"), "only one agent of a group can start a step"},
		"reads the event":      {edit(`task.stage == "approval"`, `event.stage == "approval"`), "its `when` reads the event"},
		"no stage":             {edit("{ approval: { node: approval, timeout: 20m } }\n", "{}\n"), ""},
		"moves on a hand-over": {edit("      reject:", "      hand-over: { do: [{ stage.set: later }] }\n      reject:"), "remove stage.set from the outcome hand-over"},
		"no usable outcome": {edit(approvalYAML[strings.Index(approvalYAML, "      merge:"):strings.Index(approvalYAML, "      estimate:")], ""),
			"every outcome needs more than a summary"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := loadFiles(t, tc.files)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

const laneBPMN = `<definitions xmlns="http://www.omg.org/spec/BPMN/20100524/MODEL"><process id="p">
<laneSet><lane name="approvers"><flowNodeRef>approve</flowNodeRef></lane><lane name="owners"><flowNodeRef>sign</flowNodeRef></lane></laneSet>
<startEvent id="s"/><userTask id="approve" name="Approve"/><exclusiveGateway id="g" default="no"/><parallelGateway id="both"/>
<userTask id="sign" name="Sign"/><sendTask id="tell"/><parallelGateway id="join"/><endEvent id="merged"/><endEvent id="rejected"/>
<boundaryEvent id="late" attachedToRef="approve"><timerEventDefinition><timeDuration>P5D</timeDuration></timerEventDefinition></boundaryEvent>
<sequenceFlow id="f1" sourceRef="s" targetRef="approve"/><sequenceFlow id="f2" sourceRef="approve" targetRef="g"/>
<sequenceFlow id="yes" sourceRef="g" targetRef="both"><conditionExpression>outcome == "approve"</conditionExpression></sequenceFlow>
<sequenceFlow id="no" sourceRef="g" targetRef="rejected"/><sequenceFlow id="f3" sourceRef="late" targetRef="rejected"/>
<sequenceFlow id="f4" sourceRef="both" targetRef="sign"/><sequenceFlow id="f5" sourceRef="both" targetRef="tell"/>
<sequenceFlow id="f6" sourceRef="sign" targetRef="join"/><sequenceFlow id="f7" sourceRef="tell" targetRef="join"/><sequenceFlow id="f8" sourceRef="join" targetRef="merged"/>
</process></definitions>`

func TestLaneOfAGroup(t *testing.T) {
	files := func() map[string]string {
		return map[string]string{"p.bpmn": laneBPMN, "workflow.yaml": `
nodes: { approve: { outcomes: { hand-over: { do: [{ label.set: asked }] } } } }
rules: [{ id: tell, do: [{ label.set: told }] }]
`}
	}
	b := newBoard(t, "approve", files())
	b.send(core.EventStageChanged, nil, nil)
	if len(b.runs.started) != 1 {
		t.Fatalf("the agent of the lane did not start: %+v", b.runs)
	}
	b.outcome("approve", "hand-over", "Too big for me.")
	b.inStage("approve")
	if !trackerkit.HasLabel(b.task(), "asked") {
		t.Fatal("the effect of the hand-over in workflow.yaml is lost")
	}
	// The event on the step still works while people think.
	facts, err := b.eng.ReadFacts(t.Context(), "main", core.TaskRef{Tracker: "t", ID: "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	effs, _ := core.ReconcileDecide(b.cw, facts, "main", time.Now().Add(6*24*time.Hour))
	if len(effs) == 0 || effs[len(effs)-1].Args["value"] != "rejected" {
		t.Fatalf("the timer on the step: %+v", effs)
	}
	b.say("alice", "approve")
	b.inStage("both") // a parallel gateway: people sign, and something is sent
	b.send(core.EventScheduleTick, nil, nil)
	if !strings.Contains(b.comments(), "@alice, @bob: please decide on “sign”.") {
		t.Fatal(b.comments())
	}
	b.say("bob", "done")
	b.send(core.EventScheduleTick, nil, nil)
	b.inStage("merged")
	if labels := trackerkit.Labels(b.task()); strings.Contains(strings.Join(labels, " "), "done:") {
		t.Fatalf("labels %v", labels)
	}
}
