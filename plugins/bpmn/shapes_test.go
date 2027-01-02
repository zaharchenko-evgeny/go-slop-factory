package bpmn_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const twoAgents = `nodes: { a: { agent: bot }, b: { agent: bot } }`

const hour = `<timerEventDefinition><timeDuration>PT1H</timeDuration></timerEventDefinition>`

func active() core.Event { return core.Event{Kind: core.EventRunActive} }

// decideWith is decide on a task with more facts.
func decideWith(t *testing.T, cw *core.CompiledWorkflow, stage string, change func(*core.Facts), ev core.Event) []core.Effect {
	t.Helper()
	ev.Environment, ev.At = "main", time.Now()
	facts := core.Facts{Task: core.TaskFacts{Tracker: "t", ID: "1", Title: "Fix login", Stage: stage, StageSince: time.Now()}, Namespaces: map[string]any{"state": map[string]any{}, "subtasks": map[string]any{}}}
	trackerkit.SetTaskData(&facts.Task, trackerkit.TaskInfo{})
	change(&facts)
	effs, _ := core.Decide(cw, facts, ev)
	return effs
}

func kinds(effs []core.Effect) []string {
	var out []string
	for _, e := range effs {
		v := e.Args["value"]
		if _, isMap := v.(map[string]any); isMap || e.Kind == "state.set" {
			v = e.Args["key"]
		}
		if e.Args["step"] != nil {
			v = e.Args["step"]
		}
		out = append(out, e.Kind+" "+trackerkit.Str(v))
	}
	return out
}

func subtasks(step string, of int, stages ...string) func(*core.Facts) {
	return func(f *core.Facts) {
		items, refs, open := []any{}, []any{}, []any{}
		for i, s := range stages {
			ref := fmt.Sprintf("#%d", i+2)
			items, refs = append(items, map[string]any{"task": ref, "stage": s}), append(refs, ref)
			if s == "open" {
				open = append(open, ref)
			}
		}
		f.Namespaces["subtasks"] = map[string]any{step: map[string]any{"items": items, "tasks": refs, "open": open, "of": of, "results": []any{}}}
	}
}

// A sub-process is a part of the same task: its end leads on, and its events watch every stage inside.
func TestSubProcess(t *testing.T) {
	cw := compile(t, twoAgents, ends, `<subProcess id="sub"><startEvent id="s2"/><task id="a"/><task id="b"/><endEvent id="e2"/><endEvent id="bad"><errorEventDefinition errorRef="err"/></endEvent><exclusiveGateway id="g"/>`,
		flow("1", "s2", "a"), flow("2", "a", "g"), flow("3", "g", "b", `outcome == "done"`), flow("4", "g", "bad", `outcome == "rejected"`), flow("5", "b", "e2"), `</subProcess>
<boundaryEvent id="stuck" attachedToRef="sub"><errorEventDefinition errorRef="err"/></boundaryEvent><boundaryEvent id="late" attachedToRef="sub">`+hour+`</boundaryEvent>`,
		flow("6", "s", "sub"), flow("7", "sub", "done"), flow("8", "stuck", "no"), flow("9", "late", "no"))
	want(t, "inside", decide(cw, "a", 0, nil, finished("a", "done")), "stage.set b")
	want(t, "the end leads on", decide(cw, "b", 0, nil, finished("b", "done")), "stage.set done")
	want(t, "an error end goes to the event", decide(cw, "a", 0, nil, finished("a", "rejected")), "stage.set no")
	want(t, "a step reports the error", decide(cw, "b", 0, nil, finished("b", "blocked")), "stage.set no")
	if cw.Stages["e2"].Kind == core.StageFinal {
		t.Error("the end of a sub-process is no end of the task")
	}
	visits := func(minutes ...int) func(*core.Facts) {
		return func(f *core.Facts) {
			var h []trackerkit.StageTransition
			for i, m := range minutes {
				h = append(h, trackerkit.StageTransition{Stage: []string{"a", "b"}[i], At: time.Now().Add(-time.Duration(m) * time.Minute)})
			}
			trackerkit.SetTaskData(&f.Task, trackerkit.TaskInfo{History: h})
		}
	}
	want(t, "the time runs since the first stage inside", kinds(decideWith(t, cw, "b", visits(61, 5), active())), "run.cancel ", "stage.set no")
	want(t, "the time is not up", kinds(decideWith(t, cw, "b", visits(59, 5), active())))
}

