package air

import (
	"fmt"
	"slices"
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

// nodeTriggers builds the start triggers of one node in one environment from the trigger plan. A
// kind with no Air trigger comes back as a plan note that carries its placement.
func (s *Surface) nodeTriggers(cw *core.CompiledWorkflow, envName, nodeName, autoName string) ([]Trigger, []core.PlanItem, error) {
	var out []Trigger
	var kinds []string
	for _, t := range cw.TriggersOf(nodeName) {
		for _, kind := range t.Kinds {
			r, err := s.serve(cw, envName, t, kind)
			if err != nil {
				return nil, nil, fmt.Errorf("node %q: %w", nodeName, err)
			}
			out = append(out, r.triggers...)
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
	}
	var notes []core.PlanItem
	for _, kind := range kinds {
		// schedule.tick reaches every task through the reconcile pass; it needs no note
		if r := s.placeSite(cw, envName, nodeName, kind); r.verdict != core.VerdictNative && kind != core.EventScheduleTick {
			notes = append(notes, core.PlanItem{Action: "noop", Kind: "trigger", Name: autoName,
				Detail: fmt.Sprintf("event %q is %s: %s", kind, r.verdict, r.detail)})
		}
	}
	return webhookLast(out), notes, nil
}

// upstreamAutomations names the automations of the nodes that the `after:` triggers of nodeName wait for.
func upstreamAutomations(cw *core.CompiledWorkflow, prefix, nodeName, envName string) []string {
	var out []string
	for _, t := range cw.TriggersOf(nodeName) {
		for _, up := range t.Upstream {
			out = append(out, fmt.Sprintf("%s%s@%s", prefix, up, envName))
		}
	}
	return out
}

// webhookLast keeps one WEBHOOK trigger, after the others.
func webhookLast(trigs []Trigger) []Trigger {
	var out []Trigger
	hook := false
	for _, t := range trigs {
		if t.TriggerType == "WEBHOOK" {
			hook = true
			continue
		}
		out = append(out, t)
	}
	if hook {
		out = append(out, Trigger{TriggerType: "WEBHOOK"})
	}
	return out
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
