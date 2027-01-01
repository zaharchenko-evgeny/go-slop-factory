package bpmn

import (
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
	kindWait             // waits for a condition or a time
	kindExclusive
	kindParallel
	kindStart
	kindEnd
	kindBoundary
)

// kinds maps the supported flow elements. An element that is not here fails the load.
var kinds = map[string]kind{
	"task": kindNode, "serviceTask": kindNode, "scriptTask": kindNode, "businessRuleTask": kindNode,
	"userTask": kindUser, "manualTask": kindUser,
	"sendTask": kindStep, "intermediateThrowEvent": kindStep,
	"intermediateCatchEvent": kindWait,
	"exclusiveGateway":       kindExclusive, "parallelGateway": kindParallel,
	"startEvent": kindStart, "endEvent": kindEnd, "boundaryEvent": kindBoundary,
}

// drawings carry no behavior: notes, pictures and data shown for the reader.
var drawings = []string{
	"documentation", "extensionElements", "incoming", "outgoing", "textAnnotation", "association", "group", "category",
	"dataObject", "dataObjectReference", "dataStore", "dataStoreReference", "ioSpecification", "property", "dataInput", "dataOutput",
	"dataInputAssociation", "dataOutputAssociation", "inputSet", "outputSet",
}

// eventDefs lists the event definitions each kind of event may have; "" is an event without one.
var eventDefs = map[string][]string{
	"startEvent":             {"", "messageEventDefinition", "timerEventDefinition"},
	"endEvent":               {"", "messageEventDefinition", "terminateEventDefinition"},
	"intermediateThrowEvent": {"", "messageEventDefinition"},
	"intermediateCatchEvent": {"conditionalEventDefinition", "timerEventDefinition"},
	"boundaryEvent":          {"timerEventDefinition", "errorEventDefinition"},
}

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
	kind          kind
	in, out       []*flow
	defaultFlow   string
	event         string // event definition, "" when there is none
	timer         node   // timerEventDefinition
	condition     string
	message       string // name of the message a start event waits for
	errorCode     string
	script        string
	attachedTo    string
	boundary      []*element
	lane          string
}

func (e *element) String() string { return fmt.Sprintf("%s %q", e.tag, e.id) }

type flow struct {
	id, cond string
	from, to *element
}

type process struct {
	elements map[string]*element
	order    []*element
}

// refs are the names that events refer to, by ID.
type refs struct{ messages, errorCodes map[string]string }

func parse(raw []byte) ([]*process, error) {
	var root node
	if err := xml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse BPMN: %w", err)
	}
	if root.tag() != "definitions" {
		return nil, fmt.Errorf("not a BPMN 2.0 file: the root is <%s>", root.XMLName.Local)
	}
	rf := refs{messages: map[string]string{}, errorCodes: map[string]string{}}
	for _, c := range root.Children {
		switch c.tag() {
		case "message":
			rf.messages[c.attr("id")] = c.attr("name")
		case "error":
			rf.errorCodes[c.attr("id")] = c.attr("errorCode")
		case "collaboration":
			if _, ok := c.child("messageFlow"); ok {
				return nil, errors.New("message flows between pools are not supported: start the other process with task.create")
			}
		}
	}
	var out []*process
	for _, c := range root.Children {
		if c.tag() != "process" {
			continue
		}
		p, err := parseProcess(c, rf)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errors.New("no process in the file")
	}
	return out, nil
}

func parseProcess(n node, rf refs) (*process, error) {
	p := &process{elements: map[string]*element{}}
	var errs []error
	for _, c := range n.Children {
		tag := c.tag()
		if tag == "" || tag == "sequenceFlow" || tag == "laneSet" || slices.Contains(drawings, tag) {
			continue
		}
		e, err := parseElement(c, rf)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if p.elements[e.id] != nil {
			errs = append(errs, fmt.Errorf("two elements have the id %q", e.id))
			continue
		}
		p.elements[e.id] = e
		p.order = append(p.order, e)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for _, c := range n.Children {
		switch c.tag() {
		case "sequenceFlow":
			errs = append(errs, p.connect(c))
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

func (p *process) connect(c node) error {
	f := &flow{id: c.attr("id"), from: p.elements[c.attr("sourceRef")], to: p.elements[c.attr("targetRef")]}
	if f.from == nil || f.to == nil {
		return fmt.Errorf("sequence flow %q connects an unknown element", f.id)
	}
	if cond, ok := c.child("conditionExpression"); ok {
		var err error
		if f.cond, err = condition(cond.Text); err != nil {
			return fmt.Errorf("sequence flow %q: %w", f.id, err)
		}
	}
	f.from.out = append(f.from.out, f)
	f.to.in = append(f.to.in, f)
	return nil
}

// condition refuses the expression syntax of other engines, which CEL would report as a syntax error.
func condition(text string) (string, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "=") || strings.HasPrefix(text, "${") {
		return "", fmt.Errorf("condition %q is FEEL or JUEL: write it in CEL, as in workflow.yaml", text)
	}
	return text, nil
}

// lanes gives every element the name of its innermost lane.
func (p *process) lanes(set node) {
	for _, lane := range set.Children {
		for _, c := range lane.Children {
			switch c.tag() {
			case "flowNodeRef":
				if e := p.elements[strings.TrimSpace(c.Text)]; e != nil {
					e.lane = lane.attr("name")
				}
			case "childLaneSet":
				defer p.lanes(c)
			}
		}
	}
}

func parseElement(c node, rf refs) (*element, error) {
	tag := c.tag()
	k, ok := kinds[tag]
	e := &element{id: c.attr("id"), name: c.attr("name"), tag: tag, kind: k, defaultFlow: c.attr("default"), attachedTo: c.attr("attachedToRef")}
	if !ok {
		return nil, fmt.Errorf("%s is not supported", e)
	}
	if e.id == "" {
		return nil, fmt.Errorf("a %s has no id", tag)
	}
	for _, ch := range c.Children {
		switch t := ch.tag(); {
		case t == "" || slices.Contains(drawings, t):
		case t == "script" && tag == "scriptTask":
			e.script = strings.TrimSpace(ch.Text)
		case strings.HasSuffix(t, "EventDefinition") && e.event == "":
			if err := e.setEvent(ch, rf); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%s: %s is not supported", e, t)
		}
	}
	if allowed, isEvent := eventDefs[tag]; isEvent && !slices.Contains(allowed, e.event) {
		if e.event == "" {
			return nil, fmt.Errorf("%s needs one of: %s", e, strings.Join(allowed, ", "))
		}
		return nil, fmt.Errorf("%s: %s is not supported", e, e.event)
	}
	if c.attr("isForCompensation") == "true" {
		return nil, fmt.Errorf("%s: compensation is not supported", e)
	}
	if c.attr("cancelActivity") == "false" {
		return nil, fmt.Errorf("%s: a non-interrupting boundary event is not supported", e)
	}
	return e, nil
}

func (e *element) setEvent(d node, rf refs) (err error) {
	e.event = d.tag()
	switch e.event {
	case "timerEventDefinition":
		e.timer = d
	case "conditionalEventDefinition":
		c, _ := d.child("condition")
		if e.condition, err = condition(c.Text); err == nil && e.condition == "" {
			err = errors.New("the condition is empty")
		}
	case "messageEventDefinition":
		e.message = rf.messages[d.attr("messageRef")]
	case "errorEventDefinition":
		e.errorCode = rf.errorCodes[d.attr("errorRef")]
	}
	if err != nil {
		return fmt.Errorf("%s: %w", e, err)
	}
	return nil
}