func TestEventsInterruptAnAgent(t *testing.T) {
	cw := compile(t, twoAgents, ends, `<task id="a"/><boundaryEvent id="late" attachedToRef="a">`+hour+`</boundaryEvent><boundaryEvent id="mail" attachedToRef="a"><messageEventDefinition messageRef="m"/></boundaryEvent>
<boundaryEvent id="nudge" attachedToRef="a" cancelActivity="false"><conditionalEventDefinition><condition>hasLabel("slow")</condition></conditionalEventDefinition></boundaryEvent><endEvent id="told"/>`,
		flow("1", "s", "a"), flow("2", "a", "done"), flow("3", "late", "no"), flow("4", "mail", "done"), flow("5", "nudge", "told"))
	want(t, "message", decide(cw, "a", 0, []string{"message:mail"}, active()), "label.unset message:mail", "run.cancel", "label.unset done:nudge", "stage.set done")
	want(t, "only the first event counts", decide(cw, "a", 2*time.Hour, []string{"message:mail"}, active()), "run.cancel", "label.unset done:nudge", "stage.set no")
	want(t, "no interruption", decide(cw, "a", 0, []string{"slow"}, active()), "label.set done:nudge")
	want(t, "once", decide(cw, "a", 0, []string{"slow", "done:nudge"}, active()))
}

func TestEventBasedGatewayTakesTheFirstEvent(t *testing.T) {
	cw := compile(t, ``, ends, `<eventBasedGateway id="answer"/><receiveTask id="mail" messageRef="m"/><intermediateCatchEvent id="stop"><signalEventDefinition signalRef="sig"/></intermediateCatchEvent><intermediateCatchEvent id="late">`+hour+`</intermediateCatchEvent>`,
		flow("1", "s", "answer"), flow("2", "answer", "mail"), flow("3", "answer", "stop"), flow("4", "answer", "late"), flow("5", "mail", "done"), flow("6", "stop", "no"), flow("7", "late", "no"))
	want(t, "nothing yet", decide(cw, "answer", 0, nil, changed()))
	want(t, "both came", decide(cw, "answer", 2*time.Hour, []string{"message:mail", "signal:stop"}, changed()), "label.unset message:mail", "label.unset signal:stop", "stage.set done")
	want(t, "time is up", decide(cw, "answer", 2*time.Hour, nil, changed()), "label.unset signal:stop", "stage.set no")
}

func TestInclusiveGateway(t *testing.T) {
	cw := compile(t, twoAgents, `<startEvent id="s"/><endEvent id="done"/><inclusiveGateway id="checks" default="2"/><task id="a"/><task id="b"/><inclusiveGateway id="join"/>`,
		flow("1", "s", "checks"), flow("2", "checks", "a"), flow("3", "checks", "b", `hasLabel("ui")`), flow("4", "checks", "join", `hasLabel("docs")`), flow("5", "a", "join"), flow("6", "b", "join"), flow("7", "join", "done"))
	want(t, "two are true", decide(cw, "checks-choice", 0, []string{"ui", "docs"}, changed()), "label.set branch:b", "label.set branch:4", "stage.set checks")
	want(t, "default", decide(cw, "checks-choice", 0, nil, changed()), "label.set branch:a", "stage.set checks")
	want(t, "only the chosen branch runs", decide(cw, "checks", 0, []string{"branch:b"}, changed()), "run.start b")
	want(t, "the chosen ones are done", decide(cw, "checks", 0, []string{"branch:b", "done:b"}, changed()),
		"label.unset done:a", "label.unset branch:a", "label.unset done:b", "label.unset branch:b", "label.unset branch:4", "stage.set done")
}

