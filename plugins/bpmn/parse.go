package bpmn

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const modelNS = "http://www.omg.org/spec/BPMN/20100524/MODEL"

type kind int

const (
	kindNode kind = iota // an agent or a script does the step
	kindUser             // a person does it, or the process waits for a condition
	kindStep             // effects only, applied with the move that passes the step
	kindWait             // waits for an event
	kindExclusive
	kindParallel
	kindInclusive
	kindComplex // joins some of its branches
	kindEventBased
	kindStart
	kindEnd
	kindBoundary
	kindSub      // a sub-process
	kindEventSub // a sub-process that an event starts
	kindCall     // runs another process as a subtask
)

// kinds maps the supported flow elements. An element that is not here fails the load.
var kinds = map[string]kind{
	"task": kindNode, "serviceTask": kindNode, "scriptTask": kindNode, "businessRuleTask": kindNode,
	"userTask": kindUser, "manualTask": kindUser,
	"sendTask": kindStep, "intermediateThrowEvent": kindStep,
	"intermediateCatchEvent": kindWait, "receiveTask": kindWait,
	"exclusiveGateway": kindExclusive, "parallelGateway": kindParallel, "inclusiveGateway": kindInclusive, "complexGateway": kindComplex, "eventBasedGateway": kindEventBased,
	"startEvent": kindStart, "endEvent": kindEnd, "boundaryEvent": kindBoundary,
	"subProcess": kindSub, "adHocSubProcess": kindSub, "transaction": kindSub, "callActivity": kindCall,
}

// drawings carry no behavior: notes, pictures and data shown for the reader.
var drawings = []string{
	"documentation", "extensionElements", "incoming", "outgoing", "textAnnotation", "association", "group", "category",
	"dataObject", "dataObjectReference", "dataStore", "dataStoreReference", "ioSpecification", "property", "dataInput", "dataOutput",
	"dataInputAssociation", "dataOutputAssociation", "inputSet", "outputSet",
}

const (
	evTimer      = "timerEventDefinition"
	evCondition  = "conditionalEventDefinition"
	evMessage    = "messageEventDefinition"
	evSignal     = "signalEventDefinition"
	evError      = "errorEventDefinition"
	evEscalation = "escalationEventDefinition"
	evCompensate = "compensateEventDefinition"
	evTerminate  = "terminateEventDefinition"
	evLink       = "linkEventDefinition"
	evCancel     = "cancelEventDefinition"
	evMultiple   = "several events" // an element with more than one definition
)

// eventDefs lists the event definitions each kind of event may have; "" is an event without one.
var eventDefs = map[string][]string{
	"startEvent":             {"", evMessage, evTimer, evSignal, evCondition, evError, evEscalation},
	"endEvent":               {"", evMessage, evTerminate, evSignal, evError, evEscalation, evCompensate, evCancel},
	"intermediateThrowEvent": {"", evMessage, evSignal, evEscalation, evCompensate, evLink},
	"intermediateCatchEvent": {evCondition, evTimer, evMessage, evSignal, evLink},
	"boundaryEvent":          {evTimer, evError, evMessage, evSignal, evCondition, evEscalation, evCompensate, evCancel},
}

// definitions are the elements next to the processes that events refer to, with the attribute that names them.
var definitions = map[string]string{"message": "name", "signal": "name", "error": "errorCode", "escalation": "escalationCode", "resource": "name"}

// node is one XML element.
type node struct {
	XMLName  xml.Name
	Attrs    []xml.Attr `xml:",any,attr"`
	Children []node     `xml:",any"`
	Text     string     `xml:",chardata"`
}

