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

// definitionDir is where an environment checks the factory definition repo out relative to its
// working directory. An empty path means the definition sits in the working directory, so the
// prompts keep their plain, cwd-relative form.
type definitionDir struct {
	path string
}

// definitionDirOf matches the base name of the definition dir against the repository base names.
// Air checks an additional repository out beside the primary one.
func definitionDirOf(defDir string, primary repository, others []additionalRepo) definitionDir {
	base := filepath.Base(defDir)
	if path.Base(primary.FullName) == base {
		return definitionDir{}
	}
	for _, r := range others {
		if path.Base(r.Repository.FullName) == base {
			return definitionDir{path: "../" + base}
		}
	}
	return definitionDir{}
}

// cmd renders a factory command that finds the definition when it is not the working directory.
func (d definitionDir) cmd(rest string) string {
	if d.path == "" {
		return "factory " + rest
	}
	return "factory -C " + d.path + " " + rest
}

// example renders a ready-to-use command such as the ask example through the definition dir.
func (d definitionDir) example(cmd string) string {
	return d.cmd(strings.TrimPrefix(cmd, "factory "))
}

// resolve renders a definition-relative path, such as a role prompt.
func (d definitionDir) resolve(rel string) string {
	if d.path == "" {
		return rel
	}
	return d.path + "/" + rel
}

// nodePrompt is the prompt of a node automation. A heartbeat run starts from a schedule, so it carries no task id.
func nodePrompt(def core.Definition, surface, envName, nodeName string, node core.NodeSpec, heartbeat bool, primary repository, others []additionalRepo) string {
	dd := definitionDirOf(def.Dir, primary, others)
	rk := runtimekit.Config(def)
	role := rk.Roles[rk.Agents[node.Agent].Role]
	var outcomes []string
	for _, o := range slices.Sorted(maps.Keys(node.Outcomes)) {
		outcomes = append(outcomes, o)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You run node %q of factory %q in environment %q.\n\n", nodeName, def.Factory.Name, envName)
	b.WriteString("1. Take the task id from the event that triggered this run.\n")
	if heartbeat {
		fmt.Fprintf(&b, "   If the run was started by the schedule and carries no task id, run `%s` to list the tasks that start this node, and do steps 2-4 for each of them.\n",
			dd.cmd(fmt.Sprintf("--surface %s tick --node %s --env %s --dry-run", surface, nodeName, envName)))
	}
	fmt.Fprintf(&b, "2. Run `%s`. If it exits non-zero, stop: the node is not eligible now.\n",
		dd.cmd(fmt.Sprintf("--surface %s begin --task <task id> --node %s --env %s", surface, nodeName, envName)))
	if role.Prompt != "" {
		fmt.Fprintf(&b, "3. Read %s and follow it.\n", dd.resolve(role.Prompt))
	} else {
		b.WriteString("3. Do the work the begin output describes.\n")
	}
	if askPol, err := askkit.ResolveAskPolicy(def, envName, nodeName); err == nil && askPol.Enabled {
		fmt.Fprintf(&b, "   If you need a person's decision, run `%s` (omit `--wait` to notify without waiting). If waiting times out (exit 124), finish with outcome `%s`.\n",
			dd.example(askkit.AskCommandExample(askPol, surface)), askPol.FallbackOutcome)
	}
	fmt.Fprintf(&b, "4. Finish with `%s`", dd.cmd(fmt.Sprintf("--surface %s outcome <outcome> --apply --task <task id> --node %s", surface, nodeName)))
	if len(outcomes) > 0 {
		fmt.Fprintf(&b, ", where <outcome> is one of: %s", strings.Join(outcomes, ", "))
	}
	b.WriteString(".\n")
	return b.String()
}

func reconcilePrompt(def core.Definition, surface string, primary repository, others []additionalRepo) string {
	dd := definitionDirOf(def.Dir, primary, others)
	return fmt.Sprintf("You are the reconcile pass of factory %q. Run `%s`, then stop. Do not change any repository.\n",
		def.Factory.Name, dd.cmd(fmt.Sprintf("--surface %s tick --all", surface)))
}
