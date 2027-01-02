// Package plugins bundles every built-in plugin of the factory.
package plugins

import (
	"errors"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/ask"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/bpmn"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/dmn"
	evalharbor "github.com/zaharchenko-evgeny/go-slop-factory/plugins/eval/harbor"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/execplugin"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/github"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/localgit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs"
	logair "github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs/air"
	logjsonl "github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs/jsonl"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/markdown"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/decisions"
	obsjsonl "github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/jsonl"
	obsotel "github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/otel"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/slack"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/sqlite"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/state"
	surfaceair "github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/air"
	surfacekubernetes "github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/kubernetes"
	surfacelocal "github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/local"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	triggercron "github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggers/cron"
	triggerwebhook "github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggers/webhook"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/webhook"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/youtrack"
)

// All returns every built-in plugin. Registration order does not matter.
func All() []core.Plugin {
	return []core.Plugin{
		trackerkit.Plugin(), triggerkit.Plugin(), vcs.Plugin(), logs.Plugin(), evalkit.Plugin(), observerkit.Plugin(), runtimekit.Plugin(),
		github.Plugin(), youtrack.Plugin(), markdown.Plugin(), sqlite.Plugin(), none.Plugin(), localgit.Plugin(),
		agents.Plugin(), notifications.Plugin(), ask.Plugin(), state.Plugin(), processkit.Plugin(), groupkit.Plugin(), bpmn.Plugin(), dmn.Plugin(), slack.Plugin(), webhook.Plugin(), execplugin.Plugin(), logjsonl.Plugin(), logair.Plugin(),
		obsotel.Plugin(), obsjsonl.Plugin(), decisions.Plugin(), evalharbor.Plugin(),
		triggercron.Plugin(), triggerwebhook.Plugin(),
		executors.Plugin(), surfacelocal.Plugin(), surfaceair.Plugin(), surfacekubernetes.Plugin(),
	}
}

// RegisterAll registers every built-in plugin into r and reports all failures.
func RegisterAll(r *core.Registry) error {
	var errs []error
	for _, p := range All() {
		errs = append(errs, r.Register(p))
	}
	return errors.Join(errs...)
}