func (n node) attr(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

func (n node) tag() string {
	if n.XMLName.Space != modelNS {
		return ""
	}
	return n.XMLName.Local
}

func (n node) child(tag string) (node, bool) {
	for _, c := range n.Children {
		if c.tag() == tag {
			return c, true
		}
	}
	return node{}, false
}

// element is one flow element of a process.
type element struct {
	id, name, tag string
	doc           string
	kind          kind
	home          *process
	in, out       []*flow
	defaultFlow   string
	event         string     // event definition, "" when there is none
	timer         node       // timerEventDefinition
	parts         []*element // the events of an element with several
	all           bool       // it waits for all of them
	condition     string
	ref           string // name of the message, signal or link, or code of the error or escalation
	passing       bool   // a boundary event or an event sub-process that does not interrupt
	script        string
	attachedTo    string
	boundary      []*element
	lane          string
	performer     *performer
	decision      string // DMN decision of a business rule task
	result        string // process value that gets its result
	bash          bool   // the script needs bash
	rounds        int    // how often a loop may run, 0 without a limit
	loops         *element
	body          *process // of a sub-process
	calls         string   // process that a call activity runs
	repeat        *node    // loop marker
	many          *many
	adHoc         bool
	forUndo       bool // a compensation handler
	undoes        string
	stage         string // when it is not the ID
	label, clear  string // labels to set and to remove when the step is done
	about         string // what the agent reads about an outcome that leads here
}

// many makes a subtask for each item.
type many struct {
	sequential bool
	count      int
	items      string // the process value with the list
	until      string
}

func (e *element) String() string { return fmt.Sprintf("%s %q", e.tag, e.id) }

// stageID is the stage of a task that is in e.
func (e *element) stageID() string { return cmp.Or(e.stage, e.id) }

func (e *element) title() string { return cmp.Or(e.name, e.id) }

type flow struct {
	id, name, cond string
	from, to       *element
}

type process struct {
	id       string
	owner    *element // the sub-process that p is the body of
	elements map[string]*element
	order    []*element
	undo     map[string]string // compensation handlers by the boundary event that leads to them
}

func parse(raw []byte) ([]*process, error) {
	var root node
	if err := xml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse BPMN: %w", err)
	}
	if root.tag() != "definitions" {
		return nil, fmt.Errorf("not a BPMN 2.0 file: the root is <%s>", root.XMLName.Local)
	}
	refs := map[string]string{}
	for _, c := range root.Children {
		if attr, ok := definitions[c.tag()]; ok {
			refs[c.attr("id")] = c.attr(attr)
		}
	}
	var out []*process
	for _, c := range root.Children {
		if c.tag() != "process" {
			continue
		}
		p, err := parseProcess(c, nil, refs)
		if err != nil {
			return nil, err
		}
		if err := p.simplify(); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errors.New("no process in the file")
	}
	return out, nil
}

