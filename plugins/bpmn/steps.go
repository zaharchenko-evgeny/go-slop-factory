package bpmn

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// agentStep makes e a stage that a run of its node moves on.
func (t *translator) agentStep(e *element) error {
	spec, err := t.nodeSpec(e)
	if err != nil {
		return err
	}
	if e.adHoc && t.wf.Settings.Limits.AgentRunsPerTicket == 0 {
		return fmt.Errorf("%s: its agent decides how often the steps run: set settings.limits.agent_runs_per_ticket", e)
	}
	restore := t.handOver(&spec)
	if spec.Outcomes, err = t.outcomes(e, spec, func(name string, r route, do effects) (effects, error) {
		out := slices.Concat(do, e.cleanup(), logRun(e, name, do))
		if !r.failed {
			out = append(out, e.done()...)
		}
		return append(out, r.move()...), nil
	}); err != nil {
		return err
	}
	restore()
	guard, err := t.watch(e, e.cleanup(), !t.isPerson(e))
	if err != nil {
		return err
	}
	spec.When = inStage(e.stageID()) + guard
	wakeOn(&spec, core.EventStageChanged)
	t.wf.Nodes[e.id] = spec
	timeout := agentTimeout
	if t.isPerson(e) {
		timeout = personTimeout
	}
	return t.working(e.stageID(), e, timeout)
}

// userStep is a node of a human agent, or a stage that waits for the condition in workflow.yaml.
func (t *translator) userStep(e *element) error {
	cond, waits, err := t.userWait(e)
	if err != nil {
		return err
	}
	if !waits {
		return t.agentStep(e)
	}
	for _, b := range e.boundary {
		if b.event == evError || b.event == evEscalation {
			return fmt.Errorf("%s: a waiting stage reports no outcome, so no error", b)
		}
	}
	delete(t.wf.Stages.Waiting, e.id) // it may have another stage
	return t.wait(e, cond, nil)
}

// userWait returns the condition of workflow.yaml that a person fulfils; waits is false for a node.
func (t *translator) userWait(e *element) (cond string, waits bool, err error) {
	_, isNode := t.wf.Nodes[e.id]
	w, waits := t.given[e.id]
	people, _ := groupkit.HasPeople(t.def.Factory, t.agentOf(e))
	switch {
	case isNode && waits:
		return "", false, fmt.Errorf("%s: workflow.yaml has both a node and a waiting stage for it", e)
	case waits || isNode || people || t.isPerson(e):
		return w.Wait, waits, nil
	}
	return "", false, fmt.Errorf("%s: say how a person finishes it: put it in the lane of a group with people, or add stages.waiting.%s.wait or a node with a human agent to workflow.yaml", e, e.id)
}

// agentOf is the agent of workflow.yaml, else who the diagram names for the step, else the name of the lane.
// Each may be a group.
func (t *translator) agentOf(e *element) string {
	switch {
	case t.wf.Nodes[e.id].Agent != "":
		return t.wf.Nodes[e.id].Agent
	case e.performer != nil:
		return e.performer.groupName()
	}
	return e.lane
}

// isPerson reports whether only people perform e: its agent is a person or a group without agents.
func (t *translator) isPerson(e *element) bool {
	people, agents := groupkit.HasPeople(t.def.Factory, t.agentOf(e))
	return people && !agents || runtimekit.Config(*t.def).IsHuman(t.agentOf(e))
}

// handOver takes the outcome that asks people out of spec when a group with an agent performs it: the
// task stays in the step, so no flow takes it. restore puts it back.
func (t *translator) handOver(spec *core.NodeSpec) (restore func()) {
	people, _ := groupkit.HasPeople(t.def.Factory, spec.Agent)
	o, ok := spec.Outcomes[groupkit.OutcomeHandOver]
	if !ok || !people {
		return func() {}
	}
	spec.Outcomes = maps.Clone(spec.Outcomes)
	delete(spec.Outcomes, groupkit.OutcomeHandOver)
	return func() { spec.Outcomes[groupkit.OutcomeHandOver] = o }
}

// nodeSpec is the node of workflow.yaml for e with the agent and the script of the diagram.
func (t *translator) nodeSpec(e *element) (core.NodeSpec, error) {
	spec := t.wf.Nodes[e.id]
	if spec.Agent = t.agentOf(e); spec.Agent == "" {
		return spec, fmt.Errorf("%s has no agent: set nodes.%s.agent in workflow.yaml or put it in a lane named after the agent or the group", e, e.id)
	}
	if len(spec.After) > 0 || len(spec.Filters) > 0 || spec.When != "" || spec.Config["schedule"] != nil || spec.Config["webhook"] != nil {
		return spec, fmt.Errorf("%s: remove after, when, filters, schedule and webhook from nodes.%s, the diagram starts the node", e, e.id)
	}
	if e.script == "" {
		return spec, nil
	}
	if h := runtimekit.Config(*t.def).HarnessOf(spec.Agent); h != "shell" {
		return spec, fmt.Errorf("%s: a script runs on an agent with harness shell, %q has %q", e, spec.Agent, h)
	}
	if spec.Settings["command"] != nil {
		return spec, fmt.Errorf("%s: both the diagram and nodes.%s.settings.command have a script", e, e.id)
	}
	spec.Settings = orEmpty(spec.Settings)
	script := e.script
	if e.bash {
		script = inBash(script)
	}
	spec.Settings["command"] = command(script)
	return spec, nil
}

// wakeOn sets the events that make the kernel look at the node, unless workflow.yaml lists others: a
// surface such as air starts a node only on events it can subscribe to.
func wakeOn(spec *core.NodeSpec, kinds ...string) {
	if len(spec.On) == 0 {
		spec.On = kinds
	}
}

