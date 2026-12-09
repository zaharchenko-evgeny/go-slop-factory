package runtimekit

import (
	"fmt"
	"io/fs"
	"strings"

	slopfactory "github.com/zaharchenko-evgeny/go-slop-factory"
)

const defaultNodeSkill = "factory-step"

// EmbeddedSkillFiles returns every embedded skill file keyed by its path under the skills root,
// for example "factory-setup/SKILL.md".
func EmbeddedSkillFiles() (map[string][]byte, error) {
	root, err := slopfactory.SkillsFS()
	if err != nil {
		return nil, fmt.Errorf("open embedded skills: %w", err)
	}
	out := map[string][]byte{}
	err = fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(root, p)
		if err != nil {
			return err
		}
		out[p] = data
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read embedded skills: %w", err)
	}
	return out, nil
}

// NodeEmbeddedSkillFiles returns the embedded skills installed into every factory node by default
// (factory-step), keyed by its path under the skills root.
func NodeEmbeddedSkillFiles() (map[string][]byte, error) {
	all, err := EmbeddedSkillFiles()
	if err != nil {
		return nil, err
	}
	prefix := defaultNodeSkill + "/"
	out := map[string][]byte{}
	for k, v := range all {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}
