package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// PinDefinition returns def as a copy of its present version in the state directory, so that a factory
// keeps to one version while the files of the definition change. A copy is returned as it is, also one
// that a deploy made.
func PinDefinition(ctx context.Context, reg *core.Registry, def core.Definition) (core.Definition, error) {
	if def.Version != "" {
		return def, nil
	}
	return loadVersion(reg, def, func(root string) (string, error) {
		return runtimekit.SnapshotDefinition(ctx, def, root, dataPaths(def))
	})
}

// FollowDefinition returns a copy of the definition as a branch of its origin has it now.
func FollowDefinition(ctx context.Context, reg *core.Registry, def core.Definition, branch string) (core.Definition, error) {
	return loadVersion(reg, def, func(root string) (string, error) {
		return runtimekit.FollowDefinition(ctx, def, branch, root, dataPaths(def))
	})
}

// VersionID identifies the present content of def: the name that its copy gets or has.
func VersionID(ctx context.Context, def core.Definition) (string, error) {
	if def.Version != "" {
		return filepath.Base(def.Dir), nil
	}
	tmp, err := os.MkdirTemp("", "factory-version-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	dir, err := runtimekit.SnapshotDefinition(ctx, def, tmp, dataPaths(def))
	return filepath.Base(dir), err
}

// LastDefinition returns the version that the daemon of the definition in dir runs, or ran last, also
// when the files in dir are broken by now. ok is false when none ran here, and for a copy, which names
// its own version.
func LastDefinition(reg *core.Registry, dir string) (def core.Definition, running, ok bool) {
	dir, err := filepath.Abs(definitionDir(dir))
	if err != nil {
		return def, false, false
	}
	if _, err := os.Stat(filepath.Join(dir, core.VersionFile)); err == nil {
		return def, false, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "factory.yaml"))
	if err != nil {
		return def, false, false
	}
	m := factoryName.FindSubmatch(raw)
	if m == nil {
		return def, false, false
	}
	sd, err := statekit.NewStateDir(string(m[1]))
	if err != nil {
		return def, false, false
	}
	ran, err := sd.ReadVersion()
	if err != nil || ran.Dir == "" {
		return def, false, false
	}
	if owner, err := sd.ReadOwner(); err != nil || owner != statekit.OwnerID(dir) {
		return def, false, false
	}
	def, err = LoadDefinition(reg, ran.Dir)
	_, running = sd.ReadLockPID()
	return def, running, err == nil
}

// factoryName finds the name in a factory.yaml that may not parse.
var factoryName = regexp.MustCompile(`(?m)^name:\s*["']?([^"'\s#]+)`)

func loadVersion(reg *core.Registry, def core.Definition, copyTo func(root string) (string, error)) (core.Definition, error) {
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return core.Definition{}, err
	}
	root, err := filepath.Abs(sd.DefinitionsDir())
	if err != nil {
		return core.Definition{}, err
	}
	dir, err := copyTo(root)
	if err != nil {
		return core.Definition{}, fmt.Errorf("take a version of the definition: %w", err)
	}
	next, err := LoadDefinition(reg, dir)
	if err != nil {
		return core.Definition{}, fmt.Errorf("version %s: %w", filepath.Base(dir), err)
	}
	keep := []string{dir, def.Dir}
	if ran, err := sd.ReadVersion(); err == nil {
		keep = append(keep, ran.Dir)
	}
	if deployed, err := sd.Deployed(); err == nil {
		keep = append(keep, deployed)
	}
	_ = runtimekit.PruneVersions(root, keep...) // what stays is only disk space, and the next call tries again
	return next, nil
}

// dataPaths are the places in def that hold tasks, state or checkouts instead of the definition.
func dataPaths(def core.Definition) []string {
	var out []string
	add := func(cfg map[string]any, key string) {
		p, _ := cfg[key].(string)
		if p == "" {
			return
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(def.HomeDir(), p)
		}
		out = append(out, p)
	}
	for _, t := range def.Factory.Trackers {
		add(t.Config, "path")
	}
	for _, s := range def.Factory.Surfaces {
		add(s.Config, "worktree_root")
	}
	if base, err := statekit.BaseDir(); err == nil {
		if base, err = filepath.Abs(base); err == nil {
			out = append(out, base)
		}
	}
	return out
}
