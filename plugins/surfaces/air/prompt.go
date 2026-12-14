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
// Every command carries its task's FACTORY_* variables as a prefix, so tasks of one batch never share a
// binding, and FACTORY_STAGE makes `factory outcome` drop an outcome once the task left the launch stage.
// role is the agent's role identity (runtimekit.LoadRolePrompt), embedded because the automation's
// checkout may not hold the definition.
func nodePrompt(def core.Definition, surface, envName, nodeName string, node core.NodeSpec, role string, heartbeat bool) string {
	task := fmt.Sprintf("%s=%s %s=%s %s=%s %s=<task id>", runtimekit.EnvSurface, surface, runtimekit.EnvEnv, envName,
		runtimekit.EnvNode, nodeName, runtimekit.EnvTask)
	bound := task + " " + runtimekit.EnvStage + "=<launch_stage>"
	var b strings.Builder
	fmt.Fprintf(&b, "You run node %q of factory %q in environment %q.\n\n", nodeName, def.Factory.Name, envName)
	b.WriteString("Start every `factory` command below with the variables shown in it, never with `export`, so each task keeps its own task id and launch stage. They bind the run, so never pass `--task`, `--node`, `--env`, `--tracker` or `--apply`.\n\n")
	b.WriteString("1. Take the task id from the event that triggered this run.\n")
	if heartbeat {
		fmt.Fprintf(&b, "   If the run was started by the schedule and carries no task id, run `factory --surface %s tick --node %s --env %s --dry-run` to list the tasks that start this node, and do steps 2-4 for each of them in turn, each with its own task id and launch stage.\n",
			surface, nodeName, envName)
	}
	fmt.Fprintf(&b, "2. Run `%s factory begin`. If it exits non-zero (10: the node is not eligible now), stop work on this task and change nothing. Otherwise <launch_stage> is the `launch_stage` it prints, and its `instructions` list this node's outcomes with their flags, guards and stage moves.\n", task)
	if role != "" {
		b.WriteString("3. Do the work the begin output describes, as the role under `## Role` below.\n")
	} else {
		b.WriteString("3. Do the work the begin output describes.\n")
	}
	if ask := askkit.NodeAsk(def, envName, nodeName); ask != nil {
		fmt.Fprintf(&b, "   If you need a person's decision, run `%s %s` (omit `--wait` to notify without waiting). If waiting times out (exit 124), finish with outcome `%s`.\n",
			bound, ask.Command, ask.FallbackOutcome)
	}
	fmt.Fprintf(&b, "4. Finish with `%s factory outcome <outcome> [flags]`", bound)
	if len(node.Outcomes) > 0 {
		fmt.Fprintf(&b, ", where <outcome> is one of: %s", strings.Join(slices.Sorted(maps.Keys(node.Outcomes)), ", "))
	}
	b.WriteString(". If the task left <launch_stage> meanwhile, the outcome changes nothing. `factory describe` lists the flags of each outcome.\n")
	if role != "" {
		b.WriteString("\n## Role\n\n" + strings.TrimRight(role, "\n") + "\n")
	}
	return b.String()
}

func reconcilePrompt(def core.Definition, surface string) string {
	return fmt.Sprintf("You are the reconcile pass of factory %q. Run `factory --surface %s tick --all`, then stop. Do not change any repository.\n",
		def.Factory.Name, surface)
}
