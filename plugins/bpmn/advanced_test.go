package bpmn_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func timer(tag, text string) string {
	return `<timerEventDefinition><` + tag + `>` + text + `</` + tag + `></timerEventDefinition>`
}

// with puts the task into its stage some time ago, with labels and process values that the rules read both
// as state.<key> and from the comments of the task.
func with(t *testing.T, age time.Duration, labels []string, values map[string]any) func(*core.Facts) {
	return func(f *core.Facts) {
		f.Task.StageSince = time.Now().Add(-age)
		info := trackerkit.TaskInfo{Labels: labels}
		for k, v := range values {
			if m, ok := v.(map[string]any); ok && m["started"] == "now" {
				m["started"] = core.StageSinceText(f.Task)
			}
			note, err := trackerkit.StateComment(core.Ref{}, k, v)
			if err != nil {
				t.Fatal(err)
			}
			info.Comments = append(info.Comments, trackerkit.Comment{Slot: trackerkit.Str(note.Args["slot"]), Body: trackerkit.Str(note.Args["body"]), Trusted: true})
		}
		f.Namespaces["state"] = values
		trackerkit.SetTaskData(&f.Task, info)
	}
}

func TestTimersTakeDatesAndData(t *testing.T) {
	hold := func(def string) *core.CompiledWorkflow {
		return compile(t, ``, `<startEvent id="s"/><intermediateCatchEvent id="hold">`+def+`</intermediateCatchEvent><endEvent id="done"/>`, flow("1", "s", "hold"), flow("2", "hold", "done"))
	}
	now := time.Now().UTC()
	for _, c := range []struct {
		name, def string
		values    map[string]any
		fires     bool
	}{
		{"past", timer("timeDate", "2020-01-31"), nil, true},
		{"future", timer("timeDate", "2999-01-31T10:00:00Z"), nil, false},
		{"from data, past", timer("timeDate", "state.due"), map[string]any{"due": now.Add(-time.Hour).Format(time.RFC3339)}, true},
		{"from data, future", timer("timeDate", "state.due"), map[string]any{"due": now.Add(time.Hour).Format(time.RFC3339)}, false},
		{"duration from data", timer("timeDuration", "state.patience"), map[string]any{"patience": "PT90M"}, true},
		{"longer duration from data", timer("timeDuration", "state.patience"), map[string]any{"patience": "P1D"}, false},
		{"first round of a cycle", timer("timeCycle", "R/PT1H"), nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := kinds(decideWith(t, hold(c.def), "hold", with(t, 2*time.Hour, nil, c.values), changed()))
			if fired := len(got) == 1 && got[0] == "stage.set done"; fired != c.fires {
				t.Errorf("decided %q, want it to fire: %v", got, c.fires)
			}
		})
	}
}

func TestTimerRepeats(t *testing.T) {
	cw := compile(t, twoAgents+`
rules: [{ id: remind, do: [{ comment.put: please }] }]`, `<startEvent id="s"/><endEvent id="done"/><task id="a"/><boundaryEvent id="nag" attachedToRef="a" cancelActivity="false">`+timer("timeCycle", "R3/PT1H")+`</boundaryEvent><sendTask id="remind"/><endEvent id="told"/>`,
		flow("1", "s", "a"), flow("2", "a", "done"), flow("3", "nag", "remind"), flow("4", "remind", "told"))
	round := func(n int) map[string]any {
		return map[string]any{"fired_nag": map[string]any{"started": "now", "round": n}}
	}
	at := func(age time.Duration, values map[string]any) []string {
		return kinds(decideWith(t, cw, "a", with(t, age, nil, values), active()))
	}
	want(t, "too early", at(50*time.Minute, nil))
	want(t, "first", at(70*time.Minute, nil), "comment.put please", "event.fired ")
	want(t, "once for each hour", at(70*time.Minute, round(1)))
	want(t, "second", at(130*time.Minute, round(1)), "comment.put please", "event.fired ")
	want(t, "no more than three", at(50*time.Hour, round(3)))
	want(t, "a count of an earlier visit does not hold", at(70*time.Minute, map[string]any{"fired_nag": map[string]any{"started": "2020-01-01T00:00:00Z", "round": 3}}), "comment.put please", "event.fired ")
}

