package runtimekit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// RenderNodeSkill renders a per-run SKILL.md describing a node's stage, valid outcomes, effects,
// and exact CLI/MCP inputs from core.DescribeNode.
func RenderNodeSkill(desc core.NodeDescription, stage string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nname: factory-node\ndescription: Valid outcomes, effects, and exact flags for node %s.\n---\n\n", desc.Node)
	fmt.Fprintf(&b, "# Node `%s`\n\n", desc.Node)
	if desc.Agent != "" {
		fmt.Fprintf(&b, "- Agent: `%s`\n", desc.Agent)
	}
	if stage != "" {
		fmt.Fprintf(&b, "- Stage: `%s`\n", stage)
	}
	if len(desc.Environments) > 0 {
		fmt.Fprintf(&b, "- Environments: %s\n", strings.Join(desc.Environments, ", "))
	}
	b.WriteString("\n## Outcomes\n")
	for _, o := range desc.Outcomes {
		fmt.Fprintf(&b, "\n### `%s`\n", o.Name)
		if o.If != "" {
			if o.Else != "" {
				fmt.Fprintf(&b, "- Guard: `if: %s` (else: `%s`)\n", o.If, o.Else)
			} else {
				fmt.Fprintf(&b, "- Guard: `if: %s`\n", o.If)
			}
		}
		if len(o.Effects) > 0 {
			kinds := make([]string, len(o.Effects))
			for i, ef := range o.Effects {
				if ef.Target != "" {
					kinds[i] = fmt.Sprintf("`%s` (on `%s`)", ef.Kind, ef.Target)
				} else {
					kinds[i] = fmt.Sprintf("`%s`", ef.Kind)
				}
			}
			fmt.Fprintf(&b, "- Effects: %s\n", strings.Join(kinds, ", "))
		}
		cmd := []string{"factory", "outcome", o.Name}
		for _, in := range o.Inputs {
			fl := "--" + strings.ReplaceAll(in.Field, "_", "-")
			typ := string(in.Type)
			if typ == "" {
				typ = string(core.ArgString)
			}
			if in.Description != "" {
				fmt.Fprintf(&b, "- Input `%s` (`%s`, `%s`): %s\n", in.Field, fl, typ, in.Description)
			} else {
				fmt.Fprintf(&b, "- Input `%s` (`%s`, `%s`)\n", in.Field, fl, typ)
			}
			cmd = append(cmd, fmt.Sprintf("%s <%s>", fl, in.Field))
		}
		fmt.Fprintf(&b, "- Command: `%s`\n", strings.Join(cmd, " "))
	}
	b.WriteString("\nPass extra payload fields with `--field key=value` or the `factory_outcome` MCP tool.\n")
	return b.String()
}

// WriteNodeSkill writes the generated per-run node skill to destDir/factory-node/SKILL.md.
func WriteNodeSkill(destDir string, desc core.NodeDescription, stage string) (Skill, error) {
	dir := filepath.Join(destDir, "factory-node")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Skill{}, err
	}
	skill := Skill{Name: "factory-node", Path: filepath.Join(dir, "SKILL.md")}
	return skill, os.WriteFile(skill.Path, []byte(RenderNodeSkill(desc, stage)), 0o644)
}