// command reports `done` when the script succeeds, unless the script reports its outcome itself. The log of
// a named step needs a summary; --field gives it, because --summary is a flag only where the node needs one.
func command(script string) string {
	if strings.Contains(script, "factory outcome") {
		return script
	}
	return "set -e\n(\n" + script + "\n)\nfactory outcome " + outcomeDone + " --field summary='The script succeeded.'\n"
}

// inBash runs a script in bash, because the shell harness has sh.
func inBash(script string) string {
	end := "FACTORY_SCRIPT_END"
	for strings.Contains(script, end) {
		end += "_"
	}
	return "bash -e -c \"$(cat <<'" + end + "'\n" + script + "\n" + end + "\n)\""
}

func (t *translator) working(stage string, owner *element, timeout string) error {
	if _, ok := t.wf.Stages.Waiting[stage]; ok || slices.Contains(t.wf.Stages.Final, stage) {
		return fmt.Errorf("%s: workflow.yaml declares the stage %q with another kind", owner, stage)
	}
	w := t.wf.Stages.Working[stage]
	w.Node = owner.id
	if w.Timeout == "" {
		w.Timeout = timeout
	}
	t.wf.Stages.Working[stage] = w
	return nil
}

// exits are the ways out of a step: one for each outcome the diagram names and one for the others.
type exits struct {
	named map[string]route
	about map[string]string // what the agent reads about an outcome
	other *route
}

// failure is an outcome that an error or an escalation event takes.
type failure struct {
	outcome string
	from    *element
	to      *element
}

func asFailure(h *element) (failure, error) {
	to, err := h.next()
	if err == nil && h.passing {
		err = fmt.Errorf("%s: an escalation that a step reports must interrupt it", h)
	}
	return failure{outcome: cmp.Or(h.ref, outcomeFailed), from: h, to: to}, err
}

// failures are the outcomes that events around e catch, besides those on e.
func (t *translator) failures(e *element) []failure {
	var out []failure
	for _, h := range t.handlers(e.home, func(h *element) bool { return h.event == evError || h.event == evEscalation && !h.passing }) {
		if f, err := asFailure(h.element); err == nil {
			out = append(out, f)
		}
	}
	return out
}

func (t *translator) exits(e *element) (exits, error) {
	out := exits{named: map[string]route{}, about: map[string]string{}}
	next, err := e.next()
	if err != nil {
		return out, err
	}
	for next.kind == kindExclusive && len(next.out) == 1 {
		if next, err = next.next(); err != nil {
			return out, err
		}
	}
	name := func(outcome string, to *element, failed bool) error {
		if _, dup := out.named[outcome]; dup {
			return fmt.Errorf("%s: two flows take the outcome %q", e, outcome)
		}
		r, err := t.route(to)
		r.failed = failed
		out.named[outcome], out.about[outcome] = r, to.about
		return err
	}
	for _, b := range e.boundary {
		if b.event != evError && b.event != evEscalation {
			continue
		}
		f, err := asFailure(b)
		if err != nil {
			return out, err
		}
		if err := name(f.outcome, f.to, true); err != nil {
			return out, err
		}
	}
	if err := t.flowExits(e, next, &out, name); err != nil {
		return out, err
	}
	for _, f := range t.failures(e) {
		if _, own := out.named[f.outcome]; !own {
			if err := name(f.outcome, f.to, true); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// flowExits adds the exits behind next, the first element after e that is not only a merge.
func (t *translator) flowExits(e, next *element, out *exits, name func(string, *element, bool) error) error {
	other := func(to *element) error {
		r, err := t.route(to)
		out.other = &r
		return err
	}
	if !isOutcomeGateway(next) {
		return other(next)
	}
	flows, err := next.orderedFlows()
	if err != nil {
		return err
	}
	for _, f := range flows {
		m := outcomeCond.FindStringSubmatch(f.cond)
		switch {
		case m != nil:
			if err = name(m[1], f.to, false); err == nil && f.name != "" {
				out.about[m[1]] = f.name
			}
		case f.cond == "":
			err = other(f.to)
		default:
			err = fmt.Errorf("%s: %q does not test an outcome: put a second gateway behind this one for other conditions", next, f.cond)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// outcomes completes the outcomes of a node with the exits of its element; finish joins the effects of
// one outcome with its route. An outcome that only the diagram names needs no entry in workflow.yaml.
func (t *translator) outcomes(e *element, spec core.NodeSpec, finish func(string, route, effects) (effects, error)) (map[string]core.OutcomeSpec, error) {
	ex, err := t.exits(e)
	if err != nil {
		return nil, err
	}
	routes := maps.Clone(ex.named)
	others := 0
	for name := range spec.Outcomes {
		if _, ok := ex.named[name]; ok {
			continue
		}
		if ex.other == nil {
			return nil, fmt.Errorf("%s: no flow takes the outcome %q", e, name)
		}
		routes[name] = *ex.other
		others++
	}
	if ex.other != nil && others == 0 {
		name := outcomeDone
		if _, ok := routes[name]; ok {
			name = outcomeFailed
		}
		if _, ok := routes[name]; ok {
			return nil, fmt.Errorf("%s: no outcome is left for the default flow: declare it in nodes.%s.outcomes", e, e.id)
		}
		routes[name] = *ex.other
	}
	out := make(map[string]core.OutcomeSpec, len(routes))
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		o := spec.Outcomes[name]
		if err := checkNoMove(e, o.Do); err != nil {
			errs = append(errs, err)
			continue
		}
		if o.Do, err = finish(name, routes[name], o.Do); err != nil {
			errs = append(errs, err)
		}
		o.Description = cmp.Or(o.Description, ex.about[name])
		out[name] = o
	}
	return out, errors.Join(errs...)
}