func TestTimerStartTakesAnISOCycle(t *testing.T) {
	for cycle, want := range map[string]string{"R/PT15M": "interval: */15 * *", "R/PT6H": "interval: 0 */6 *", "R/P1D": "interval: 0 0 */1", "0 9 * * 1-5": "0 9 * * 1-5"} {
		def, err := load(t, `nodes: { a: { agent: bot } }`, `<startEvent id="s">`+timer("timeCycle", cycle)+`</startEvent><task id="a"/><endEvent id="done"/>`, flow("1", "s", "a"), flow("2", "a", "done"))
		if err != nil {
			t.Fatal(err)
		}
		if got := def.Workflow.Nodes["a"].Config["schedule"]; got != want {
			t.Errorf("%s: schedule %q, want %q", cycle, got, want)
		}
	}
}

func TestEventWithSeveralDefinitions(t *testing.T) {
	both := `<messageEventDefinition messageRef="m"/><signalEventDefinition signalRef="sig"/>`
	hold := func(attrs string) *core.CompiledWorkflow {
		return compile(t, ``, `<startEvent id="s"/><intermediateCatchEvent id="hold" `+attrs+`>`+both+`</intermediateCatchEvent><endEvent id="done"/>`, flow("1", "s", "hold"), flow("2", "hold", "done"))
	}
	done := []string{"label.unset message:mail", "label.unset signal:stop", "stage.set done"}
	want(t, "any of them", decide(hold(""), "hold", 0, []string{"signal:stop"}, changed()), done...)
	want(t, "one is not enough", decide(hold(`parallelMultiple="true"`), "hold", 0, []string{"signal:stop"}, changed()))
	want(t, "all of them", decide(hold(`parallelMultiple="true"`), "hold", 0, []string{"signal:stop", "message:mail"}, changed()), done...)
}

// What follows an event that does not interrupt goes its own way as a subtask, through the same process.
func TestEventThatDoesNotInterruptStartsSteps(t *testing.T) {
	cw := compile(t, twoAgents+`
rules: [{ id: late, do: [{ subtask.start: { labels: [urgent] } }] }]`, `<startEvent id="s"/><endEvent id="done"/><task id="a"/><task id="b"/><endEvent id="asked"/>
<boundaryEvent id="late" name="Too late" attachedToRef="a" cancelActivity="false">`+hour+`</boundaryEvent><boundaryEvent id="mail" attachedToRef="a" cancelActivity="false"><messageEventDefinition messageRef="m"/></boundaryEvent>`,
		flow("1", "s", "a"), flow("2", "a", "done"), flow("3", "late", "b"), flow("4", "mail", "b"), flow("5", "b", "asked"))
	effs := decideWith(t, cw, "a", with(t, 2*time.Hour, nil, nil), active())
	want(t, "the timer opens a task", kinds(effs), "subtask.start late", "process.log Too late", "label.set done:late")
	if a := effs[0].Args; a["stage"] != "b" || a["title"] != "Too late" || len(trackerkit.StrList(a["labels"])) != 1 {
		t.Errorf("arguments %v", a)
	}
	effs = decideWith(t, cw, "a", with(t, 0, []string{"message:mail"}, map[string]any{"fired_mail": map[string]any{"started": "now", "round": 1}}), active())
	want(t, "every message opens one", kinds(effs), "subtask.start mail", "label.unset message:mail", "event.fired ")
	if trackerkit.Str(effs[0].Args["round"]) != "1" {
		t.Errorf("the second message has the round %v", effs[0].Args["round"])
	}
	want(t, "the new task goes on by itself", decide(cw, "b", 0, nil, finished("b", "done")), "stage.set asked")
}

