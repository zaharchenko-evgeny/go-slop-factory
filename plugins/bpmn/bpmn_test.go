package bpmn_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/bpmn"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

const factoryYAML = `
name: f
workflow: [workflow.yaml, p.bpmn]
trackers: { t: { adapter: markdown } }
environments: { main: { tracker: t } }
webhooks: { mail: {} }
agents:
  bot: { harness: claude }
  sh: { harness: shell }
  boss: { harness: human }
`

// flow is the XML of one sequence flow; an arg adds its condition.
func flow(id, from, to string, cond ...string) string {
	c := ""
	if len(cond) > 0 {
		c = "<conditionExpression><![CDATA[" + cond[0] + "]]></conditionExpression>"
	}
	return `<sequenceFlow id="` + id + `" sourceRef="` + from + `" targetRef="` + to + `">` + c + `</sequenceFlow>`
}

func load(t *testing.T, workflow string, process ...string) (core.Definition, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": factoryYAML, "workflow.yaml": workflow,
		"p.bpmn": `<definitions xmlns="http://www.omg.org/spec/BPMN/20100524/MODEL" xmlns:other="http://example.com">
<message id="m" name="mail"/><error id="err" errorCode="blocked"/><signal id="sig" name="stop"/><escalation id="esc" escalationCode="ask-boss"/><process id="p">` + strings.Join(process, "\n") + `</process></definitions>`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return core.LoadDefinition(dir, bpmn.Format{})
}

func compile(t *testing.T, workflow string, process ...string) *core.CompiledWorkflow {
	t.Helper()
	def, err := load(t, workflow, process...)
	if err != nil {
		t.Fatal(err)
	}
	return compileDef(t, def)
}

func compileDef(t *testing.T, def core.Definition) *core.CompiledWorkflow {
	t.Helper()
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), triggerkit.Plugin(), runtimekit.Plugin(), state.Plugin(), processkit.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	return cw
}

// decide returns the decided effects as "kind value", where value is the stage, label, node or title.
func decide(cw *core.CompiledWorkflow, stage string, age time.Duration, labels []string, ev core.Event) []string {
	now := time.Now()
	ev.Environment, ev.At = "main", now
	task := core.TaskFacts{Tracker: "t", ID: "1", Stage: stage, StageSince: now.Add(-age)}
	if stage == "" {
		task = core.TaskFacts{}
	}
	trackerkit.SetTaskData(&task, trackerkit.TaskInfo{Labels: labels})
	effs, _ := core.Decide(cw, core.Facts{Task: task}, ev)
	var out []string
	for _, e := range effs {
		v := e.Args["value"]
		for _, k := range []string{"node", "stage"} {
			if e.Args[k] != nil {
				v = e.Args[k]
			}
		}
		out = append(out, strings.TrimSpace(e.Kind+" "+trackerkit.Str(v)))
	}
	return out
}

func changed() core.Event { return core.Event{Kind: core.EventStageChanged} }

func finished(node, outcome string) core.Event {
	return core.Event{Kind: core.EventRunFinished, Data: map[string]any{"node": node, "outcome": outcome}}
}

func want(t *testing.T, what string, got []string, exp ...string) {
	t.Helper()
	if !slices.Equal(got, exp) {
		t.Errorf("%s: decided %q, want %q", what, got, exp)
	}
}

const ends = `<startEvent id="s"/><endEvent id="done"/><endEvent id="no"/>`

