package triggerkit

import (
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Node holds the node keys this kit owns.
type Node struct {
	Schedule string `yaml:"schedule,omitempty"`
	Timezone string `yaml:"timezone,omitempty"`
	Webhook  string `yaml:"webhook,omitempty"`
}

// OfNode decodes the schedule, timezone and webhook keys of a workflow node.
func OfNode(spec core.NodeSpec) (Node, error) {
	var n Node
	if err := spec.Decode(&n); err != nil {
		return Node{}, err
	}
	return n, nil
}

// Taskless reports whether runs of the node start without a task.
func (n Node) Taskless() bool { return n.Schedule != "" || n.Webhook != "" }

// nodePlan validates the node's keys and returns the start triggers they declare.
func nodePlan(def core.Definition, name string, spec core.NodeSpec) (core.NodePlan, error) {
	n, err := OfNode(spec)
	if err != nil {
		return core.NodePlan{}, err
	}
	var plan core.NodePlan
	if n.Schedule != "" {
		if _, err := ParseSchedule(n.Schedule, n.Timezone); err != nil {
			return plan, err
		}
		plan.Triggers = append(plan.Triggers, core.NodeTrigger{Suffix: "schedule", On: []string{core.EventScheduleTick},
			When:  fmt.Sprintf(`event.node == %q`, name),
			Probe: map[string]any{"node": name, "schedule": n.Schedule}})
	} else if n.Timezone != "" {
		if _, err := time.LoadLocation(n.Timezone); err != nil {
			return plan, fmt.Errorf("invalid timezone %q: %w", n.Timezone, err)
		}
	}
	if n.Webhook != "" {
		hooks, err := Webhooks(def)
		if err != nil {
			return plan, err
		}
		if _, ok := hooks[n.Webhook]; !ok {
			return plan, fmt.Errorf("unknown webhook %q", n.Webhook)
		}
		plan.Triggers = append(plan.Triggers, core.NodeTrigger{Suffix: "webhook", On: []string{EventWebhook},
			When:  fmt.Sprintf("event.webhook == %q", n.Webhook),
			Probe: map[string]any{"webhook": n.Webhook}})
	}
	return plan, nil
}
