package bpmn

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
)

// simplify redraws the shapes that are only a shorter way to draw others, so that the translator does
// not see them: links, loop markers, compensation and ad-hoc sub-processes.
func (p *process) simplify() error {
	var errs []error
	for _, e := range slices.Clone(p.order) {
		if e.body != nil {
			errs = append(errs, e.body.simplify())
		}
	}
	errs = append(errs, p.links(), p.complexGateways(), p.cancellation(), p.checkCancel())
	p.splits()
	for _, e := range slices.Clone(p.order) {
		if e.adHoc {
			errs = append(errs, e.chooseFreely())
		}
		if e.repeat != nil {
			errs = append(errs, p.repeat(e))
		}
	}
	if err := errors.Join(append(errs, p.compensation())...); err != nil || p.owner != nil {
		return err
	}
	return p.wrapAll()
}

// links connects every throwing link event with the catching one of the same name.
func (p *process) links() error {
	targets := map[string]*element{}
	for _, e := range p.order {
		if e.event == evLink && e.kind == kindWait {
			targets[e.ref] = e
			e.kind, e.event = kindExclusive, "" // a gateway with one flow: the process passes it
		}
	}
	for _, e := range p.order {
		if e.event != evLink {
			continue
		}
		to := targets[e.ref]
		if to == nil {
			return fmt.Errorf("%s: no catching link event has the name %q", e, e.ref)
		}
		e.kind, e.event = kindExclusive, ""
		connect(e, to, "")
	}
	return nil
}

func (p *process) repeat(e *element) error {
	n := *e.repeat
	if n.tag() == "standardLoopCharacteristics" {
		return p.loop(e, n)
	}
	m := &many{sequential: n.attr("isSequential") == "true"}
	for _, attr := range []string{"collection", "inputCollection"} {
		if err := m.list(e, n.extension(attr)); err != nil {
			return err
		}
	}
	for _, c := range n.Children {
		text := strings.TrimSpace(c.Text)
		switch c.tag() {
		case "loopCardinality":
			var err error
			if m.count, err = strconv.Atoi(text); err != nil || m.count < 1 {
				return fmt.Errorf("%s: loopCardinality must be a number, not %q: give a list as `each` of subtask.start instead", e, text)
			}
		case "loopDataInputRef":
			if err := m.list(e, text); err != nil {
				return err
			}
		case "completionCondition":
			var err error
			if m.until, err = condition(text); err != nil {
				return fmt.Errorf("%s: %w", e, err)
			}
		}
	}
	e.many = m
	switch e.kind {
	case kindSub, kindCall:
		return nil
	case kindNode, kindUser:
	default:
		return fmt.Errorf("%s: only a task, a sub-process and a call activity can have many instances", e)
	}
	// One task becomes the only step of a sub-process, so each instance is a subtask with its own stages.
	item := *e
	item.stage, item.in, item.out, item.boundary, item.many, item.repeat = e.id+"-item", nil, nil, nil, nil, nil
	e.body = &process{owner: e, elements: map[string]*element{}}
	start := e.body.add(&element{id: e.id + "-start", tag: "startEvent", kind: kindStart})
	end := e.body.add(&element{id: e.id + "-done", tag: "endEvent", kind: kindEnd})
	connect(start, e.body.add(&item), "")
	connect(&item, end, "")
	e.kind, e.script = kindSub, ""
	return nil
}

// list reads the process value with the items: its name, or state.<name>.
func (m *many) list(e *element, text string) error {
	if text == "" {
		return nil
	}
	name := strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(text, "=")), "state.")
	if processkit.StateKey(name) != name {
		return fmt.Errorf("%s: %q does not name the process value with its items, such as state.components", e, text)
	}
	m.items = "$state." + name
	return nil
}

// loop puts a gateway behind e, or before it, that leads back to e while the condition holds.
func (p *process) loop(e *element, n node) error {
	c, _ := n.child("loopCondition")
	cond, err := condition(c.Text)
	if err != nil {
		return fmt.Errorf("%s: %w", e, err)
	}
	gate := p.add(&element{id: e.id + "-repeat", tag: "exclusiveGateway", kind: kindExclusive, loops: e})
	if most := n.attr("loopMaximum"); most != "" {
		if gate.rounds, err = strconv.Atoi(most); err != nil || gate.rounds < 1 || outcomeCond.MatchString(cond) {
			return fmt.Errorf("%s: loopMaximum %q must be a number, and the loopCondition must not test an outcome", e, most)
		}
		if n.attr("testBefore") == "true" {
			gate.rounds++ // the gateway is passed once more than the step
		}
		cond = cmp.Or(cond, "true")
	}
	if cond == "" {
		return fmt.Errorf("%s: a loop needs a loopCondition or a loopMaximum", e)
	}
	gate.out, e.out = e.out, nil
	for _, f := range gate.out {
		f.from = gate
	}
	if len(gate.out) == 1 {
		gate.out[0].id = gate.id + "-stop"
		gate.defaultFlow = gate.out[0].id
	}
	if n.attr("testBefore") == "true" {
		gate.in, e.in = e.in, nil
		for _, f := range gate.in {
			f.to = gate
		}
	}
	connect(gate, e, cond).id = gate.id + "-again"
	connect(e, gate, "")
	return nil
}

