// Package github is a unified vertical plugin providing GitHub Issues tracking,
// GitHub Pull Request VCS operations, and GitHub-backed effects on one shared REST client.
package github

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const (
	trackerAdapter      = "github-issues"
	vcsAdapter          = "github"
	eventSourceName     = "github-vcs"
	defaultURL          = "https://api.github.com"
	perPage             = 100
	pollPage            = 30 // small, so that a page of long issues still fits the cache
	defaultPollInterval = 30 * time.Second
	pollOverlap         = time.Minute
)

type plugin struct{}

// Plugin registers GitHub's tracker ("github-issues"), VCS/PR ("github") adapters and the
// "github-vcs" event source that polls pull requests, reviews and failed workflow runs.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "github" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(trackerAdapter, func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		cfg, err := trackerkit.ParseConfig(pc)
		if err != nil {
			return nil, fmt.Errorf("tracker %q config: %w", name, err)
		}
		return NewTracker(name, cfg)
	})
	vcs.RegisterAdapter(r, vcsAdapter, func(name string, cfg vcs.Config) (vcs.VCS, error) {
		return NewVCS(name, cfg)
	})
	r.RegisterDomain(core.Domain{Name: "github", Events: events()})
	registerMappers(r)
	core.RegisterEventSource(r, eventSourceName, NewEventSource)
	core.RegisterEventProducer(r, eventSourceName, func(def core.Definition, envName string, _ map[string]any) []string {
		if vcs.Provider(def.Factory, def.Factory.Environments[envName].VCS).Adapter == vcsAdapter {
			return []string{vcs.EventPROpened, vcs.EventPRPush, vcs.EventPRReviewed, vcs.EventPRMerged, vcs.EventPRUpdated, vcs.EventCIUpdated}
		}
		return nil
	})
	core.RegisterEventProducer(r, trackerAdapter, func(def core.Definition, envName string, _ map[string]any) []string {
		if trackerkit.EnvTrackerAdapter(def, envName) == trackerAdapter {
			return trackerkit.PollEventKinds()
		}
		return nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindTracker, Name: trackerAdapter,
		Summary: "GitHub Issues tracker; stage is a label", ConfigPath: "factory.yaml: trackers.<name>", Doc: trackerDoc})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindVCS, Name: vcsAdapter,
		Summary: "GitHub pull requests, reviews, merges and CI", ConfigPath: "factory.yaml: vcs.<name>", Doc: vcsDoc})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindEventSource, Name: eventSourceName,
		Summary: "Polls GitHub PRs, reviews and failed CI runs", ConfigPath: "factory.yaml: surfaces.<name>.extra", Doc: eventSourceDoc})
	return nil
}

var (
	//go:embed doc_tracker.md
	trackerDoc string
	//go:embed doc_vcs.md
	vcsDoc string
	//go:embed doc_event_source.md
	eventSourceDoc string
)

type pollTarget struct {
	env  string
	vcs  *VCS
	repo core.RepoSpec
}

// EventSource polls every repo of every environment whose VCS uses the "github" adapter.
type EventSource struct {
	PollInterval time.Duration
	targets      []pollTarget
	logf         func(format string, args ...any)
	now          func() time.Time // tests replace the clock that sets the poll window
}

// NewEventSource builds the "github-vcs" source; cfg["poll_interval"] (default 30s) sets the poll
// period. It returns nil when no environment uses a GitHub VCS.
func NewEventSource(def core.Definition, cfg map[string]any) (core.EventSource, error) {
	interval := defaultPollInterval
	if s := trackerkit.Str(cfg["poll_interval"]); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("%s: invalid poll_interval %q", eventSourceName, s)
		}
		interval = d
	}
	envs := make([]string, 0, len(def.Factory.Environments))
	for n := range def.Factory.Environments {
		envs = append(envs, n)
	}
	sort.Strings(envs)
	src := &EventSource{PollInterval: interval, logf: log.Printf, now: time.Now}
	clients := map[string]*VCS{}
	var defaultVCS string
	providers, err := vcs.Providers(def.Factory)
	if err != nil {
		return nil, err
	}
	if len(providers) > 0 {
		names := make([]string, 0, len(providers))
		for n := range providers {
			names = append(names, n)
		}
		sort.Strings(names)
		defaultVCS = names[0]
	}
	for _, envName := range envs {
		env := def.Factory.Environments[envName]
		vcsName := env.VCS
		if vcsName == "" {
			vcsName = defaultVCS
		}
		pc, ok := providers[vcsName]
		if !ok || pc.Adapter != vcsAdapter {
			continue
		}
		vcfg, err := vcs.ParseConfig(pc)
		if err != nil {
			return nil, fmt.Errorf("vcs %q config: %w", vcsName, err)
		}
		v := clients[vcsName]
		if v == nil {
			var err error
			if v, err = NewVCS(vcsName, vcfg); err != nil {
				return nil, err
			}
			clients[vcsName] = v
		}
		hasWrite := false
		for _, repo := range env.Repos {
			if repo.Write {
				hasWrite = true
				break
			}
		}
		if !hasWrite && len(env.Repos) > 1 {
			continue // read-only multi-repo environment (e.g. intake) opens no PRs
		}
		for _, repo := range env.Repos {
			if hasWrite && !repo.Write {
				continue // skip read-only context repos mounted beside the writable repo
			}
			src.targets = append(src.targets, pollTarget{env: envName, vcs: v, repo: repo})
		}
	}
	if len(src.targets) == 0 {
		return nil, nil
	}
	return src, nil
}

func (s *EventSource) Name() string { return eventSourceName }

// Run polls until ctx ends. Each target only reports changes since its last successful poll, and
// the first poll starts from the moment Run began, so history is never replayed.
func (s *EventSource) Run(ctx context.Context, emit func(core.Event) error) error {
	start := s.now().UTC()
	since := make([]time.Time, len(s.targets))
	for i := range since {
		since[i] = start
	}
	logged := make([]string, len(s.targets)) // per target: the last poll error, which is logged once
	t := time.NewTicker(s.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		for i, tg := range s.targets {
			began := s.now().UTC()
			events, err := tg.vcs.PollEvents(ctx, tg.repo, since[i])
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if text := err.Error(); text != logged[i] {
					s.logf("%s: poll %s/%s: %s", eventSourceName, tg.env, tg.repo.Name, text)
					logged[i] = text
				}
			} else {
				logged[i] = ""
			}
			stored := err == nil
			for _, ev := range events {
				ev.Environment = tg.env
				if err := emit(ev); err != nil {
					// Keep the window: the next poll returns this batch again, and event keys dedupe the stored ones.
					s.logf("%s: store %s/%s event %s: %v", eventSourceName, tg.env, tg.repo.Name, ev.Key, err)
					stored = false
					break
				}
			}
			if stored {
				// Overlap the next window to absorb clock skew with GitHub; event keys dedupe the repeats.
				since[i] = began.Add(-pollOverlap)
			}
		}
	}
}
