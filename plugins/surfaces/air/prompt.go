package air

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// nodePrompt is the prompt of a node automation. A heartbeat run starts from a schedule, so it carries no task id.
// The FACTORY_* variables bind the run, so the agent runs the same short commands as on every surface.
func nodePrompt(def core.Definition, surface, envName, nodeName string, node core.NodeSpec, heartbeat bool) string {
	rk := runtimekit.Config(def)
	role := rk.Roles[rk.Agents[node.Agent].Role]
	binding := fmt.Sprintf("FACTORY_SURFACE=%s FACTORY_NODE=%s FACTORY_TASK=<task id>", surface, nodeName)
	var b strings.Builder
	fmt.Fprintf(&b, "You run node %q of factory %q in environment %q.\n\n", nodeName, def.Factory.Name, envName)
	fmt.Fprintf(&b, "1. Take the task id from the event that triggered this run. Set `%s` in the environment of every `factory` command below (for example `export %s`); `FACTORY_ENV` is already set. They bind the run, so never pass `--task`, `--node`, `--env`, `--tracker` or `--apply`.\n", binding, binding)
	if heartbeat {
		fmt.Fprintf(&b, "   If the run was started by the schedule and carries no task id, run `factory --surface %s tick --node %s --env %s --dry-run` to list the tasks that start this node, and do steps 1-4 for each of them.\n",
			surface, nodeName, envName)
	}
	b.WriteString("2. Run `factory begin`. If it exits non-zero, stop: the node is not eligible now. Its `instructions` list this node's outcomes with their flags, guards and stage moves.\n")
	if role.Prompt != "" {
		fmt.Fprintf(&b, "3. Read %s and follow it.\n", role.Prompt)
	} else {
		b.WriteString("3. Do the work the begin output describes.\n")
	}
	if ask := askkit.NodeAsk(def, envName, nodeName); ask != nil {
		fmt.Fprintf(&b, "   If you need a person's decision, run `%s` (omit `--wait` to notify without waiting). If waiting times out (exit 124), finish with outcome `%s`.\n",
			ask.Command, ask.FallbackOutcome)
	}
	b.WriteString("4. Finish with `factory outcome <outcome> [flags]`")
	if len(node.Outcomes) > 0 {
		fmt.Fprintf(&b, ", where <outcome> is one of: %s", strings.Join(slices.Sorted(maps.Keys(node.Outcomes)), ", "))
	}
	b.WriteString(". `factory describe` lists the flags of each outcome.\n")
	return b.String()
}

func reconcilePrompt(def core.Definition, surface string) string {
	return fmt.Sprintf("You are the reconcile pass of factory %q. Run `factory --surface %s tick --all`, then stop. Do not change any repository.\n",
		def.Factory.Name, surface)
}