func TestBranchesHoldMoreThanAgents(t *testing.T) {
	cw := compile(t, `
nodes: { a: { agent: bot }, b: { agent: bot } }
stages: { waiting: { ok: { wait: 'hasLabel("ok")' } } }
rules: [{ id: tell, do: [{ comment.put: hi }] }]`, `<startEvent id="s"/><endEvent id="done"/><parallelGateway id="fork"/><task id="a"/><userTask id="ok"/><sendTask id="tell"/><subProcess id="sub"><startEvent id="s2"/><task id="b"/><endEvent id="ready"/>`,
		flow("9", "s2", "b"), flow("10", "b", "ready"), `</subProcess>`,
		flow("1", "s", "fork"), flow("2", "fork", "a"), flow("3", "fork", "ok"), flow("4", "ok", "tell"), flow("5", "fork", "sub"), flow("6", "a", "done"), flow("7", "tell", "done"), flow("8", "sub", "done"))
	none := func(*core.Facts) {}
	want(t, "fork", kinds(decideWith(t, cw, "fork", none, changed())), "subtask.start sub", "run.start ")
	want(t, "a person while an agent runs", decide(cw, "fork", 0, []string{"ok", "done:a", "done:sub"}, changed()), "comment.put hi", "label.set done:ok")
	want(t, "the sub-process is done", kinds(decideWith(t, cw, "fork", func(f *core.Facts) {
		subtasks("sub", 1, "ready")(f)
		trackerkit.SetTaskData(&f.Task, trackerkit.TaskInfo{Labels: []string{"done:a"}})
	}, changed())), "state.set sub", "label.set done:sub")
	want(t, "join", decide(cw, "fork", 0, []string{"done:a", "done:ok", "done:sub"}, changed()), "label.unset done:a", "label.unset done:ok", "label.unset done:sub", "stage.set done")
}

func TestCallActivity(t *testing.T) {
	cw := compile(t, `
nodes: { a: { agent: bot }, b: { agent: bot } }
rules: [{ id: build, do: [{ subtask.start: { title: Build it, labels: [x] } }] }]`, ends, `<callActivity id="build" name="Build" calledElement="q"/><boundaryEvent id="broke" attachedToRef="build"><errorEventDefinition/></boundaryEvent><task id="a"/>`,
		flow("1", "s", "build"), flow("2", "build", "a"), flow("3", "broke", "no"), flow("4", "a", "done"), `</process><process id="q"><startEvent id="qs"/><task id="b"/><exclusiveGateway id="g"/><endEvent id="built"/><endEvent id="broken"><errorEventDefinition errorRef="err"/></endEvent>`,
		flow("5", "qs", "b"), flow("6", "b", "g"), flow("7", "g", "built", `outcome == "done"`), flow("8", "g", "broken", `outcome == "failed"`))
	none := func(*core.Facts) {}
	effs := decideWith(t, cw, "build", none, changed())
	want(t, "open", kinds(effs), "subtask.start build")
	if a := effs[0].Args; a["stage"] != "b" || a["title"] != "Build it" || a["since"] == "" {
		t.Errorf("arguments %v", a)
	}
	want(t, "the subtask goes on", kinds(decideWith(t, cw, "build", subtasks("build", 1, "open"), changed())))
	want(t, "done", kinds(decideWith(t, cw, "build", subtasks("build", 1, "built"), changed())), "state.set build", "process.log Build", "stage.set a")
	want(t, "error", kinds(decideWith(t, cw, "build", subtasks("build", 1, "broken"), changed())), "subtask.cancel build", "process.log Build", "stage.set no")
	want(t, "a cancelled subtask stops its agent", decide(cw, "cancelled", 0, nil, active()), "run.cancel")
}

