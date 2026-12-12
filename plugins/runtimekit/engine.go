package runtimekit

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// DefaultEngineRepo publishes the engine releases: the engine's own repository. A pin that names
// only a version takes its release image and downloads from here.
const DefaultEngineRepo = "zaharchenko-evgeny/go-slop-factory"

// EngineSpec pins the engine build a definition runs: the factory binary and the repository whose
// release publishes it.
type EngineSpec struct {
	Version string `yaml:"version" json:"version"`
	Repo    string `yaml:"repo,omitempty" json:"repo,omitempty"`
}

var (
	engineVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	engineRepo    = regexp.MustCompile(`^(github\.com/)?[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
)

// UnmarshalYAML accepts the short form `engine: "0.2.0"` and the object form
// `engine: {version, repo}`, and rejects a version or repository that is not a release one. A pin
// without a repo takes DefaultEngineRepo.
func (e *EngineSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*e = EngineSpec{}
		if err := node.Decode(&e.Version); err != nil {
			return err
		}
	} else {
		type plain EngineSpec
		var p plain
		if err := node.Decode(&p); err != nil {
			return err
		}
		*e = EngineSpec(p)
	}
	if e.Version == "" {
		return fmt.Errorf("engine.version is required: pin a release version like \"0.2.0\"")
	}
	if !engineVersion.MatchString(e.Version) {
		return fmt.Errorf("version %q is not a release version like \"0.2.0\"", e.Version)
	}
	if e.Repo != "" && !engineRepo.MatchString(e.Repo) {
		return fmt.Errorf("repo %q must be <owner>/<name>, optionally prefixed with github.com/", e.Repo)
	}
	if e.Repo == "" {
		e.Repo = DefaultEngineRepo
	}
	return nil
}

// Owner is the GitHub owner of Repo, lowercased for an image reference.
func (e EngineSpec) Owner() string {
	owner, _, _ := strings.Cut(strings.TrimPrefix(e.Repo, "github.com/"), "/")
	return strings.ToLower(owner)
}

// Image is the orchestrator image of the pinned engine, ghcr.io/<owner>/factory:<version>; empty
// when Version or Repo is unset.
func (e EngineSpec) Image() string {
	if e.Version == "" || e.Owner() == "" {
		return ""
	}
	return "ghcr.io/" + e.Owner() + "/factory:" + e.Version
}

// EngineOf returns the engine section of fc, the build the definition pins. A definition without
// the section returns the zero spec.
func EngineOf(fc core.FactoryConfig) (EngineSpec, error) {
	var e EngineSpec
	if _, err := fc.Section(SectionEngine, &e); err != nil {
		return EngineSpec{}, err
	}
	return e, nil
}

// EngineDownloadHosts lists the hosts a run needs to download the pinned engine's release assets:
// github.com serves the release and redirects the asset to release-assets.githubusercontent.com.
// Empty when the definition pins no engine.
func EngineDownloadHosts(def core.Definition) []string {
	spec, err := EngineOf(def.Factory)
	if err != nil || spec.Version == "" {
		return nil
	}
	return []string{"github.com", "release-assets.githubusercontent.com"}
}