// chooseFreely draws an ad-hoc sub-process: its agent picks the next step, over and over, until it
// reports done. A step without an outgoing flow leads back to the agent.
func (e *element) chooseFreely() error {
	b := e.body
	var first, last []*element
	for _, s := range b.order {
		switch {
		case s.kind == kindStart || s.kind == kindEnd:
			return fmt.Errorf("%s: an ad-hoc sub-process has no start and end events, %s is one", e, s)
		case s.kind == kindBoundary || s.kind == kindEventSub || s.forUndo:
			continue
		case len(s.in) == 0:
			first = append(first, s)
		}
		if len(s.out) == 0 {
			last = append(last, s)
		}
	}
	for _, s := range b.order {
		if s.kind == kindBoundary && len(s.out) == 0 && s.event != evCompensate {
			last = append(last, s)
		}
	}
	if len(first) == 0 {
		return fmt.Errorf("%s has no step to choose", e)
	}
	agent := b.add(&element{id: e.id, name: e.name, doc: e.doc, tag: e.tag, kind: kindNode, lane: e.lane, adHoc: true})
	gate := b.add(&element{id: e.id + "-next", tag: "exclusiveGateway", kind: kindExclusive, defaultFlow: e.id + "-enough"})
	end := b.add(&element{id: e.id + "-end", tag: "endEvent", kind: kindEnd})
	connect(b.add(&element{id: e.id + "-start", tag: "startEvent", kind: kindStart}), agent, "")
	connect(agent, gate, "")
	enough := end
	if e.condition != "" {
		cond, err := condition(e.condition)
		if err != nil {
			return fmt.Errorf("%s: %w", e, err)
		}
		enough = b.add(&element{id: e.id + "-check", tag: "exclusiveGateway", kind: kindExclusive, defaultFlow: e.id + "-more"})
		connect(enough, end, cond)
		connect(enough, agent, "").id = enough.defaultFlow
	}
	connect(gate, enough, "").id = gate.defaultFlow
	for _, s := range first {
		s.about = strings.TrimSpace(s.title() + ". " + s.doc)
		connect(gate, s, fmt.Sprintf("outcome == %q", s.id))
	}
	for _, s := range last {
		connect(s, agent, "")
	}
	e.condition = ""
	return nil
}

// compensation leads from a throwing compensation event through the handlers of the steps that were
// done, the last one first. A label keeps what there is to undo.
func (p *process) compensation() error {
	handlers := map[string]*element{}
	var steps []*element
	for _, e := range p.order {
		for _, b := range e.boundary {
			if b.event != evCompensate {
				continue
			}
			h := p.elements[p.undo[b.id]]
			if h == nil || !h.forUndo {
				return fmt.Errorf("%s needs an association to a task for compensation", b)
			}
			handlers[e.id], h.undoes, h.clear, e.label = h, e.id, undoLabel(e), undoLabel(e)
			steps = append(steps, e)
		}
		e.boundary = slices.DeleteFunc(e.boundary, func(b *element) bool { return b.event == evCompensate })
	}
	p.order = slices.DeleteFunc(p.order, func(e *element) bool { return e.kind == kindBoundary && e.event == evCompensate })
	for _, e := range p.order {
		if e.forUndo && (e.undoes == "" || len(e.in)+len(e.out) > 0) {
			return fmt.Errorf("%s is for compensation: only an association from a compensation event may lead to it", e)
		}
	}
	slices.Reverse(steps)
	for _, e := range slices.Clone(p.order) {
		if e.event != evCompensate {
			continue
		}
		e.event = ""
		in := e.in
		e.in = nil
		var tail *element
		join := func(to *element) {
			if tail == nil {
				for _, f := range in {
					f.to = to
				}
				to.in = append(to.in, in...)
				return
			}
			connect(tail, to, "").id = tail.defaultFlow
			connect(handlers[tail.undoes], to, "")
		}
		for _, s := range steps {
			if e.ref != "" && e.ref != s.id {
				continue
			}
			if h := handlers[s.id]; len(h.in) > 0 {
				return fmt.Errorf("%s: another event already runs %s, one is supported", e, h)
			}
			gate := p.add(&element{id: "undo-" + s.id, undoes: s.id, tag: "exclusiveGateway", kind: kindExclusive, defaultFlow: "keep-" + s.id})
			join(gate)
			connect(gate, handlers[s.id], fmt.Sprintf("hasLabel(%q)", undoLabel(s)))
			tail = gate
		}
		if tail == nil {
			return fmt.Errorf("%s: no step beside it has a compensation handler for it", e)
		}
		join(e)
	}
	return nil
}

func undoLabel(e *element) string { return "undo:" + e.id }