func TestManyInstances(t *testing.T) {
	wf := `
nodes: { a: { agent: bot } }
rules: [{ id: a, do: [{ subtask.start: { each: $state.parts } }] }]`
	many := func(attrs, inside string) *core.CompiledWorkflow {
		return compile(t, wf, `<startEvent id="s"/><endEvent id="done"/><task id="a" name="Write"><multiInstanceLoopCharacteristics `+attrs+`>`+inside+`</multiInstanceLoopCharacteristics></task>`, flow("1", "s", "a"), flow("2", "a", "done"))
	}
	cw := many("", "")
	parts := func(f *core.Facts) { f.Namespaces["state"] = map[string]any{"parts": []any{"x", "y"}} }
	effs := decideWith(t, cw, "a", parts, changed())
	want(t, "open", kinds(effs), "subtask.start a")
	if a := effs[0].Args; a["stage"] != "a-item" || len(a["each"].([]any)) != 2 || a["sequential"] != nil {
		t.Errorf("arguments %v", a)
	}
	want(t, "an item", decide(cw, "a-item", 0, nil, changed()), "run.start a")
	want(t, "an item is done", decide(cw, "a-item", 0, nil, finished("a", "done")), "process.log", "stage.set a-done")
	want(t, "one is open", kinds(decideWith(t, cw, "a", subtasks("a", 2, "a-done", "open"), changed())))
	want(t, "all are done", kinds(decideWith(t, cw, "a", subtasks("a", 2, "a-done", "a-done"), changed())), "state.set a", "process.log Write", "stage.set done")
	want(t, "an empty list", kinds(decideWith(t, cw, "a", subtasks("a", 0), changed())), "state.set a", "process.log Write", "stage.set done")
	one := many(`isSequential="true"`, "")
	want(t, "the next one", kinds(decideWith(t, one, "a", subtasks("a", 2, "a-done"), changed())), "subtask.start a")
	enough := many("", `<completionCondition>subtasks.a.items.exists(i, i.stage == "a-done")</completionCondition>`)
	want(t, "enough", kinds(decideWith(t, enough, "a", subtasks("a", 3, "a-done", "open"), changed())), "subtask.cancel a", "state.set a", "process.log Write", "stage.set done")
}

func TestSignals(t *testing.T) {
	cw := compile(t, `
nodes: { a: { agent: bot }, c: { agent: boss } }
rules: [{ id: woken, do: [{ task.create: { title: Clean up } }] }]`, `<startEvent id="s"/><task id="a"/><endEvent id="stop"><signalEventDefinition signalRef="sig"/></endEvent>`, flow("1", "s", "a"), flow("2", "a", "stop"),
		`</process><process id="q"><startEvent id="qs"/><intermediateCatchEvent id="hold"><signalEventDefinition signalRef="sig"/></intermediateCatchEvent><endEvent id="over"/>`, flow("4", "qs", "hold"), flow("5", "hold", "over"),
		`</process><process id="r"><startEvent id="woken"><signalEventDefinition signalRef="sig"/></startEvent><userTask id="c"/><endEvent id="cleaned"/>`, flow("6", "woken", "c"), flow("7", "c", "cleaned"))
	effs := decideWith(t, cw, "a", func(*core.Facts) {}, finished("a", "done"))
	want(t, "throw", kinds(effs), "signal.send ", "task.create ", "stage.set stop")
	if stages := trackerkit.StrList(effs[0].Args["stages"]); len(stages) != 1 || stages[0] != "hold" {
		t.Errorf("stages %v", stages)
	}
	want(t, "catch", decide(cw, "hold", 0, []string{"signal:stop"}, changed()), "label.unset signal:stop", "stage.set over")
}

func TestEscalationAndEventSubProcess(t *testing.T) {
	cw := compile(t, `
nodes: { a: { agent: bot }, b: { agent: bot } }
rules: [{ id: tell, do: [{ comment.put: hi }] }]`, `<startEvent id="s"/><endEvent id="done"/>`, `<subProcess id="sub"><startEvent id="s2"/><task id="a"/><intermediateThrowEvent id="up"><escalationEventDefinition escalationRef="esc"/></intermediateThrowEvent><endEvent id="e2"/>`,
		flow("1", "s2", "a"), flow("2", "a", "up"), flow("3", "up", "e2"), `</subProcess><boundaryEvent id="asked" attachedToRef="sub" cancelActivity="false"><escalationEventDefinition escalationRef="esc"/></boundaryEvent><sendTask id="tell"/><endEvent id="told"/>
<subProcess id="stop" triggeredByEvent="true"><startEvent id="s3"><messageEventDefinition messageRef="m"/></startEvent><task id="b"/><endEvent id="stopped"/>`, flow("4", "s3", "b"), flow("5", "b", "stopped"), `</subProcess>`,
		flow("6", "s", "sub"), flow("7", "sub", "done"), flow("8", "asked", "tell"), flow("9", "tell", "told"))
	want(t, "an escalation does not stop the process", decide(cw, "a", 0, nil, finished("a", "done")), "comment.put hi", "stage.set done")
	want(t, "a message starts the event sub-process", decide(cw, "a", 0, []string{"message:mail"}, active()), "label.unset message:mail", "run.cancel", "stage.set b")
	want(t, "it does not stop itself", decide(cw, "b", 0, []string{"message:mail"}, active()))
	want(t, "its end is the end", decide(cw, "b", 0, nil, finished("b", "done")), "stage.set stopped")
}