func TestEventSubProcessThatDoesNotInterrupt(t *testing.T) {
	cw := compile(t, twoAgents, `<startEvent id="s"/><endEvent id="done"/><task id="a"/><subProcess id="update" triggeredByEvent="true"><startEvent id="asked" isInterrupting="false"><messageEventDefinition messageRef="m"/></startEvent><task id="b"/><endEvent id="told"/>`,
		flow("1", "asked", "b"), flow("2", "b", "told"), `</subProcess>`, flow("3", "s", "a"), flow("4", "a", "done"))
	want(t, "it runs beside", kinds(decideWith(t, cw, "a", with(t, 0, []string{"message:mail"}, nil), active())), "subtask.start asked", "label.unset message:mail", "event.fired ")
	want(t, "its end is an end", decide(cw, "b", 0, nil, finished("b", "done")), "stage.set told")
}

func TestComplexGatewayTakesSomeBranches(t *testing.T) {
	cw := compile(t, `nodes: { a: { agent: bot }, b: { agent: bot }, c: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><parallelGateway id="fork"/><task id="a"/><task id="b"/><task id="c"/><complexGateway id="enough"><activationCondition>activationCount >= 2</activationCondition></complexGateway>`,
		flow("1", "s", "fork"), flow("2", "fork", "a"), flow("3", "fork", "b"), flow("4", "fork", "c"), flow("5", "a", "enough"), flow("6", "b", "enough"), flow("7", "c", "enough"), flow("8", "enough", "done"))
	if got := decide(cw, "fork", 0, []string{"done:b"}, changed()); strings.Contains(strings.Join(got, " "), "stage.set") {
		t.Errorf("one branch: %q", got)
	}
	got := decide(cw, "fork", 0, []string{"done:a", "done:c"}, active())
	want(t, "two branches are enough, the third one stops", got, "run.cancel", "label.unset done:a", "label.unset done:b", "label.unset done:c", "stage.set done")
}

// A branch with a gateway or an event inside becomes a sub-process, and so a task of its own.
func TestBranchWithAChoice(t *testing.T) {
	cw := compile(t, `nodes: { a: { agent: bot }, b: { agent: bot }, c: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><parallelGateway id="fork"/><task id="a"/><task id="b"/><task id="c"/><exclusiveGateway id="ok"/><exclusiveGateway id="merge"/><parallelGateway id="join"/><boundaryEvent id="late" attachedToRef="b">`+hour+`</boundaryEvent>`,
		flow("1", "s", "fork"), flow("2", "fork", "a"), flow("3", "fork", "c"), flow("4", "a", "ok"), flow("5", "ok", "b", `outcome == "failed"`), flow("6", "ok", "merge", `outcome == "done"`), flow("7", "b", "merge"), flow("8", "late", "merge"), flow("9", "merge", "join"), flow("10", "c", "join"), flow("11", "join", "done"))
	effs := decideWith(t, cw, "fork", func(*core.Facts) {}, changed())
	want(t, "fork", kinds(effs), "subtask.start fork_a", "run.start ")
	want(t, "the choice in the subtask", decide(cw, "a", 0, nil, finished("a", "failed")), "stage.set b")
	want(t, "its event", decide(cw, "b", 2*time.Hour, nil, active()), "run.cancel", "stage.set fork-a-done")
	want(t, "its end", decide(cw, "a", 0, nil, finished("a", "done")), "stage.set fork-a-done")
	want(t, "join", decide(cw, "fork", 0, []string{"done:fork-a", "done:c"}, changed()), "label.unset done:fork-a", "label.unset done:c", "stage.set done")
}

func TestNestedParallelGateways(t *testing.T) {
	cw := compile(t, `nodes: { a: { agent: bot }, b: { agent: bot }, c: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><parallelGateway id="outer"/><parallelGateway id="inner"/><task id="a"/><task id="b"/><task id="c"/><parallelGateway id="join1"/><parallelGateway id="join2"/>`,
		flow("1", "s", "outer"), flow("2", "outer", "c"), flow("3", "outer", "inner"), flow("4", "inner", "a"), flow("5", "inner", "b"), flow("6", "a", "join1"), flow("7", "b", "join1"), flow("8", "join1", "join2"), flow("9", "c", "join2"), flow("10", "join2", "done"))
	want(t, "the inner one is a subtask", kinds(decideWith(t, cw, "outer", func(*core.Facts) {}, changed())), "subtask.start outer_inner", "run.start ")
	want(t, "which starts both", decide(cw, "inner", 0, nil, changed()), "run.start a", "run.start b")
	want(t, "and joins them", decide(cw, "inner", 0, []string{"done:a", "done:b"}, changed()), "label.unset done:a", "label.unset done:b", "stage.set outer-inner-done")
}

