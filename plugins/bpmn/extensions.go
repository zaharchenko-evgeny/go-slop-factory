package bpmn

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// performer is who the diagram says does a step: a group, logins, or a process value with logins.
type performer struct {
	group  string
	logins []string
	state  string
}

// performers are the BPMN elements that name who does a step.
var performers = []string{"potentialOwner", "humanPerformer", "performer", "resourceRole"}

// extension is an attribute that another engine adds to an element, such as camunda:assignee, or the same
// attribute of an element in extensionElements, which is where Zeebe has it.
func (n node) extension(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name && a.Name.Space != "" {
			return strings.TrimSpace(a.Value)
		}
	}
	ext, _ := n.child("extensionElements")
	for _, c := range ext.Children {
		if v := c.attr(name); v != "" && c.tag() == "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// readExtensions takes what modelers write where BPMN itself has no place for it: people and decisions.
func (e *element) readExtensions(c node) error {
	e.decision = c.extension("decisionRef")
	if e.decision == "" {
		e.decision = c.extension("decisionId")
	}
	e.result = c.extension("resultVariable")
	if e.decision != "" && e.tag != "businessRuleTask" {
		return fmt.Errorf("%s: only a business rule task can make a decision", e)
	}
	for _, attr := range []string{"candidateGroups", "candidateUsers", "assignee"} {
		text := c.extension(attr)
		if text == "" {
			continue
		}
		if attr != "candidateGroups" {
			text = "user(" + text + ")"
		}
		if err := e.performedBy(text); err != nil {
			return err
		}
	}
	return nil
}

var (
	assignment = regexp.MustCompile(`^(user|group)\s*\((.*)\)$`)
	statePath  = regexp.MustCompile(`^(?:\$|=)?\s*state\.([A-Za-z_][A-Za-z0-9_]*)$`)
)

// readPerformer takes the group of a potentialOwner and its kin: the name of a resource of the file, or an
// expression.
func (e *element) readPerformer(c node, refs map[string]string) error {
	if ref, ok := c.child("resourceRef"); ok {
		name := refs[strings.TrimSpace(ref.Text)]
		if name == "" {
			return fmt.Errorf("%s: the file has no resource %q with a name", e, strings.TrimSpace(ref.Text))
		}
		return e.performedBy(name)
	}
	assigned, _ := c.child("resourceAssignmentExpression")
	expr, ok := assigned.child("formalExpression")
	if !ok {
		expr, _ = assigned.child("expression")
	}
	return e.performedBy(expr.Text)
}

// performedBy reads `name` or `group(name)` of a group of factory.yaml, `user(alice, bob)`, or
// `user(state.owner)` for the people in a process value.
func (e *element) performedBy(text string) error {
	text = strings.TrimSpace(text)
	who := performer{group: text}
	if m := assignment.FindStringSubmatch(text); m != nil {
		text = strings.TrimSpace(m[2])
		who = performer{group: text}
		if m[1] == "user" {
			who = performer{}
			if state := statePath.FindStringSubmatch(text); state != nil {
				who.state = state[1]
			} else {
				for _, login := range strings.Split(text, ",") {
					who.logins = append(who.logins, strings.TrimSpace(login))
				}
			}
		}
	}
	switch {
	case text == "":
		return fmt.Errorf("%s: say who performs it: a group of factory.yaml, user(<login>) or user(state.<key>)", e)
	case strings.ContainsAny(text, "${}=") && who.state == "":
		return fmt.Errorf("%s: %q does not name who performs it: write a group of factory.yaml, user(<login>) or user(state.<key>)", e, text)
	case strings.ContainsAny(who.group, ",()"):
		return fmt.Errorf("%s: %q is more than one performer: make it one group of factory.yaml", e, text)
	case slices.Contains(who.logins, ""):
		return fmt.Errorf("%s: %q has an empty login", e, text)
	case e.performer != nil:
		return fmt.Errorf("%s: several performers are named: make them one group of factory.yaml", e)
	}
	e.performer = &who
	return nil
}

// groupName is the group of factory.yaml that stands for p.
func (p performer) groupName() string {
	switch {
	case p.state != "":
		return "people-of-" + p.state
	case len(p.logins) > 0:
		return "user-" + strings.Join(p.logins, "-")
	}
	return p.group
}

// shells are the script formats that run as they are. Any other interpreter can be called from a script.
var shells = []string{"", "sh", "shell", "bash", "text/x-sh", "text/x-shellscript", "application/x-sh", "application/x-shellscript"}

func (e *element) checkScript(format string) error {
	if !slices.Contains(shells, strings.ToLower(strings.TrimSpace(format))) {
		return fmt.Errorf("%s: scriptFormat %q does not run here: make it bash and call the interpreter in the script, as in python3 - <<'END'", e, format)
	}
	e.bash = strings.EqualFold(strings.TrimSpace(format), "bash")
	return nil
}

// addEvent adds an event definition. An element with several of them keeps each as a part.
func (e *element) addEvent(d node, refs map[string]string) error {
	part := &element{id: e.id, name: e.name, tag: e.tag, kind: e.kind, passing: e.passing}
	if err := part.setEvent(d, refs); err != nil {
		return err
	}
	if e.event == "" {
		e.event, e.timer, e.condition, e.ref = part.event, part.timer, part.condition, part.ref
		return nil
	}
	if len(e.parts) == 0 {
		first := *e
		e.parts = []*element{&first}
		e.event = evMultiple
	}
	e.parts = append(e.parts, part)
	return nil
}

// events are the single events of e.
func (e *element) events() []*element {
	if len(e.parts) > 0 {
		return e.parts
	}
	return []*element{e}
}

func (e *element) checkEvents() error {
	allowed, isEvent := eventDefs[e.tag]
	if !isEvent {
		return nil
	}
	for _, p := range e.events() {
		switch {
		case !slices.Contains(allowed, p.event) && p.event == "":
			return fmt.Errorf("%s needs one of: %s", e, strings.Join(allowed, ", "))
		case !slices.Contains(allowed, p.event):
			return fmt.Errorf("%s: %s is not supported", e, p.event)
		case len(e.parts) == 0:
		case (e.kind == kindStep || e.kind == kindEnd) && p.event != evMessage && p.event != evSignal:
			return fmt.Errorf("%s: only messages and signals can be sent together, not %s: draw it as an event of its own", e, p.event)
		case p.event == evTimer && strings.HasPrefix(cycleOf(p), "R"):
			return fmt.Errorf("%s: a timer that repeats needs an event of its own", e)
		case e.kind != kindStep && e.kind != kindEnd && !waits(p.event):
			return fmt.Errorf("%s: a task cannot wait for %s together with other events: draw it as an event of its own", e, p.event)
		}
	}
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

func required(text string, err error) (string, error) {
	if err == nil && text == "" {
		err = errors.New("the condition is empty")
	}
	return text, err
}

// message is the name of the message that e sends, "" when it sends none or has no name for it.
func (e *element) message() string {
	for _, p := range e.events() {
		if p.event == evMessage || p.event == "" {
			return p.ref
		}
	}
	return ""
}
