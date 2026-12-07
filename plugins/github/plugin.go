// Package github is a unified vertical plugin providing GitHub Issues tracking,
// GitHub Pull Request VCS operations, and GitHub-backed effects on one shared REST client.
package github

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const (
	trackerAdapter = "github-issues"
	vcsAdapter     = "github"
	defaultURL     = "https://api.github.com"
	perPage        = 100
)

type plugin struct{}

// Plugin registers GitHub's tracker ("github-issues") and VCS/PR ("github") adapters.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "github" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(trackerAdapter, func(name string, cfg core.TrackerConfig) (core.Tracker, error) {
		return NewTracker(name, cfg)
	})
	r.RegisterVCS(vcsAdapter, func(name string, cfg core.VCSConfig) (core.VCS, error) {
		return NewVCS(name, cfg)
	})
	return nil
}