func TestFlowsOutOfATask(t *testing.T) {
	cw := compile(t, `nodes: { a: { agent: bot }, b: { agent: bot }, c: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><task id="a"/><task id="b"/><task id="c"/>`,
		flow("1", "s", "a"), flow("2", "a", "b"), flow("3", "a", "c"), flow("4", "b", "done"), flow("5", "c", "done"))
	want(t, "all of them", decide(cw, "a", 0, nil, finished("a", "done")), "stage.set a-split")
	want(t, "side by side", decide(cw, "a-split", 0, nil, changed()), "run.start b", "run.start c")
	cw = compile(t, twoAgents, `<startEvent id="s"/><endEvent id="done"/><task id="a" default="2"/><task id="b"/>`, flow("1", "s", "a"), flow("2", "a", "done"), flow("3", "a", "b", `outcome == "more"`), flow("4", "b", "done"))
	want(t, "an outcome", decide(cw, "a", 0, nil, finished("a", "more")), "stage.set b")
	want(t, "the default", decide(cw, "a", 0, nil, finished("a", "done")), "stage.set done")
}

func TestLoopMaximum(t *testing.T) {
	cw := compile(t, twoAgents, `<startEvent id="s"/><endEvent id="done"/><task id="a"><standardLoopCharacteristics loopMaximum="2"/></task>`, flow("1", "s", "a"), flow("2", "a", "done"))
	history := func(stages ...string) func(*core.Facts) {
		return func(f *core.Facts) {
			var h []trackerkit.StageTransition
			for _, s := range stages {
				h = append(h, trackerkit.StageTransition{Stage: s, At: time.Now()})
			}
			trackerkit.SetTaskData(&f.Task, trackerkit.TaskInfo{History: h})
		}
	}
	want(t, "once more", kinds(decideWith(t, cw, "a-repeat", history("a", "a-repeat"), changed())), "stage.set a")
	want(t, "enough", kinds(decideWith(t, cw, "a-repeat", history("a", "a-repeat", "a", "a-repeat"), changed())), "stage.set done")
	want(t, "a new visit counts from the start", kinds(decideWith(t, cw, "a-repeat", history("a", "a-repeat", "a", "a-repeat", "review", "a", "a-repeat"), changed())), "stage.set a")
	want(t, "without a history", kinds(decideWith(t, cw, "a-repeat", func(f *core.Facts) { f.Task.StageAttempts = 2 }, changed())), "stage.set done")
}

func TestCancelledTransaction(t *testing.T) {
	cw := compile(t, `nodes: { a: { agent: bot }, b: { agent: bot }, no-a: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><endEvent id="refunded"/><transaction id="order"><startEvent id="os"/><task id="a"/><boundaryEvent id="undo" attachedToRef="a"><compensateEventDefinition/></boundaryEvent><task id="no-a" isForCompensation="true"/><association id="as" sourceRef="undo" targetRef="no-a"/><task id="b"/><exclusiveGateway id="g"/><endEvent id="oe"/><endEvent id="stop"><cancelEventDefinition/></endEvent>`,
		flow("1", "os", "a"), flow("2", "a", "b"), flow("3", "b", "g"), flow("4", "g", "oe", `outcome == "done"`), flow("5", "g", "stop", `outcome == "rejected"`),
		`</transaction><boundaryEvent id="cancelled-order" attachedToRef="order"><cancelEventDefinition/></boundaryEvent>`, flow("6", "s", "order"), flow("7", "order", "done"), flow("8", "cancelled-order", "refunded"))
	want(t, "it ends well", decide(cw, "b", 0, nil, finished("b", "done")), "stage.set done")
	want(t, "cancel", decide(cw, "b", 0, nil, finished("b", "rejected")), "stage.set undo-a")
	want(t, "compensate", decide(cw, "undo-a", 0, []string{"undo:a"}, changed()), "stage.set no-a")
	want(t, "then leave", decide(cw, "no-a", 0, []string{"undo:a"}, finished("no-a", "done")), "label.unset undo:a", "stage.set refunded")
}

