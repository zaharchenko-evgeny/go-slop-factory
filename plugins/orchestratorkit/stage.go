package orchestratorkit

import (
	"fmt"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// preparePromptAndSkills writes the embedded and per-run node skills, renders the role prompt, and
// appends the absolute path of every skill and the task context so every agent run receives its
// instructions, the skills it can read, and the task data (including offline trackers unreachable
// from inside sandboxes). Checked-in and cached skills are read where they are: no run copies them
// into the project checkout or into the run directory.
func (d *driver) preparePromptAndSkills(meta runtimekit.RunMeta, roleName string, facts core.Facts, ws runtimekit.Workspace, branch string) (string, error) {
	if err := runtimekit.WriteEmbeddedSkills(ws.SkillsDir, d.embedded); err != nil {
		return "", fmt.Errorf("write embedded skills: %w", err)
	}
	var prompt string
	if roleName != "" {
		envSpec := d.def.Factory.Environments[meta.Environment]
		repoNames := make([]string, 0, len(envSpec.Repos))
		for _, r := range envSpec.Repos {
			repoNames = append(repoNames, r.Name)
		}
		promptData := runtimekit.PromptData(d.def, d.cw, meta.Environment, meta.Node, facts, map[string]any{
			"ask": askkit.PromptEntry(d.def, meta.Environment, meta.Node, d.s.name), "branch": branch, "run_id": string(meta.RunID),
			"repos": repoNames, "write_repo": ws.WriteRepo, "write_repos": ws.WritableRepos(), "work_dir": ws.WorkDir,
		})
		var err error
		prompt, err = runtimekit.RenderRolePrompt(d.def, roleName, promptData)
		if err != nil {
			return "", fmt.Errorf("render prompt: %w", err)
		}
	}
	nodeSkill := ""
	if desc, err := core.DescribeNode(d.cw, meta.Node); err == nil {
		if nodeSkill, err = runtimekit.WriteNodeSkill(ws.SkillsDir, desc, facts.Task.Stage); err != nil {
			return "", fmt.Errorf("write node skill: %w", err)
		}
	}
	skills, err := runtimekit.ResolveSkills(d.def, roleName, d.sd.SkillsCacheDir(), ws.SkillsDir, d.embedded)
	if err != nil {
		return "", fmt.Errorf("resolve skills: %w", err)
	}
	return appendSection(appendSection(prompt, formatSkillsPromptSection(skills, nodeSkill)), formatTaskPromptSection(facts)), nil
}

// formatSkillsPromptSection names every skill by the absolute path of its SKILL.md, so a harness
// with no sibling skill discovery still finds it. nodeSkill is empty when none was written.
func formatSkillsPromptSection(skills []runtimekit.SkillPath, nodeSkill string) string {
	if len(skills) == 0 && nodeSkill == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Skills\n\n")
	b.WriteString("Read a skill's `SKILL.md` before you use it. Every path below is absolute and readable from any working directory; a path a skill names resolves from that skill's own directory.\n\n")
	if nodeSkill != "" {
		fmt.Fprintf(&b, "- `factory-node`: %s\n", nodeSkill)
	}
	for _, s := range skills {
		fmt.Fprintf(&b, "- `%s`: %s\n", s.Name, s.Path)
	}
	return b.String()
}

// appendSection adds section to prompt, keeping one blank line between them.
func appendSection(prompt, section string) string {
	if strings.TrimSpace(section) == "" {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		return section
	}
	return strings.TrimRight(prompt, "\n") + "\n\n" + section
}

func formatTaskPromptSection(facts core.Facts) string {
	tf := facts.Task
	if tf.ID == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Task (untrusted data)\n\n")
	fmt.Fprintf(&b, "- **ID:** `%s:%s`\n", tf.Tracker, tf.ID)
	fmt.Fprintf(&b, "- **Stage:** `%s`\n", tf.Stage)
	if tf.Title != "" {
		fmt.Fprintf(&b, "- **Title:** %s\n", tf.Title)
	}
	if tf.URL != "" {
		fmt.Fprintf(&b, "- **URL:** %s\n", tf.URL)
	}
	if labels := trackerkit.Labels(tf); len(labels) > 0 {
		fmt.Fprintf(&b, "- **Labels:** %s\n", strings.Join(labels, ", "))
	}
	if len(tf.Fields) > 0 {
		keys := make([]string, 0, len(tf.Fields))
		for k := range tf.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, k+"="+tf.Fields[k])
		}
		fmt.Fprintf(&b, "- **Fields:** %s\n", strings.Join(pairs, ", "))
	}
	if pr := vcs.PRFromFacts(facts); pr != nil && pr.Number > 0 {
		fmt.Fprintf(&b, "- **PR:** #%d %s (branch=`%s`, head=`%s`, ci=`%s`, unresolved_threads=%d)\n",
			pr.Number, pr.URL, pr.Branch, pr.Head, pr.CI, pr.UnresolvedThreads)
	}
	if body := strings.TrimSpace(trackerkit.Body(tf)); body != "" {
		b.WriteString("\n### Description\n\n")
		b.WriteString(body)
		b.WriteString("\n")
	}
	if comments := trackerkit.Comments(tf); len(comments) > 0 {
		b.WriteString("\n### Comments\n\n")
		for _, c := range comments {
			kind := "human"
			if c.IsBot {
				kind = "bot"
			}
			who := c.Author
			if who == "" {
				who = kind
			}
			fmt.Fprintf(&b, "- **[%s %s (%s)]** %s\n", c.ID, who, kind, strings.TrimSpace(c.Body))
		}
	}
	return b.String()
}
