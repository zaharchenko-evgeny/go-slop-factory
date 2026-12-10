package vcs

import (
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Slugify turns a title or ID into a git-branch-safe slug.
func Slugify(s string, maxLen int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if maxLen > 0 && b.Len() >= maxLen {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "task"
	}
	return out
}

// envSettings merges environment-level settings: defaults -> environment -> workflow.settings.extra.
func envSettings(def core.Definition, envName string) map[string]any {
	fc := def.Factory
	return runtimekit.MergeSettings(
		runtimekit.Config(def).Defaults.Settings,
		fc.Environments[envName].Settings,
		def.Workflow.Settings.Extra,
	)
}

// explicitBranch returns a safe task-level branch override from task.Fields["branch"], if any.
func explicitBranch(task core.TaskFacts) string {
	b := strings.TrimSpace(task.Fields["branch"])
	if b == "" || strings.HasPrefix(b, "-") || strings.ContainsAny(b, " \t\r\n") {
		return ""
	}
	return b
}

// CanonicalBranch resolves the canonical branch for a task in envName from merged environment settings.
func CanonicalBranch(def core.Definition, envName string, task core.TaskFacts) string {
	if b := explicitBranch(task); b != "" {
		return b
	}
	pattern, _ := envSettings(def, envName)["branch_pattern"].(string)
	return expandBranch(pattern, task.ID, task.Title, "")
}

// RunBranchForRun resolves the run branch for one node execution, honoring push-to-new-branch
// results_branch_prefix and the merged per-node branch_pattern with {node}. runID is the fallback
// suffix when a taskless push-to-new-branch node runs; pass "" for the canonical lookup.
func RunBranchForRun(def core.Definition, envName, nodeName string, task core.TaskFacts, runID core.RunID) string {
	node := def.Workflow.Nodes[nodeName]
	if NodeOutput(node) == OutputPushToNewBranch && ResultsBranchPrefix(node) != "" {
		prefix := strings.TrimRight(ResultsBranchPrefix(node), "/")
		if task.ID != "" {
			return prefix + "/" + Slugify(task.ID+"-"+task.Title, 48)
		}
		if runID != "" {
			return prefix + "/" + string(runID)
		}
		return prefix + "/run"
	}
	pattern, _ := runtimekit.NodeSettings(def, envName, nodeName)["branch_pattern"].(string)
	if b := explicitBranch(task); b != "" {
		if strings.Contains(pattern, "{node}") && nodeName != "" {
			return DisambiguateNodeBranch(b, nodeName)
		}
		return b
	}
	return expandBranch(pattern, task.ID, task.Title, nodeName)
}

// DisambiguateNodeBranch scopes a colliding writable branch by nodeName for same-task fan-out.
func DisambiguateNodeBranch(branch, nodeName string) string {
	return branch + "--" + Slugify(nodeName, 40)
}

// expandBranch expands a branch_pattern template such as "ez/factory/{ticket}-{slug}", with an optional {node}.
func expandBranch(pattern, ticketID, title, node string) string {
	if pattern == "" {
		pattern = "factory/{ticket}-{slug}"
	}
	slug := Slugify(title, 32)
	safeTicket := Slugify(ticketID, 40)
	safeNode := ""
	if node != "" {
		safeNode = Slugify(node, 40)
	}
	r := strings.NewReplacer(
		"{ticket}", safeTicket,
		"{id}", safeTicket,
		"{slug}", slug,
		"{node}", safeNode,
	)
	return r.Replace(pattern)
}

// validateBranchPatterns keeps the canonical branch free of {node} and makes create-pr nodes
// publish to it, so the PR fact provider observes their branch.
func validateBranchPatterns(def core.Definition) []error {
	var errs []error
	if pat, _ := runtimekit.Config(def).Defaults.Settings["branch_pattern"].(string); strings.Contains(pat, "{node}") {
		errs = append(errs, fmt.Errorf("defaults.settings.branch_pattern %q cannot contain {node}", pat))
	}
	if pat, _ := def.Workflow.Settings.Extra["branch_pattern"].(string); strings.Contains(pat, "{node}") {
		errs = append(errs, fmt.Errorf("workflow settings branch_pattern %q cannot contain {node}", pat))
	}
	for envName, env := range def.Factory.Environments {
		if pat, _ := env.Settings["branch_pattern"].(string); strings.Contains(pat, "{node}") {
			errs = append(errs, fmt.Errorf("environment %q: branch_pattern %q cannot contain {node}", envName, pat))
		}
	}
	for nodeName, node := range def.Workflow.Nodes {
		if NodeOutput(node) != OutputCreatePR {
			continue
		}
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if len(envs) == 0 {
			envs = []string{""}
		}
		for _, envName := range envs {
			prPat, _ := envSettings(def, envName)["branch_pattern"].(string)
			runPat, _ := runtimekit.NodeSettings(def, envName, nodeName)["branch_pattern"].(string)
			if strings.Contains(runPat, "{node}") || runPat != prPat {
				errs = append(errs, fmt.Errorf("node %q (create-pr): branch_pattern %q must match environment PR branch_pattern %q", nodeName, runPat, prPat))
			}
		}
	}
	return errs
}
