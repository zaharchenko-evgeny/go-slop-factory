package bpmn

import (
	"cmp"
	"fmt"
	"slices"
)

// splits draws the gateway that several flows out of a step stand for: an exclusive one when they test an
// outcome, a parallel one when none has a condition, else an inclusive one.
func (p *process) splits() {
	for _, e := range slices.Clone(p.order) {
		if len(e.out) < 2 || e.isGateway() {
			continue
		}
		k, tag := kindParallel, "parallelGateway"
		for _, f := range e.out {
			switch {
			case outcomeCond.MatchString(f.cond):
				k, tag = kindExclusive, "exclusiveGateway"
			case f.cond != "" && k == kindParallel:
				k, tag = kindInclusive, "inclusiveGateway"
			}
		}
		gate := p.add(&element{id: e.id + "-split", tag: tag, kind: k, defaultFlow: e.defaultFlow, lane: e.lane})
		for _, f := range e.out {
			f.from = gate
		}
		gate.out, e.out = e.out, nil
		connect(e, gate, "")
	}
}

func (e *element) isGateway() bool {
	switch e.kind {
	case kindExclusive, kindParallel, kindInclusive, kindComplex, kindEventBased:
		return true
	}
	return false
}

// complexGateways makes one that splits an inclusive gateway, or a parallel one without conditions. One
// that joins stays as it is: its activation condition says how many branches are enough.
func (p *process) complexGateways() error {
	for _, e := range p.order {
		if e.kind != kindComplex || !isSplit(e) {
			continue
		}
		if len(e.in) > 1 {
			return fmt.Errorf("%s joins and splits: draw one gateway for each", e)
		}
		e.kind = kindParallel
		if slices.ContainsFunc(e.out, func(f *flow) bool { return f.cond != "" }) {
			e.kind = kindInclusive
		}
	}
	return nil
}

// cancellation leads every cancel end event of a transaction through the compensation of its steps, in
// front of the cancel boundary event.
func (p *process) cancellation() error {
	var undo *element
	for _, e := range slices.Clone(p.order) {
		if e.event != evCancel || e.kind != kindEnd {
			continue
		}
		if p.owner == nil || p.owner.tag != "transaction" {
			return fmt.Errorf("%s: only a transaction can be cancelled", e)
		}
		if !slices.ContainsFunc(p.order, func(s *element) bool { return s.forUndo }) {
			continue
		}
		if undo == nil {
			undo = p.add(&element{id: p.owner.id + "-undo", tag: "intermediateThrowEvent", kind: kindStep, event: evCompensate})
			undo.in = e.in
			for _, f := range e.in {
				f.to = undo
			}
			e.in = nil
			connect(undo, e, "")
			continue
		}
		return fmt.Errorf("%s: a transaction needs one cancel end event, lead all flows to it", e)
	}
	return nil
}

// checkCancel tells that the boundary event or the end event of a cancelled transaction is missing.
func (p *process) checkCancel() error {
	for _, e := range p.order {
		if e.kind == kindBoundary && e.event == evCancel && p.elements[e.attachedTo].tag != "transaction" {
			return fmt.Errorf("%s: only a transaction can be cancelled", e)
		}
		if e.tag != "transaction" {
			continue
		}
		isCancel := func(x *element) bool { return x.event == evCancel }
		if ends, caught := slices.ContainsFunc(e.body.order, isCancel), slices.ContainsFunc(e.boundary, isCancel); ends != caught {
			return fmt.Errorf("%s needs both a cancel end event inside and a cancel boundary event, or neither", e)
		}
	}
	return nil
}

// region are the elements that the flow reaches from e, e and the events on the steps included, without
// passing stop.
func region(e, stop *element) map[*element]bool {
	out := map[*element]bool{}
	var visit func(*element)
	visit = func(e *element) {
		if e == stop || out[e] {
			return
		}
		out[e] = true
		for _, f := range e.out {
			visit(f.to)
		}
		for _, b := range e.boundary {
			visit(b)
		}
	}
	visit(e)
	return out
}

