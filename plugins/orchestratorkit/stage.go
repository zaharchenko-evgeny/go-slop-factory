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

// preparePromptAndSkills renders the role prompt and appends the node instructions generated from
// core.DescribeNode, the absolute SKILL.md path of every skill of the run and the task context, so
// every agent run receives its role instructions, its outcomes, its skills and the task data (including offline trackers unreachable from inside sandboxes). Team
// skills are read in place, never copied; only the embedded factory-step and the generated
// factory-node skills are written, into the run's skills directory outside every checkout.
func (d *driver) preparePromptAndSkills(meta runtimekit.RunMeta, roleName string, facts core.Facts, ws runtimekit.Workspace, branch string) (string, error) {
	var prompt string
	var teamSkills []runtimekit.Skill
	if roleName != "" {
		var err error
		if teamSkills, err = runtimekit.ResolveSkills(d.def, roleName, d.sd.SkillsCacheDir()); err != nil {
			return "", fmt.Errorf("resolve skills: %w", err)
		}
		envSpec := d.def.Factory.Environments[meta.Environment]
		repoNames := make([]string, 0, len(envSpec.Repos))
		for _, r := range envSpec.Repos {
			repoNames = append(repoNames, r.Name)
		}
		promptData := runtimekit.PromptData(d.def, d.cw, meta.Environment, meta.Node, facts, map[string]any{
			"ask": askkit.PromptEntry(d.def, meta.Environment, meta.Node, d.s.name), "branch": branch, "run_id": string(meta.RunID),
			"repos": repoNames, "write_repo": ws.WriteRepo, "write_repos": ws.WritableRepos(), "work_dir": ws.WorkDir,
		})
		if prompt, err = runtimekit.RenderRolePrompt(d.def, roleName, promptData); err != nil {
			return "", fmt.Errorf("render prompt: %w", err)
		}
	}
	skills, err := runtimekit.WriteEmbeddedSkills(ws.SkillsDir, d.embedded)
	if err != nil {
		return "", fmt.Errorf("write embedded skills: %w", err)
	}
	var instructions string
	if desc, err := core.DescribeNode(d.cw, meta.Node); err == nil {
		ask := askkit.NodeAsk(d.def, meta.Environment, meta.Node)
		nodeSkill, err := runtimekit.WriteNodeSkill(ws.SkillsDir, desc, facts.Task.Stage, ask)
		if err != nil {
			return "", fmt.Errorf("write node skill: %w", err)
		}
		skills = append(skills, nodeSkill)
		instructions = runtimekit.RenderNodeInstructions(desc, facts.Task.Stage, ask)
	}
	for _, section := range []string{instructions, formatSkillsPromptSection(append(skills, teamSkills...)), formatTaskPromptSection(facts)} {
		if section == "" {
			continue
		}
		if strings.TrimSpace(prompt) != "" {
			prompt = strings.TrimRight(prompt, "\n") + "\n\n" + section
		} else {
			prompt = section
		}
	}
	return prompt, nil
}

// formatSkillsPromptSection names each skill's SKILL.md by absolute path, so a harness that does not
// discover skills on its own still reads them.
func formatSkillsPromptSection(skills []runtimekit.Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Skills\n\nRead a skill's SKILL.md when its work comes up. A file it names by a relative path sits beside it.\n\n")
	for _, s := range skills {
		fmt.Fprintf(&b, "- `%s`: `%s`\n", s.Name, s.Path)
	}
	return b.String()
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
