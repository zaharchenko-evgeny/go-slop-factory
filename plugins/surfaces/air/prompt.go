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
func nodePrompt(def core.Definition, surface, envName, nodeName string, node core.NodeSpec, heartbeat bool) string {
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
		fmt.Fprintf(&b, "   If the run was started by the schedule and carries no task id, run `factory --surface %s tick --node %s --env %s --dry-run` to list the tasks that start this node, and do steps 2-4 for each of them.\n",
			surface, nodeName, envName)
	}
	fmt.Fprintf(&b, "2. Run `factory --surface %s begin --task <task id> --node %s --env %s`. If it exits non-zero, stop: the node is not eligible now.\n",
		surface, nodeName, envName)
	if role.Prompt != "" {
		fmt.Fprintf(&b, "3. Read %s and follow it.\n", role.Prompt)
	} else {
		b.WriteString("3. Do the work the begin output describes.\n")
	}
	if askPol, err := askkit.ResolveAskPolicy(def, envName, nodeName); err == nil && askPol.Enabled {
		fmt.Fprintf(&b, "   If you need a person's decision, run `%s` (omit `--wait` to notify without waiting). If waiting times out (exit 124), finish with outcome `%s`.\n",
			askkit.AskCommandExample(askPol, surface), askPol.FallbackOutcome)
	}
	fmt.Fprintf(&b, "4. Finish with `factory --surface %s outcome <outcome> --apply --task <task id> --node %s`", surface, nodeName)
	if len(outcomes) > 0 {
		fmt.Fprintf(&b, ", where <outcome> is one of: %s", strings.Join(outcomes, ", "))
	}
	b.WriteString(".\n")
	return b.String()
}

func reconcilePrompt(def core.Definition, surface string) string {
	return fmt.Sprintf("You are the reconcile pass of factory %q. Run `factory --surface %s tick --all`, then stop. Do not change any repository.\n",
		def.Factory.Name, surface)
}