// wrapBranches puts a branch of a parallel or an inclusive gateway that is more than a chain of steps into a
// sub-process. The task has one stage for all branches, so such a branch needs a task of its own.
func (p *process) wrapBranches() error {
	for _, e := range slices.Clone(p.order) {
		if e.home != p || e.kind != kindParallel && e.kind != kindInclusive || !isSplit(e) {
			continue
		}
		join, parts := findJoin(e)
		if join == nil {
			continue // findBranches says what is wrong with it
		}
		for i, f := range e.out {
			if f.to == join || isChain(f.to, join) {
				continue
			}
			if err := p.wrap(e, f, join, parts[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// findJoin returns the nearest gateway or end event that all branches of e lead to and nothing else does, with
// the elements of each branch.
func findJoin(e *element) (*element, []map[*element]bool) {
	queue, seen := []*element{e.out[0].to}, map[*element]bool{}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if seen[c] {
			continue
		}
		seen[c] = true
		if c.joins(e) {
			if parts := branchesTo(e, c); parts != nil {
				return c, parts
			}
		}
		for _, f := range c.out {
			queue = append(queue, f.to)
		}
		for _, b := range c.boundary {
			queue = append(queue, b)
		}
	}
	return nil, nil
}

// joins reports whether e can join the branches of fork.
func (e *element) joins(fork *element) bool {
	return e.kind == kindEnd || (e.kind == fork.kind || e.kind == kindComplex) && len(e.out) == 1 && len(e.in) > 1
}

func branchesTo(e, join *element) []map[*element]bool {
	all := map[*element]bool{}
	arrived := 0
	var parts []map[*element]bool
	for _, f := range e.out {
		part := region(f.to, join)
		leads := f.to == join
		if leads {
			arrived++
		}
		for x := range part {
			if all[x] || x == e {
				return nil
			}
			for _, in := range x.in {
				if in != f && !part[in.from] {
					return nil
				}
			}
			for _, out := range x.out {
				if out.to == join {
					arrived++
					leads = true
				}
			}
		}
		for x := range part {
			all[x] = true
		}
		if !leads {
			return nil
		}
		parts = append(parts, part)
	}
	if arrived != len(join.in) && join.kind != kindEnd {
		return nil
	}
	return parts
}

// isChain reports whether the steps from e to join follow each other one by one.
func isChain(e, join *element) bool {
	for first := true; e != join; first = false {
		if !e.isPlainStep() || len(e.out) != 1 {
			return false
		}
		if !first && e.kind == kindWait && slices.ContainsFunc(e.events(), func(p *element) bool { return p.event == evTimer && !dated(p) }) {
			return false
		}
		e = e.out[0].to
	}
	return true
}

// isPlainStep reports whether e can be a step of a branch that has no stage of its own.
func (e *element) isPlainStep() bool {
	switch e.kind {
	case kindNode, kindUser, kindWait, kindSub, kindCall, kindStep:
		return len(e.in) == 1 && len(e.boundary) == 0 && e.event != evEscalation
	}
	return false
}

func (p *process) wrap(fork *element, f *flow, join *element, part map[*element]bool) error {
	arms := 0
	for x := range part {
		for _, out := range x.out {
			if out.to == join {
				arms++
			}
		}
		if x.kind == kindEnd && x.event != evError && x.event != evEscalation && join.kind != kindEnd {
			return fmt.Errorf("%s ends a branch of %s, so %s would wait for it forever: lead the flow to the gateway", x, fork, join)
		}
		if x.label != "" && !hasHandler(part, x) {
			return fmt.Errorf("%s: a branch with more than a chain of steps is a task of its own, which a compensation event outside it does not reach: move %s out of the branch", fork, x)
		}
	}
	if arms > 1 && join.kind == kindParallel {
		return fmt.Errorf("%s: %d flows of one branch lead to %s, which waits for all of them: join them with an exclusive gateway first", fork, arms, join)
	}
	id := fork.id + "-" + f.to.id
	sub := p.add(&element{id: id, name: cmp.Or(f.name, f.to.name), tag: "subProcess", kind: kindSub, lane: fork.lane})
	sub.body = &process{owner: sub, elements: map[string]*element{}, undo: map[string]string{}}
	start := sub.body.add(&element{id: id + "-start", tag: "startEvent", kind: kindStart})
	end := sub.body.add(&element{id: id + "-done", tag: "endEvent", kind: kindEnd})
	for _, x := range slices.Clone(p.order) {
		if !part[x] {
			continue
		}
		for _, out := range x.out {
			if out.to == join {
				out.to = end
				end.in = append(end.in, out)
			}
		}
		delete(p.elements, x.id)
		sub.body.add(x)
	}
	p.order = slices.DeleteFunc(p.order, func(x *element) bool { return part[x] })
	first := f.to
	first.in = slices.DeleteFunc(first.in, func(in *flow) bool { return in == f })
	connect(start, first, "")
	f.to, sub.in = sub, []*flow{f}
	join.in = slices.DeleteFunc(join.in, func(in *flow) bool { return part[in.from] })
	connect(sub, join, "")
	return nil
}

func hasHandler(part map[*element]bool, e *element) bool {
	for x := range part {
		if x.undoes == e.id {
			return true
		}
	}
	return false
}

// wrapAll is wrapBranches for p and the sub-processes inside. It comes last, when every shape is drawn.
func (p *process) wrapAll() error {
	if err := p.wrapBranches(); err != nil {
		return err
	}
	for _, e := range slices.Clone(p.order) {
		if e.body != nil {
			if err := e.body.wrapAll(); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkLoops refuses a way back to an agent that nothing limits: each round costs money, and a diagram does
// not show that it may go on for ever.
func (t *translator) checkLoops(p *process) error {
	if t.wf.Settings.Limits.AgentRunsPerTicket > 0 {
		return nil
	}
	for _, e := range p.order {
		if t.worksIn(e) && comesBack(e) {
			return fmt.Errorf("%s: the diagram leads back to this step, so set settings.limits.agent_runs_per_ticket in workflow.yaml: then a process that never ends stops", e)
		}
		if e.body != nil {
			if err := t.checkLoops(e.body); err != nil {
				return err
			}
		}
	}
	return nil
}

// worksIn reports whether an agent works in e or inside it. A subtask counts its own runs.
func (t *translator) worksIn(e *element) bool {
	return t.hasAgent(e) || e.body != nil && slices.ContainsFunc(e.body.order, t.worksIn)
}

// comesBack reports whether a flow out of e leads to e again, other than through a loop with a maximum.
func comesBack(e *element) bool {
	seen := map[*element]bool{}
	var visit func(*element) bool
	visit = func(from *element) bool {
		for _, f := range from.out {
			if from.rounds > 0 && f.to == from.loops {
				continue
			}
			if f.to == e {
				return true
			}
			if !seen[f.to] {
				seen[f.to] = true
				if visit(f.to) {
					return true
				}
			}
		}
		return slices.ContainsFunc(from.boundary, visit)
	}
	return visit(e)
}