func TestOutcomesLeadTheTask(t *testing.T) {
	process := []string{ends, `<task id="a"><documentation>note</documentation></task><exclusiveGateway id="merge"/><exclusiveGateway id="g" default="else"/><task id="b"/>
<boundaryEvent id="stuck" attachedToRef="a"><errorEventDefinition errorRef="err"/></boundaryEvent><textAnnotation id="n"/>`,
		flow("1", "s", "a"), flow("2", "a", "merge"), flow("3", "merge", "g"), flow("4", "g", "no", `outcome == "rejected"`), flow("else", "g", "b"),
		flow("5", "stuck", "no"), flow("6", "b", "done")}
	cw := compile(t, `nodes: { a: { agent: bot, outcomes: { ok: { do: [{ label.set: seen }] } }, actions: { mark: { do: [{ label.set: half }] } } }, b: { agent: bot } }`, process...)
	want(t, "start", decide(cw, "a", 0, nil, changed()), "run.start a")
	want(t, "declared outcome takes the default flow", decide(cw, "a", 0, nil, finished("a", "ok")), "label.set seen", "stage.set b")
	want(t, "an action leaves the task in its step", decide(cw, "a", 0, nil, core.Event{Kind: core.EventRunAction, Data: map[string]any{"node": "a", "action": "mark"}}), "label.set half")
	want(t, "named outcome", decide(cw, "a", 0, nil, finished("a", "rejected")), "stage.set no")
	want(t, "error event", decide(cw, "a", 0, nil, finished("a", "blocked")), "stage.set no")
	want(t, "undeclared outcome", decide(cw, "a", 0, nil, finished("a", "done")))
	want(t, "no outcome declared means done", decide(cw, "b", 0, nil, finished("b", "done")), "stage.set done")
	if got := cw.Stages["done"].Kind; got != core.StageFinal {
		t.Errorf("end event is a %s stage", got)
	}
}

func TestGatewayTakesTheFirstTrueFlow(t *testing.T) {
	cw := compile(t, `nodes: { a: { agent: bot } }`, ends, `<task id="a"/><exclusiveGateway id="g" default="2"/>`,
		flow("1", "s", "g"), flow("2", "g", "a"), flow("3", "g", "no", `hasLabel("x")`), flow("4", "g", "done", `hasLabel("x") || hasLabel("y")`), flow("5", "a", "done"))
	want(t, "first", decide(cw, "g", 0, []string{"x"}, changed()), "stage.set no")
	want(t, "second", decide(cw, "g", 0, []string{"y"}, changed()), "stage.set done")
	want(t, "default", decide(cw, "g", 0, nil, changed()), "stage.set a")
}

func TestPersonAndTimers(t *testing.T) {
	wf := `
nodes: { sign: { agent: boss } }
stages: { waiting: { ask: { wait: 'hasLabel("ok")' } } }
rules: [{ id: remind, do: [{ label.set: late }] }]`
	cw := compile(t, wf, ends, `<userTask id="ask"/><boundaryEvent id="late" attachedToRef="ask"><timerEventDefinition><timeDuration>P1DT1H</timeDuration></timerEventDefinition></boundaryEvent>
<intermediateThrowEvent id="remind"/><userTask id="sign"/><intermediateCatchEvent id="pause"><timerEventDefinition><timeDuration>PT30M</timeDuration></timerEventDefinition></intermediateCatchEvent>
<intermediateCatchEvent id="ready"><conditionalEventDefinition><condition>hasLabel("go")</condition></conditionalEventDefinition></intermediateCatchEvent>`,
		flow("1", "s", "ask"), flow("2", "ask", "sign"), flow("3", "late", "remind"), flow("4", "remind", "no"), flow("5", "sign", "pause"), flow("6", "pause", "ready"), flow("7", "ready", "done"))
	want(t, "no answer yet", decide(cw, "ask", 24*time.Hour, nil, changed()))
	want(t, "answer", decide(cw, "ask", 24*time.Hour, []string{"ok"}, changed()), "stage.set sign")
	want(t, "time is up, only one way is taken", decide(cw, "ask", 26*time.Hour, []string{"ok"}, changed()), "label.set late", "stage.set no")
	want(t, "a person's node does not start", decide(cw, "sign", 0, nil, changed()))
	want(t, "a person reports", decide(cw, "sign", 0, nil, finished("sign", "done")), "stage.set pause")
	want(t, "pause", decide(cw, "pause", 29*time.Minute, nil, changed()))
	want(t, "pause is over", decide(cw, "pause", 31*time.Minute, nil, changed()), "stage.set ready")
	want(t, "condition", decide(cw, "ready", 0, []string{"go"}, changed()), "stage.set done")
}

