// Package triggerkit owns what starts a workflow node besides its `on` events: the schedule
// grammar, the inbound webhooks and the mapper slot that turns workflow events into a surface's
// native triggers.
package triggerkit

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// Plugin registers the triggers domain: the node keys schedule, timezone and webhook and the
// factory.yaml `webhooks` section.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "triggerkit" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:     "triggers",
		Sections: []string{SectionWebhooks},
		NodeKeys: []string{"schedule", "timezone", "webhook"},
		Events: []core.EventSpec{{Kind: EventWebhook, Description: "an inbound webhook delivery", Taskless: true,
			Data: map[string]string{"webhook": "webhook name", "payload": "the JSON body"}}},
		Node: nodePlan,
	})
	return nil
}
