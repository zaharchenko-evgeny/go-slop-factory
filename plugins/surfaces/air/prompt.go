package air

import (
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// defRepoEnv finds the environment whose primary repo base name matches def.Dir, preferring one
// with a tracker.
func defRepoEnv(def core.Definition, envs []string, repos map[string]envRepo) (string, bool) {
	base := filepath.Base(def.Dir)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "", false
	}
	fallback := ""
	for _, envName := range envs {
		if !strings.EqualFold(path.Base(repos[envName].primary.FullName), base) {
			continue
		}
		if def.Factory.Environments[envName].Tracker != "" {
			return envName, true
		}
		if fallback == "" {
			fallback = envName
		}
	}
	return fallback, fallback != ""
}

// definitionRepo returns the factory definition repository so project-repo automations can attach
// it as an additional repository for startup.sh, factory.yaml, and workflow.yaml.
func definitionRepo(def core.Definition, envs []string, repos map[string]envRepo) (additionalRepo, bool) {
	envName, ok := defRepoEnv(def, envs, repos)
	if !ok {
		return additionalRepo{}, false
	}
	r := repos[envName]
	return additionalRepo{Repository: r.primary, Branch: r.branch}, true
}

// extraCheckouts returns the automation's additionalRepositories (the environment's read-only
// repos plus the factory definition repository when it is not already primary or listed) and
// the Air workspace path (/workspaces/<repo>) for FACTORY_DIR when the definition is not primary.
func extraCheckouts(r envRepo, defRepo additionalRepo, hasDefRepo bool) ([]additionalRepo, string) {
	var extra []additionalRepo
	hasDef := !hasDefRepo || strings.EqualFold(r.primary.FullName, defRepo.Repository.FullName)
	for _, o := range r.others {
		if hasDefRepo && strings.EqualFold(o.Repository.FullName, defRepo.Repository.FullName) {
			hasDef = true
		}
		extra = append(extra, o)
	}
	defDir := ""
	if hasDefRepo && !strings.EqualFold(r.primary.FullName, defRepo.Repository.FullName) {
		defDir = "/workspaces/" + path.Base(defRepo.Repository.FullName)
		if !hasDef {
			extra = append(extra, defRepo)
		}
	}
	return extra, defDir
}

func primaryCheckoutDir(primary repository, defDir string) string {
	if defDir == "" {
		return ""
	}
	return "/workspaces/" + path.Base(primary.FullName)
}

// nodePrompt is the prompt of a node automation. FACTORY_SURFACE, FACTORY_ENV, and (for project
// repos) FACTORY_DIR are injected by the Air env-config, so commands only prefix per-node/per-task
// variables (never `export`, so heartbeat batches never share a task binding). When primaryDir is
// non-empty (definition is an additional repo, whose startup hook Air skips), step 0 points at the
// primary checkout and runs startup.sh if factory is missing.
func nodePrompt(def core.Definition, envName, nodeName string, node core.NodeSpec, role string, heartbeat bool, primaryDir string) string {
	task := fmt.Sprintf("%s=%s %s=<id>", runtimekit.EnvNode, nodeName, runtimekit.EnvTask)
	bound := task + " " + runtimekit.EnvStage + "=<launch_stage>"
	var b strings.Builder
	fmt.Fprintf(&b, "You run node %q of factory %q in environment %q.\n\n", nodeName, def.Factory.Name, envName)
	b.WriteString("Prefix each `factory` command below as shown (never `export`; never pass `--task`, `--node`, `--env`, or `--tracker`).\n\n")
	if primaryDir != "" {
		fmt.Fprintf(&b, "0. Run commands from `%s`. Ensure `factory` is installed: `command -v factory >/dev/null || \"$FACTORY_DIR/.air/cloud/startup.sh\"`.\n", primaryDir)
	}
	b.WriteString("1. Take `<id>` from the triggering event.\n")
	if heartbeat {
		fmt.Fprintf(&b, "   If started by schedule with no task id, run `factory tick --node %s --env %s --dry-run` and run steps 2-4 per task.\n",
			nodeName, envName)
	}
	fmt.Fprintf(&b, "2. Run `%s factory begin`. Exit 10 means not eligible: stop and change nothing. Otherwise note `launch_stage` and follow its `instructions`.\n", task)
	if role != "" {
		b.WriteString("3. Do the work as the role under `## Role` below.\n")
	} else {
		b.WriteString("3. Do the work described by `begin`.\n")
	}
	if ask := askkit.NodeAsk(def, envName, nodeName); ask != nil {
		fmt.Fprintf(&b, "   To ask a person, run `%s %s` (omit `--wait` to not block). On timeout (exit 124), finish with `%s`.\n",
			bound, ask.Command, ask.FallbackOutcome)
	}
	if len(node.Actions) > 0 {
		fmt.Fprintf(&b, "   While you work, `%s factory do <action> [flags]` applies an action at once (`<action>`: %s).\n",
			bound, strings.Join(slices.Sorted(maps.Keys(node.Actions)), ", "))
	}
	fmt.Fprintf(&b, "4. Finish with `%s factory outcome <outcome> [flags]`", bound)
	if len(node.Outcomes) > 0 {
		fmt.Fprintf(&b, " (`<outcome>`: %s)", strings.Join(slices.Sorted(maps.Keys(node.Outcomes)), ", "))
	}
	b.WriteString(". Run `factory describe` for outcome flags.\n")
	if role != "" {
		b.WriteString("\n## Role\n\n" + strings.TrimRight(role, "\n") + "\n")
	}
	return b.String()
}

func reconcilePrompt(def core.Definition) string {
	return fmt.Sprintf("You are the reconcile pass of factory %q. Run `factory tick --all`, then stop. Do not change any repository.\n",
		def.Factory.Name)
}