func parseProcess(n node, owner *element, refs map[string]string) (*process, error) {
	p := &process{id: n.attr("id"), owner: owner, elements: map[string]*element{}, undo: map[string]string{}}
	var errs []error
	for _, c := range n.Children {
		tag := c.tag()
		if tag == "association" {
			p.undo[c.attr("sourceRef")] = c.attr("targetRef")
		}
		if tag == "" || tag == "sequenceFlow" || tag == "laneSet" || slices.Contains(drawings, tag) || owner != nil && (isMarker(tag) || slices.Contains(performers, tag)) {
			continue
		}
		e, err := parseElement(c, refs)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if p.elements[e.id] != nil {
			errs = append(errs, fmt.Errorf("two elements have the id %q", e.id))
			continue
		}
		p.add(e)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for _, c := range n.Children {
		switch c.tag() {
		case "sequenceFlow":
			errs = append(errs, p.connectNode(c))
		case "laneSet":
			p.lanes(c)
		}
	}
	for _, e := range p.order {
		if e.kind != kindBoundary {
			continue
		}
		if host, ok := p.elements[e.attachedTo]; ok {
			host.boundary = append(host.boundary, e)
		} else {
			errs = append(errs, fmt.Errorf("%s is attached to the unknown element %q", e, e.attachedTo))
		}
	}
	return p, errors.Join(errs...)
}

func (p *process) add(e *element) *element {
	e.home = p
	p.elements[e.id] = e
	p.order = append(p.order, e)
	return e
}

func (p *process) connectNode(c node) error {
	from, to := p.elements[c.attr("sourceRef")], p.elements[c.attr("targetRef")]
	if from == nil || to == nil {
		return fmt.Errorf("sequence flow %q connects an unknown element", c.attr("id"))
	}
	cond := ""
	if text, ok := c.child("conditionExpression"); ok {
		var err error
		if cond, err = condition(text.Text); err != nil {
			return fmt.Errorf("sequence flow %q: %w", c.attr("id"), err)
		}
	}
	f := connect(from, to, cond)
	f.id, f.name = c.attr("id"), c.attr("name")
	return nil
}

func connect(from, to *element, cond string) *flow {
	f := &flow{from: from, to: to, cond: cond}
	from.out = append(from.out, f)
	to.in = append(to.in, f)
	return f
}

// lanes gives every element the name of its innermost lane.
func (p *process) lanes(set node) {
	for _, lane := range set.Children {
		for _, c := range lane.Children {
			switch c.tag() {
			case "flowNodeRef":
				if e := p.elements[strings.TrimSpace(c.Text)]; e != nil {
					e.setLane(lane.attr("name"))
				}
			case "childLaneSet":
				defer p.lanes(c)
			}
		}
	}
}

// setLane names the lane of e and of the steps inside it.
func (e *element) setLane(name string) {
	e.lane = name
	if e.body != nil {
		for _, in := range e.body.order {
			in.setLane(name)
		}
	}
}

func isMarker(tag string) bool {
	return tag == "standardLoopCharacteristics" || tag == "multiInstanceLoopCharacteristics" || tag == "completionCondition"
}

func parseElement(c node, refs map[string]string) (*element, error) {
	tag := c.tag()
	k, ok := kinds[tag]
	e := &element{id: c.attr("id"), name: strings.Join(strings.Fields(c.attr("name")), " "), tag: tag, kind: k, defaultFlow: c.attr("default"), attachedTo: c.attr("attachedToRef"),
		calls: c.attr("calledElement"), forUndo: c.attr("isForCompensation") == "true", adHoc: tag == "adHocSubProcess", all: c.attr("parallelMultiple") == "true", passing: c.attr("cancelActivity") == "false" || c.attr("isInterrupting") == "false"}
	if !ok {
		return nil, fmt.Errorf("%s is not supported", e)
	}
	if e.id == "" {
		return nil, fmt.Errorf("a %s has no id", tag)
	}
	if doc, ok := c.child("documentation"); ok {
		e.doc = strings.TrimSpace(doc.Text)
	}
	for _, ch := range c.Children {
		if err := e.parseChild(ch, refs); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(e.checkEvents(), e.checkScript(c.attr("scriptFormat")), e.readExtensions(c)); err != nil {
		return nil, err
	}
	if e.decision != "" {
		e.kind, k = kindStep, kindStep
	}
	if tag == "receiveTask" {
		e.event, e.ref = evMessage, refs[c.attr("messageRef")]
	}
	if k != kindSub {
		return e, nil
	}
	if c.attr("triggeredByEvent") == "true" {
		e.kind = kindEventSub
	}
	var err error
	if e.body, err = parseProcess(c, e, refs); err != nil || e.performer == nil {
		return e, err
	}
	for _, in := range e.body.order {
		if in.performer == nil {
			in.performer = e.performer
		}
	}
	return e, err
}

func (e *element) parseChild(ch node, refs map[string]string) error {
	switch t := ch.tag(); {
	case t == "completionCondition" && e.adHoc:
		e.condition = strings.TrimSpace(ch.Text)
	case isMarker(t) && e.repeat == nil:
		e.repeat = &ch
	case t == "" || slices.Contains(drawings, t) || e.kind == kindSub && !slices.Contains(performers, t):
	case t == "script" && e.tag == "scriptTask":
		e.script = strings.TrimSpace(ch.Text)
	case t == "activationCondition" && e.kind == kindComplex:
		var err error
		e.condition, err = condition(ch.Text)
		return err
	case slices.Contains(performers, t):
		return e.readPerformer(ch, refs)
	case strings.HasSuffix(t, "EventDefinition"):
		return e.addEvent(ch, refs)
	default:
		return fmt.Errorf("%s: %s is not supported", e, t)
	}
	return nil
}

func (e *element) setEvent(d node, refs map[string]string) (err error) {
	e.event = d.tag()
	switch e.event {
	case evTimer:
		e.timer = d
	case evCondition:
		c, _ := d.child("condition")
		e.condition, err = required(condition(c.Text))
	case evLink:
		e.ref = d.attr("name")
	case evCompensate:
		e.ref = d.attr("activityRef")
	default:
		e.ref = refs[d.attr(strings.TrimSuffix(e.event, "EventDefinition")+"Ref")]
	}
	if err != nil {
		return fmt.Errorf("%s: %w", e, err)
	}
	return nil
}
