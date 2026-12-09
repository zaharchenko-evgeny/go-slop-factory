package youtrack

import (
	_ "embed"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

type plugin struct{}

// Plugin registers the "youtrack" tracker adapter.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "tracker-youtrack" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(adapter, func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		cfg, err := trackerkit.ParseConfig(pc)
		if err != nil {
			return nil, fmt.Errorf("tracker %q config: %w", name, err)
		}
		return New(name, cfg)
	})
	r.RegisterDomain(core.Domain{Name: "youtrack", Events: events()})
	core.RegisterEventProducer(r, adapter, func(def core.Definition, envName string, _ map[string]any) []string {
		if trackerkit.EnvTrackerAdapter(def, envName) == adapter {
			return trackerkit.PollEventKinds()
		}
		return nil
	})
	for _, domain := range []string{core.DomainCore, trackerkit.DomainName, "youtrack"} {
		triggerkit.Register(r, domain, adapter, mapTrigger)
	}
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindTracker, Name: adapter,
		Summary: "YouTrack issues tracker; stage is a tag", ConfigPath: "factory.yaml: trackers.<name>", Doc: doc})
	return nil
}

//go:embed doc.md
var doc string
