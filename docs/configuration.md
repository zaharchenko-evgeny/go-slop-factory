# Configuration

A definition is a directory:

| Path | Says |
| --- | --- |
| `factory.yaml` | What there is: trackers, code hosts, environments, agents, groups, surfaces. |
| `workflow.yaml` | How it connects: stages, nodes, rules, limits. |
| `*.bpmn`, `*.dmn` | The order of the steps as a [diagram](bpmn.md) and business rules as [tables](dmn.md), when `workflow:` lists them. |
| `roles/`, `skills/` | The prompt of each role, and what the roles can load. |

Keep it in git: the factory runs one commit of it, and [a merge applies the next one](versions.md).

## The parts of `factory.yaml`

| Key | Says | Options |
| --- | --- | --- |
| `trackers` | Where the tasks are. Without it, a local SQLite file. | `factory plugins tracker` |
| `vcs` | Where the code and the pull requests are. | `factory plugins vcs` |
| `environments` | What a run gets: a tracker, a code host, repositories (at most one to write), tools, network, a setup script. | `factory plugins core factory` |
| `roles` | How an agent works: prompt, skills, tools, MCP servers. | `factory plugins core factory` |
| `agents` | A role with an agent CLI and a model. | `factory plugins agent` |
| `groups` | Who answers for a step: agents, people or both. | [Groups](groups.md) |
| `surfaces` | Where the factory runs. | [Surfaces](surfaces.md) |
| `executors` | How a run is isolated. | `factory plugins executor` |
| `webhooks` | Calls from outside that start something. | [Proactive agents](proactive-agents.md) |
| `notifications` | Where messages go. | `factory plugins notification_channel` |
| `logs`, `observers`, `evaluators` | What is recorded and measured. | `factory plugins observer` |
| `effects` | Programs of yours that apply effects. | [Plugins](plugins.md) |
| `workflow` | The files that describe the process. | [BPMN](bpmn.md) |

An unknown key is an error, so a typo does not pass.

## The parts of `workflow.yaml`

| Key | Says |
| --- | --- |
| `stages` | Every step a task can be in: `final`, `waiting` with a condition, or `working` with a node and a timeout. |
| `nodes` | What an agent does: when it starts (`on`, `when`, `schedule`, `webhook`, `after`), what it hands in (`output`), and what each `outcome` does. |
| `nodes.<n>.actions` | What an agent can do while it works, with `factory do`. |
| `rules` | What happens without an agent: on an event, under a condition, these effects. |
| `settings.limits` | Runs, rounds and cost for each ticket, and what happens at the limit. |

`factory plugins core workflow` has all keys, `core effects` all effects and `core events` all events of your binary.

The two files of a small factory are in the [README](../README.md#configure-a-factory). Larger examples:

| Example | Shows |
| --- | --- |
| [`docs/hello`](hello) | The smallest one. Runs without an API key. |
| [`docs/bpmn`](bpmn) | Five diagrams: a mailbox, a release, an hourly check, a called process, a retro. |
| [`docs/retro`](retro) | A definition in a repository of its own, which its agents improve. |
| [`docs/kubernetes`](kubernetes) | A factory in a cluster, with three agents on three kinds of models. |
| [`factory/`](../factory) | The real one: it delivers this repository. |

## Set up a factory

Run the `factory-setup` skill in an agent, or start from a template and edit the files by hand.

### With the `factory-setup` skill

1. Install the embedded engine skills into your target repository:

```sh
factory skills install --agent claude --dir /path/to/repo
```

Supported values for `--agent` are `claude`, `codex`, `pi`, and `junie`. The command writes
`factory-setup/SKILL.md` (along with `factory-deploy`, `factory-orchestrator`, `factory-step`, and `factory-troubleshoot`)
under `.<agent>/skills/`.

2. Invoke the `factory-setup` skill in your agent. The skill runs `factory plugins` to inspect every
   tracker, VCS, surface, executor, agent, journal, and trigger compiled into the binary (including any
   custom plugins that register a `core.ProviderDoc`), interviews you one round at a time, writes
   `factory.yaml`, `workflow.yaml`, and `roles/`, checks the definition with `factory doctor`, and
   previews `factory deploy --plan` before applying anything.

### By hand

1. Inspect the providers and core config guides compiled into the binary:

```sh
factory plugins
factory plugins tracker youtrack
factory plugins surface air
factory plugins core factory
factory plugins core workflow
```

2. Scaffold a starter directory (`--template minimal` or `--template multi-repo`):

```sh
factory -C /path/to/factory init my-factory --tracker markdown --surface local --template minimal
```

3. Edit `factory.yaml`, `workflow.yaml`, and `roles/`. Reference secrets by environment variable
   name, never as literal values. `environments.<env>.setup` names a script file relative to the
   definition; a definition that still holds inline shell there is refused at load, so move inline
   `setup:` into a script and name it instead.
4. Validate the definition, preview the deploy diff, and apply once the plan looks right:

```sh
factory -C /path/to/factory doctor
factory -C /path/to/factory deploy --plan
factory -C /path/to/factory deploy
```

## The factory of this repository

[`factory/`](../factory) delivers the tickets of this repository.

| Path | Contents |
| --- | --- |
| `factory/factory.yaml` | What exists: surfaces, trackers, environments, roles, and skills. |
| `factory/workflow.yaml` | How nodes and outcomes connect. |
| `factory/roles/` | Role prompts. |
| `factory/skills/` | Skills the roles load. |
| `factory/lessons/` | Shared lessons. |
| `factory/validate_test.go` | Checks that the definition loads and compiles. |

Check the definition and plan a local deploy without writing anything:

```sh
factory -C factory validate --all-surfaces
factory -C factory doctor
factory -C factory --surface local deploy --plan
```

`factory -C factory validate` runs the definition, runtime, and placement checks and prints the
placement of every trigger; `deploy` and `deploy --plan` run it for the selected surface first and
refuse on an error before any remote call. Undeclared effect kinds fail at `Compile`; a trigger the
surface cannot serve (on `air`, node starts are native-only and pollable rules are bridged by the
reconcile pass) fails validation. `deploy --plan` prints the planned diff for the `local` surface,
which uses the `sqlite` journal.
