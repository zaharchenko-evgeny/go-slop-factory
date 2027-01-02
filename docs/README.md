# Documentation

## Start

- [Getting started](getting-started.md): a factory on your machine in two minutes, then one of your own.
- [Configuration](configuration.md): the files of a definition, the setup skill, and the examples.
- [Commands](cli.md): every command, the progress page, and how agents and the engine share the work.
- [Glossary](../GLOSSARY.md): what the words mean.

## Design the process

- [BPMN](bpmn.md): draw the order of the steps.
- [DMN](dmn.md): keep business rules in tables.
- [Groups](groups.md): who answers for a step, and how people talk to the agents.
- [Process state](process-state.md): data on a task, subtasks, messages, splitting a task.
- [Proactive agents](proactive-agents.md): agents that start by themselves and give work to others.

## Run it

- [Master chat](master-chat.md): one agent for all tasks of all factories.
- [Surfaces](surfaces.md): your machine, Kubernetes or JetBrains Air.
- [Kubernetes](kubernetes/README.md): a complete example.
- [Versions](versions.md): change a process that is running.
- [Observability](observability.md): see how a step came to its result, and improve the factory from it.

## Extend it

- [Plugins](plugins.md): from a few lines of YAML to a Go plugin.
- [How it is built](how-it-works.md): the parts, the runtime loop and the packages.
- [Architecture](architecture.md): the design of each part.
- [Agent environment](agent-environment.md): how the engine, tools and images reach a run.
- [AGENTS.md](../AGENTS.md): the rules for a change of the code.

## Examples

| Directory | Shows |
| --- | --- |
| [hello](hello) | The smallest factory. Runs without an API key. |
| [bpmn](bpmn) | Five diagrams with their configuration. |
| [retro](retro) | A factory that proposes changes to itself. |
| [kubernetes](kubernetes) | A factory in a cluster. |
| [factory](../factory) | The real one, which delivers this repository. |
