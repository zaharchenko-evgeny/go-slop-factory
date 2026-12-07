---
name: factory-step
description: Run one factory step by hand with run, begin, and outcome. Use when the user wants to execute a single task or node, test a workflow change without a full deploy, or report a run's outcome.
---

# factory-step

Drive one node run from the command line, for testing or for manual recovery.

## Steps

1. `go-slop-factory run` executes one task or node against the current definition. Use `--help` for the task reference and any dry-run option.
2. `go-slop-factory begin` starts a run record for the node you are working in. Pass the run id the factory gives you.
3. Do the work the node's role asks for. Work only in the write repo the environment names.
4. `go-slop-factory outcome <name>` reports the outcome. The name must be one of the node's `outcomes` in `workflow.yaml`, such as `done` or `blocked`.

## Rules

- An outcome name that the workflow does not declare is rejected. Check `workflow.yaml` first.
- Report exactly one outcome per run. Report `blocked` with a reason instead of guessing.
- Do not push or merge from a step unless the node's `output` allows it.
- Run `go-slop-factory <command> --help` for flags. Do not guess them.