func TestParallelBranchesJoin(t *testing.T) {
	cw := compile(t, `nodes: { a1: { agent: bot }, a2: { agent: bot }, b: { agent: bot } }`, `<startEvent id="s"/><endEvent id="done"/><parallelGateway id="fork"/><task id="a1"/><task id="a2"/><task id="b"/><parallelGateway id="join"/>`,
		flow("1", "s", "fork"), flow("2", "fork", "a1"), flow("3", "a1", "a2"), flow("4", "a2", "join"), flow("5", "fork", "b"), flow("6", "b", "join"), flow("7", "join", "done"))
	want(t, "fork", decide(cw, "fork", 0, nil, changed()), "run.start a1", "run.start b")
	want(t, "a1 ends", decide(cw, "fork", 0, nil, finished("a1", "done")), "label.set done:a1")
	label := core.Event{Kind: trackerkit.EventLabelAdded}
	want(t, "next in the branch", decide(cw, "fork", 0, []string{"done:a1", "done:b"}, label), "run.start a2")
	want(t, "join", decide(cw, "fork", 0, []string{"done:a1", "done:a2", "done:b"}, label), "label.unset done:a1", "label.unset done:a2", "label.unset done:b", "stage.set done")
}

func TestStartEvents(t *testing.T) {
	cw := compile(t, `
nodes: { look: { agent: bot, outcomes: { found: { do: [{ task.create: { title: News } }] }, nothing: {} } }, a: { agent: bot } }
rules: [{ id: inbox, when: 'event.payload.id != ""', do: [{ task.create: { title: $event.payload.id } }] }]`,
		`<startEvent id="inbox"><messageEventDefinition messageRef="m"/></startEvent><startEvent id="hourly"><timerEventDefinition><timeCycle>0 * * * *</timeCycle></timerEventDefinition></startEvent>
<task id="look"/><exclusiveGateway id="g"/><task id="a"/><endEvent id="done"/>`,
		flow("1", "inbox", "a"), flow("2", "hourly", "look"), flow("3", "look", "g"), flow("4", "g", "a", `outcome == "found"`), flow("5", "g", "done", `outcome == "nothing"`), flow("6", "a", "done"))
	hook := func(id string) core.Event {
		return triggerkit.ParseWebhookEvent("mail", map[string]any{"id": id}, "k", time.Now())
	}
	want(t, "message", decide(cw, "", 0, nil, hook("7")), "task.create a")
	want(t, "message the rule filters out", decide(cw, "", 0, nil, hook("")))
	want(t, "timer", decide(cw, "", 0, nil, core.Event{Kind: core.EventScheduleTick, Data: map[string]any{"node": "look"}}), "run.start look")
	want(t, "found", decide(cw, "", 0, nil, finished("look", "found")), "task.create a")
	want(t, "nothing", decide(cw, "", 0, nil, finished("look", "nothing")))
}

// A task submitted without a stage starts where the diagram does, not at the first stage by name.
func TestEntryStage(t *testing.T) {
	const nodes = `nodes: { a: { agent: bot }, z: { agent: bot }, b: { agent: bot }, c: { agent: bot }, d: { agent: bot } }
`
	const mail = `rules: [{ id: inbox, do: [{ task.create: { title: Mail } }] }]
`
	plain := `<startEvent id="s"/><task id="z"/><task id="a"/><endEvent id="done"/>` + flow("1", "s", "z") + flow("2", "z", "a") + flow("3", "a", "done")
	message := `<startEvent id="inbox"><messageEventDefinition messageRef="m"/></startEvent><task id="b"/><endEvent id="read"/>` + flow("4", "inbox", "b") + flow("5", "b", "read")
	calls := `<startEvent id="s2"/><task id="d"/><callActivity id="call" calledElement="p"/><endEvent id="called"/>` + flow("6", "s2", "d") + flow("7", "d", "call") + flow("8", "call", "called")
	const another = `</process><process id="q">`
	for name, c := range map[string]struct{ workflow, process, want string }{
		"behind the start":               {nodes, plain, "z"},
		"a plain start before a message": {nodes + mail, message + another + plain, "z"},
		"a message when nothing else":    {nodes + mail, message, "b"},
		"not a process that is called":   {nodes, plain + another + calls, "d"},
		"what workflow.yaml says":        {nodes + "settings: { extra: { entry_stage: a } }\n", plain, "a"},
	} {
		t.Run(name, func(t *testing.T) {
			def, err := load(t, c.workflow, c.process)
			if err != nil {
				t.Fatal(err)
			}
			if got := processkit.EntryStage(def.Workflow); got != c.want {
				t.Errorf("a new task starts in %q, want %q", got, c.want)
			}
		})
	}
}

