package local

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// preparePromptAndSkills materializes role skills, writes the generated per-run factory-node skill,
// and renders the role prompt.
func (d *driver) preparePromptAndSkills(meta runtimekit.RunMeta, roleName string, facts core.Facts, ws runtimekit.Workspace, branch string) (string, error) {
	var prompt string
	if roleName != "" {
		if _, err := runtimekit.MaterializeSkills(d.def, roleName, d.sd.SkillsCacheDir(), ws.SkillsDir, d.embedded); err != nil {
			return "", fmt.Errorf("materialize skills: %w", err)
		}
		envSpec := d.def.Factory.Environments[meta.Environment]
		repoNames := make([]string, 0, len(envSpec.Repos))
		for _, r := range envSpec.Repos {
			repoNames = append(repoNames, r.Name)
		}
		promptData := runtimekit.PromptData(d.def, d.cw, meta.Environment, meta.Node, facts, map[string]any{
			"ask": askkit.PromptEntry(d.def, meta.Environment, meta.Node, d.s.name), "branch": branch, "run_id": string(meta.RunID),
			"repos": repoNames, "write_repo": ws.WriteRepo, "work_dir": ws.WorkDir, "out_dir": ws.OutDir,
		})
		var err error
		prompt, err = runtimekit.RenderRolePrompt(d.def, roleName, promptData)
		if err != nil {
			return "", fmt.Errorf("render prompt: %w", err)
		}
	} else if err := runtimekit.WriteEmbeddedSkills(ws.SkillsDir, d.embedded); err != nil {
		return "", fmt.Errorf("write embedded skills: %w", err)
	}
	if desc, err := core.DescribeNode(d.cw, meta.Node); err == nil {
		if err := runtimekit.WriteNodeSkill(ws.SkillsDir, desc, facts.Task.Stage); err != nil {
			return "", fmt.Errorf("write node skill: %w", err)
		}
	}
	return prompt, nil
}
