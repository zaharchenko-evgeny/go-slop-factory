package runtimekit

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed all:assets/skills
var skillAssets embed.FS

const embeddedSkillsRoot = "assets/skills"

// EmbeddedSkillFiles returns every embedded skill file keyed by its path under the skills root,
// for example "factory-setup/SKILL.md".
func EmbeddedSkillFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(skillAssets, embeddedSkillsRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := skillAssets.ReadFile(p)
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(p, embeddedSkillsRoot+"/")] = data
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read embedded skills: %w", err)
	}
	return out, nil
}