func TestLaneNamesTheAgentAndScriptIsTheCommand(t *testing.T) {
	def, err := load(t, `nodes: { b: { agent: bot, output: read-only } }`, `<startEvent id="s"/><endEvent id="done"/>
<laneSet><lane name="sh"><flowNodeRef>a</flowNodeRef><flowNodeRef>b</flowNodeRef></lane></laneSet>
<scriptTask id="a"><script>make test</script></scriptTask><task id="b"/>`, flow("1", "s", "a"), flow("2", "a", "b"), flow("3", "b", "done"))
	if err != nil {
		t.Fatal(err)
	}
	a, b := def.Workflow.Nodes["a"], def.Workflow.Nodes["b"]
	if a.Agent != "sh" || b.Agent != "bot" || b.Config["output"] != "read-only" {
		t.Errorf("a = %+v, b = %+v", a, b)
	}
	if cmd := trackerkit.Str(a.Settings["command"]); !strings.Contains(cmd, "make test") || !strings.HasSuffix(cmd, "\nfactory outcome done --field summary='The script succeeded.'") {
		t.Errorf("command = %q", cmd)
	}
}

// What workflow.yaml has besides the process stays as it is.
func TestOtherEntriesStay(t *testing.T) {
	def, err := load(t, `
stages: { final: [archived] }
nodes: { extra: { agent: bot, on: [stage.changed] } }
rules: [{ id: r, on: [stage.changed], do: [{ label.set: x }] }]`, `<startEvent id="s"/><endEvent id="done"/>`, flow("1", "s", "done"))
	if err != nil {
		t.Fatal(err)
	}
	wf := def.Workflow
	if !slices.Equal(wf.Stages.Final, []string{"archived", "done"}) || len(wf.Nodes) != 1 || len(wf.Rules) != 1 || wf.Rules[0].ID != "r" {
		raw, _ := yaml.Marshal(wf)
		t.Fatalf("workflow:\n%s", raw)
	}
}

