package air

import (
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// Trigger is one entry of an Air automation's triggers[] (SCHEDULED, WEBHOOK or EVENT).
type Trigger struct {
	TriggerType    string            `json:"triggerType"`
	CronExpression string            `json:"cronExpression,omitempty"`
	Timezone       string            `json:"timezone,omitempty"`
	Source         string            `json:"source,omitempty"`
	EventType      string            `json:"eventType,omitempty"`
	Filters        map[string]string `json:"filters,omitempty"`
}

// wire converts native triggers to Air's EVENT triggers.
func wire(natives []triggerkit.Native) []Trigger {
	out := make([]Trigger, len(natives))
	for i, n := range natives {
		out[i] = Trigger{TriggerType: "EVENT", Source: n.Source, EventType: n.Type, Filters: n.Filters}
	}
	return out
}

// nodeTriggers compiles the start triggers of one node in one environment. An event with no Air
// trigger comes back as a plan note that carries its placement.
func (s *Surface) nodeTriggers(cw *core.CompiledWorkflow, envName, nodeName, autoName string, node core.NodeSpec) ([]Trigger, []core.PlanItem, error) {
	keys, err := triggerkit.OfNode(node)
	if err != nil {
		return nil, nil, fmt.Errorf("node %q: %w", nodeName, err)
	}
	var out []Trigger
	var notes []core.PlanItem
	webhook := keys.Webhook != ""
	for _, ev := range node.On {
		switch ev {
		case triggerkit.EventWebhook:
			webhook = true
			continue
		case core.EventScheduleTick:
			continue // served by the node's schedule
		}
		trigs, ok := s.mapEvent(cw.Definition, envName, node, ev)
		if !ok {
			verdict, detail := s.bridgedOrNot(cw, ev)
			notes = append(notes, core.PlanItem{Action: "noop", Kind: "trigger", Name: autoName,
				Detail: fmt.Sprintf("event %q is %s: %s", ev, verdict, detail)})
			continue
		}
		out = append(out, trigs...)
	}
	if keys.Schedule != "" {
		t, err := scheduled(keys.Schedule, keys.Timezone)
		if err != nil {
			return nil, nil, fmt.Errorf("node %q: %w", nodeName, err)
		}
		out = append(out, t)
	}
	if webhook {
		out = append(out, Trigger{TriggerType: "WEBHOOK"})
	}
	return out, notes, nil
}

// scheduled builds a SCHEDULED trigger; Air accepts both 5-field cron and "interval: <m> <h> <d>" as-is.
func scheduled(schedule, tz string) (Trigger, error) {
	if _, err := triggerkit.ParseSchedule(schedule, tz); err != nil {
		return Trigger{}, err
	}
	if tz == "" {
		tz = "UTC"
	}
	return Trigger{TriggerType: "SCHEDULED", CronExpression: strings.TrimSpace(schedule), Timezone: tz}, nil
}

// chainTrigger fires when the upstream automation finishes.
func chainTrigger(upstreamID string) Trigger {
	return Trigger{TriggerType: "EVENT", Source: "automation", EventType: "automation.finished",
		Filters: map[string]string{"automation_id": upstreamID}}
}