func TestLinksAndLoops(t *testing.T) {
	cw := compile(t, twoAgents+"\nsettings: { limits: { agent_runs_per_ticket: 9 } }", `<startEvent id="s"/><endEvent id="done"/><task id="a"><standardLoopCharacteristics><loopCondition>hasLabel("again")</loopCondition></standardLoopCharacteristics></task><task id="b"/>
<intermediateThrowEvent id="out"><linkEventDefinition name="L"/></intermediateThrowEvent><intermediateCatchEvent id="in"><linkEventDefinition name="L"/></intermediateCatchEvent>`,
		flow("1", "s", "a"), flow("2", "a", "out"), flow("3", "in", "b"), flow("4", "b", "done"))
	want(t, "test", decide(cw, "a", 0, nil, finished("a", "done")), "stage.set a-repeat")
	want(t, "again", decide(cw, "a-repeat", 0, []string{"again"}, changed()), "stage.set a")
	want(t, "the link leads on", decide(cw, "a-repeat", 0, nil, changed()), "stage.set b")
}

func TestCompensationUndoesInReverseOrder(t *testing.T) {
	task := func(id string) string {
		return `<task id="` + id + `"/><boundaryEvent id="c-` + id + `" attachedToRef="` + id + `"><compensateEventDefinition/></boundaryEvent><task id="no-` + id + `" isForCompensation="true"/><association id="as-` + id + `" sourceRef="c-` + id + `" targetRef="no-` + id + `"/>`
	}
	cw := compile(t, `nodes: { a: { agent: bot }, b: { agent: bot }, no-a: { agent: bot }, no-b: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/>`, task("a"), task("b"),
		`<endEvent id="undone"><compensateEventDefinition/></endEvent><exclusiveGateway id="g"/>`,
		flow("1", "s", "a"), flow("2", "a", "b"), flow("3", "b", "g"), flow("4", "g", "done", `outcome == "done"`), flow("5", "g", "undone", `outcome == "rejected"`))
	want(t, "a is done", decide(cw, "a", 0, nil, finished("a", "done")), "label.set undo:a", "stage.set b")
	want(t, "compensate", decide(cw, "b", 0, nil, finished("b", "rejected")), "label.set undo:b", "stage.set undo-b")
	want(t, "the last one first", decide(cw, "undo-b", 0, []string{"undo:a", "undo:b"}, changed()), "stage.set no-b")
	want(t, "then the one before", decide(cw, "no-b", 0, []string{"undo:a", "undo:b"}, finished("no-b", "done")), "label.unset undo:b", "stage.set undo-a")
	want(t, "nothing to undo", decide(cw, "undo-a", 0, nil, changed()), "stage.set undone")
}

// The agent of an ad-hoc sub-process picks the next step out of those in the diagram.
func TestAgentChoosesTheNextStep(t *testing.T) {
	def, err := load(t, `
settings: { limits: { agent_runs_per_ticket: 20 } }
nodes: { lead: { agent: bot }, a: { agent: bot }, b: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><adHocSubProcess id="lead"><task id="a" name="Write the code"><documentation>When it is clear what to do.</documentation></task><task id="b"/><completionCondition>hasLabel("tests-pass")</completionCondition></adHocSubProcess>`,
		flow("1", "s", "lead"), flow("2", "lead", "done"))
	if err != nil {
		t.Fatal(err)
	}
	if got := def.Workflow.Nodes["lead"].Outcomes["a"].Description; got != "Write the code. When it is clear what to do." {
		t.Errorf("the agent reads %q", got)
	}
	cw := compileDef(t, def)
	want(t, "it picks a step", decide(cw, "lead", 0, nil, finished("lead", "a")), "stage.set a")
	want(t, "a step leads back", decide(cw, "a", 0, nil, finished("a", "done")), "process.log", "stage.set lead")
	want(t, "a step that is not there", decide(cw, "lead", 0, nil, finished("lead", "deploy")))
	want(t, "it has to be enough", decide(cw, "lead-check", 0, nil, changed()), "stage.set lead")
	want(t, "enough", decide(cw, "lead-check", 0, []string{"tests-pass"}, changed()), "stage.set done")
}