// Everything the plugin cannot run must fail the load with the element it is about.
func TestUnsupportedDiagramsFail(t *testing.T) {
	const wf = `nodes: { a: { agent: bot }, b: { agent: bot } }`
	line := []string{`<startEvent id="s"/><endEvent id="done"/>`, flow("1", "s", "a"), flow("2", "a", "done")}
	with := func(more ...string) []string { return append(slices.Clone(line), more...) }
	gate := func(attrs string, flows ...string) []string {
		return append([]string{`<startEvent id="s"/><endEvent id="done"/><endEvent id="no"/><task id="a"/><exclusiveGateway id="g" ` + attrs + `/>`, flow("1", "s", "a"), flow("2", "a", "g")}, flows...)
	}
	for _, c := range []struct {
		name, workflow, want string
		process              []string
	}{
		{"element", wf, `choreographyTask "sub" is not supported`, with(`<task id="a"/><choreographyTask id="sub"/>`)},
		{"gateway that joins and splits", wf, `draw one gateway for each`, []string{`<startEvent id="s"/><task id="a"/><task id="b"/><parallelGateway id="f"/><complexGateway id="i"/><endEvent id="done"/><endEvent id="no"/>`,
			flow("1", "s", "f"), flow("2", "f", "a"), flow("3", "f", "b"), flow("4", "a", "i"), flow("5", "b", "i"), flow("6", "i", "done"), flow("7", "i", "no")}},
		{"many without a list", wf, `say for what`, with(`<task id="a"><multiInstanceLoopCharacteristics/></task>`)},
		{"cancel without a transaction", wf, `only a transaction can be cancelled`, with(`<task id="a"/><endEvent id="t"><cancelEventDefinition/></endEvent>`)},
		{"catch without a condition", wf, `needs one of`, with(`<task id="a"/><intermediateCatchEvent id="t"/>`)},
		{"non-interrupting end", wf, `cannot end the process from there`, with(`<task id="a"/><task id="b"/><endEvent id="all"><terminateEventDefinition/></endEvent><boundaryEvent id="t" attachedToRef="a" cancelActivity="false"><timerEventDefinition><timeDuration>PT1H</timeDuration></timerEventDefinition></boundaryEvent>`, flow("3", "t", "b"), flow("4", "b", "all"))},
		{"compensation in the flow", wf, `is for compensation`, with(`<task id="a" isForCompensation="true"/>`)},
		{"no agent", ``, `has no agent`, with(`<task id="a"/>`)},
		{"person without a way out", ``, `say how a person finishes it`, with(`<userTask id="a"/>`)},
		{"generated id", ``, `readable id`, []string{`<startEvent id="s"/><task id="Activity_0x1y2z3"/><endEvent id="done"/>`, flow("1", "s", "Activity_0x1y2z3"), flow("2", "Activity_0x1y2z3", "done")}},
		{"same id twice", wf, `two elements`, with(`<task id="a"/><task id="a"/>`)},
		{"unreachable", wf, `"b" cannot be reached`, with(`<task id="a"/><task id="b"/>`)},
		{"no start", wf, `no start event`, []string{`<task id="a"/>`}},
		{"no end", wf, `needs one outgoing flow`, []string{`<startEvent id="s"/><task id="a"/>`, flow("1", "s", "a")}},
		{"two flows that never join", wf, `"a-split": every branch must have a step`, with(`<task id="a"/><endEvent id="no"/>`, flow("3", "a", "no"))},
		{"unknown target", wf, `unknown element`, with(`<task id="a"/>`, flow("3", "a", "ghost"))},
		{"message", wf, `say what it sends`, []string{`<startEvent id="s"/><sendTask id="m"/><endEvent id="done"/>`, flow("1", "s", "m"), flow("2", "m", "done")}},
		{"step moves the task", `rules: [{ id: m, do: [{ stage.set: x }] }]`, `remove stage.set`, []string{`<startEvent id="s"/><sendTask id="m"/><endEvent id="done"/>`, flow("1", "s", "m"), flow("2", "m", "done")}},
		{"outcome moves the task", `nodes: { a: { agent: bot, outcomes: { ok: { do: [{ stage.set: x }] } } } }`, `remove stage.set`, with(`<task id="a"/>`)},
		{"node has its own start", `nodes: { a: { agent: bot, after: [b] }, b: { agent: bot } }`, `the diagram starts the node`, with(`<task id="a"/>`)},
		{"no default flow", wf, `needs a default flow`, gate("", flow("3", "g", "done", "true"), flow("4", "g", "no", "false"))},
		{"flow without condition", wf, `needs a condition`, gate(`default="3"`, flow("3", "g", "done"), flow("4", "g", "no"))},
		{"foreign expression", wf, `write it in CEL`, gate(`default="3"`, flow("3", "g", "done"), flow("4", "g", "no", "${approved}"))},
		{"mixed conditions", wf, `does not test an outcome`, gate(`default="3"`, flow("3", "g", "done"), flow("4", "g", "no", `outcome == "x"`), flow("5", "g", "no", `hasLabel("y")`))},
		{"outcome nobody takes", `nodes: { a: { agent: bot, outcomes: { odd: {} } } }`, `no flow takes the outcome "odd"`, gate("", flow("3", "g", "done", `outcome == "x"`), flow("4", "g", "no", `outcome == "y"`))},
		{"loop without a stop", wf, `loop without a step that waits`, []string{`<startEvent id="s"/><exclusiveGateway id="x"/><exclusiveGateway id="y"/>`, flow("1", "s", "x"), flow("2", "x", "y"), flow("3", "y", "x")}},
		{"branch without a join", wf, `one gateway of the same kind that only joins`, []string{`<startEvent id="s"/><parallelGateway id="f"/><task id="a"/><task id="b"/><parallelGateway id="j"/><parallelGateway id="k"/><endEvent id="done"/>`,
			flow("1", "s", "f"), flow("2", "f", "a"), flow("3", "f", "b"), flow("4", "a", "j"), flow("5", "b", "k"), flow("6", "j", "done"), flow("7", "k", "done"), flow("8", "f", "k"), flow("9", "f", "j")}},
		{"cron on a step", wf, `needs a cycle such as`, with(`<task id="a"/><boundaryEvent id="t" attachedToRef="a"><timerEventDefinition><timeCycle>0 * * * *</timeCycle></timerEventDefinition></boundaryEvent>`, flow("3", "t", "done"))},
		{"error nobody catches", wf, `add a boundary error event`, with(`<callActivity id="a" calledElement="q"/></process><process id="q"><startEvent id="qs"/><task id="b"/><endEvent id="broken"><errorEventDefinition errorRef="err"/></endEvent>`, flow("3", "qs", "b"), flow("4", "b", "broken"))},
		{"list with the name of its step", wf + "\nrules: [{ id: a, do: [{ subtask.start: { each: $state.a } }] }]", `keep the list under another name`, with(`<task id="a"><multiInstanceLoopCharacteristics/></task>`)},
		{"loop without a limit", wf, `"a": the diagram leads back to this step`, with(`<task id="a"/><boundaryEvent id="t" attachedToRef="a"><errorEventDefinition/></boundaryEvent>`, flow("3", "t", "a"))},
		{"list of instances", wf, `does not name the process value with its items`, with(`<task id="a"><multiInstanceLoopCharacteristics><loopDataInputRef>get items()</loopDataInputRef></multiInstanceLoopCharacteristics></task>`)},
		{"script format", wf, `scriptFormat "groovy" does not run here`, with(`<scriptTask id="a" scriptFormat="groovy"><script>x</script></scriptTask>`)},
		{"performer", wf, `does not name who performs it`, with(`<userTask id="a"><potentialOwner><resourceAssignmentExpression><formalExpression>${owner}</formalExpression></resourceAssignmentExpression></potentialOwner></userTask>`)},
		{"two performers", wf, `several performers`, with(`<userTask id="a" c:assignee="alice" c:candidateGroups="owners" xmlns:c="http://camunda.org/schema/1.0/bpmn"/>`)},
		{"bad date", wf, `is not a date`, with(`<task id="a"/><boundaryEvent id="t" attachedToRef="a"><timerEventDefinition><timeDate>2026-13-40</timeDate></timerEventDefinition></boundaryEvent>`, flow("3", "t", "done"))},
		{"transaction without a cancel event", wf, `needs both a cancel end event`, []string{`<startEvent id="s"/><transaction id="x"><startEvent id="xs"/><task id="a"/><endEvent id="xe"><cancelEventDefinition/></endEvent>`, flow("1", "xs", "a"), flow("2", "a", "xe"), `</transaction><endEvent id="done"/>`, flow("3", "s", "x"), flow("4", "x", "done")}},
		{"branch whose arms do not meet", wf + "\nstages: { waiting: {} }", `join them with an exclusive gateway first`, []string{`<startEvent id="s"/><parallelGateway id="f"/><task id="a"/><task id="b"/><exclusiveGateway id="g" default="6"/><parallelGateway id="j"/><sendTask id="m"/><endEvent id="done"/>`,
			flow("1", "s", "f"), flow("2", "f", "a"), flow("3", "f", "b"), flow("4", "a", "g"), flow("5", "g", "m", `hasLabel("x")`), flow("6", "g", "j"), flow("7", "m", "j"), flow("8", "b", "j"), flow("9", "j", "done")}},
		{"unknown process", wf, `no file of the factory has a process with the id "ghost"`, with(`<callActivity id="a" calledElement="ghost"/>`)},
		{"signal nobody waits for", wf, `nothing waits for the signal`, with(`<intermediateThrowEvent id="a"><signalEventDefinition signalRef="sig"/></intermediateThrowEvent>`)},
		{"free choice without a limit", wf, `set settings.limits.agent_runs_per_ticket`, with(`<adHocSubProcess id="a"><task id="b"/></adHocSubProcess>`)},
		{"bad duration", `stages: { waiting: { a: { wait: "true" } } }`, `"1 hour" is not a duration`, with(`<userTask id="a"/><boundaryEvent id="t" attachedToRef="a"><timerEventDefinition><timeDuration>1 hour</timeDuration></timerEventDefinition></boundaryEvent>`, flow("3", "t", "done"))},
		{"timer start opens no task", wf, `need one task.create`, []string{`<startEvent id="s"><timerEventDefinition><timeCycle>0 * * * *</timeCycle></timerEventDefinition></startEvent><task id="a"/><task id="b"/><endEvent id="done"/>`,
			flow("1", "s", "a"), flow("2", "a", "b"), flow("3", "b", "done")}},
		{"script on a model", wf, `harness shell`, with(`<scriptTask id="a"><script>ls</script></scriptTask>`)},
		{"message start without a rule", wf, `say which task it opens`, []string{`<startEvent id="s"><messageEventDefinition messageRef="m"/></startEvent><task id="a"/><endEvent id="done"/>`, flow("1", "s", "a"), flow("2", "a", "done")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := load(t, c.workflow, c.process...); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}
