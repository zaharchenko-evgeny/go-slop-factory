package runtimekit

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EngineSpec pins the engine build a definition runs: the factory binary and the repository whose
// release publishes it.
type EngineSpec struct {
	Version string `yaml:"version" json:"version"`
	Repo    string `yaml:"repo,omitempty" json:"repo,omitempty"`
}

var (
	engineVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	engineRepo    = regexp.MustCompile(`^([A-Za-z0-9._-]+/)?[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
)

// UnmarshalYAML accepts the short form `engine: "0.2.0"` and the object form
// `engine: {version, repo}`, and rejects a version or repository that is not a release one.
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
	if e.Version != "" && !engineVersion.MatchString(e.Version) {
		return fmt.Errorf("version %q is not a release version like \"0.2.0\"", e.Version)
	}
	if e.Repo != "" && !engineRepo.MatchString(e.Repo) {
		return fmt.Errorf("repo %q must be <owner>/<name>, optionally prefixed with github.com/", e.Repo)
	}
	return nil
}

// Owner is the GitHub owner of Repo, lowercased for an image reference; empty when Repo is unset.
func (e EngineSpec) Owner() string {
	r := strings.TrimPrefix(strings.TrimPrefix(e.Repo, "https://"), "github.com/")
	owner, _, _ := strings.Cut(r, "/")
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