func TestPerformers(t *testing.T) {
	owner := func(who string) string {
		return `<potentialOwner><resourceAssignmentExpression><formalExpression>` + who + `</formalExpression></resourceAssignmentExpression></potentialOwner>`
	}
	def, err := load(t, ``, `<startEvent id="s"/><endEvent id="done"/><userTask id="a">`+owner("user(alice, bob)")+`</userTask><userTask id="b">`+owner("user(state.owner)")+`</userTask><userTask id="c" z:assignee="carol" xmlns:z="http://camunda.org/schema/1.0/bpmn"/><task id="d">`+owner("bot")+`</task>`,
		flow("1", "s", "a"), flow("2", "a", "b"), flow("3", "b", "c"), flow("4", "c", "d"), flow("5", "d", "done"))
	if err != nil {
		t.Fatal(err)
	}
	for node, agent := range map[string]string{"a": "user-alice-bob", "b": "people-of-owner", "c": "user-carol", "d": "bot"} {
		if got := def.Workflow.Nodes[node].Agent; got != agent {
			t.Errorf("%s: agent %q, want %q", node, got, agent)
		}
	}
	if groups := def.Factory.Config["groups"].(map[string]any); len(groups) != 3 {
		t.Errorf("groups %v", groups)
	}
}

func TestBusinessRuleTaskDecides(t *testing.T) {
	def, err := load(t, `nodes: { a: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><endEvent id="no"/><task id="a"/><businessRuleTask id="approval-level" c:decisionRef="approval" xmlns:c="http://camunda.org/schema/1.0/bpmn"/><exclusiveGateway id="g" default="5"/>`,
		flow("1", "s", "a"), flow("2", "a", "approval-level"), flow("3", "approval-level", "g"), flow("4", "g", "no", `state.approval_level == "board"`), flow("5", "g", "done"))
	if err != nil {
		t.Fatal(err)
	}
	do := def.Workflow.Nodes["a"].Outcomes["done"].Do
	args, _ := do[0]["decision.make"].(map[string]any)
	if len(do) != 2 || args["decision"] != "approval" || args["key"] != "approval_level" || do[1]["stage.set"] != "g" {
		t.Errorf("effects %v", do)
	}
}

func TestBashScript(t *testing.T) {
	def, err := load(t, `nodes: { a: { agent: sh } }`, `<startEvent id="s"/><endEvent id="done"/><scriptTask id="a" scriptFormat="bash"><script>[[ x == x ]]</script></scriptTask>`, flow("1", "s", "a"), flow("2", "a", "done"))
	if err != nil {
		t.Fatal(err)
	}
	if cmd := trackerkit.Str(def.Workflow.Nodes["a"].Settings["command"]); !strings.Contains(cmd, `bash -e -c "$(cat <<'`) {
		t.Errorf("command %q", cmd)
	}
}

func TestInstancesOfAListInTheDiagram(t *testing.T) {
	for name, marker := range map[string]string{
		"standard": `<multiInstanceLoopCharacteristics><loopDataInputRef>parts</loopDataInputRef></multiInstanceLoopCharacteristics>`,
		"Camunda":  `<multiInstanceLoopCharacteristics c:collection="state.parts" xmlns:c="http://camunda.org/schema/1.0/bpmn"/>`,
	} {
		cw := compile(t, twoAgents, `<startEvent id="s"/><endEvent id="done"/><task id="a">`+marker+`</task>`, flow("1", "s", "a"), flow("2", "a", "done"))
		effs := decideWith(t, cw, "a", with(t, 0, nil, map[string]any{"parts": []any{"api", "ui"}}), changed())
		if len(effs) != 1 || len(trackerkit.StrList(effs[0].Args["each"])) != 2 {
			t.Errorf("%s: %+v", name, effs)
		}
	}
}
