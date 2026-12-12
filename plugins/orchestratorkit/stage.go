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

// preparePromptAndSkills materializes role skills, writes the generated per-run factory-node skill,
// renders the role prompt, and appends the task context so every agent run receives both its role
// instructions and the task data (including offline trackers unreachable from inside sandboxes).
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
			"repos": repoNames, "write_repo": ws.WriteRepo, "write_repos": ws.WritableRepos(), "work_dir": ws.WorkDir, "out_dir": ws.OutDir,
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
	if taskBlock := formatTaskPromptSection(facts); taskBlock != "" {
		if strings.TrimSpace(prompt) != "" {
			prompt = strings.TrimRight(prompt, "\n") + "\n\n" + taskBlock
		} else {
			prompt = taskBlock
		}
	}
	return prompt, nil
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
