# go-slop-factory

[![ci](https://github.com/zaharchenko-evgeny/go-slop-factory/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/zaharchenko-evgeny/go-slop-factory/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/zaharchenko-evgeny/go-slop-factory)](https://github.com/zaharchenko-evgeny/go-slop-factory/releases)
[![license](https://img.shields.io/github/license/zaharchenko-evgeny/go-slop-factory)](LICENSE)

**Turn a tracker into a factory of coding agents.** You describe the process once. Agents take the tickets, work in
isolated checkouts, open pull requests and review each other. People decide where you want them to.

- **Your services.** GitHub or YouTrack, Claude Code or Codex, your laptop or Kubernetes. Each is one line of config.
- **Your process.** Draw it in BPMN or write it in YAML. It lives in git, and a merge changes the running factory.
- **One chat for everything.** Tell one agent what you need. It files the tasks and brings back the questions.
- **Agents that start by themselves.** On a schedule, a webhook, a red build or a comment.
- **A thin core.** It knows three effects. Everything else is a plugin, and so is yours.

![The same process from a BPMN diagram: plan, build, a person decides, shipped](docs/hello/hello.svg)

![The progress page: each step of the diagram is a column with its tasks](docs/images/ui.png)

## Try it in two minutes

You need Go and git. No API key: the agents of this example are shell scripts.

```sh
git clone https://github.com/zaharchenko-evgeny/go-slop-factory && cd go-slop-factory
CGO_ENABLED=0 go build -o bin/factory ./cmd/factory && export PATH="$PWD/bin:$PATH"

factory -C docs/hello deploy
factory -C docs/hello start --background
factory -C docs/hello task submit --title "Say hello" --body "Greet the factory."
factory -C docs/hello ui                        # http://127.0.0.1:8765, Ctrl-C ends it
```

The task goes through the diagram above and stops at the step that is yours. Answer it:

```sh
factory -C docs/hello task show T-1
factory -C docs/hello task reply T-1 "Great, ship it." --decision ship
```

[Getting started](docs/getting-started.md) explains what happened and puts real agents to work on your repository.

## Works with what you have

| | Built in | Your own |
| --- | --- | --- |
| **Tasks** | GitHub Issues, YouTrack, SQLite, Markdown files | any program over JSON-RPC |
| **Code** | GitHub, local bare repositories | any program over JSON-RPC |
| **Agents** | Claude Code, Codex, Junie, Pi, shell scripts, people | any CLI, in a few lines of YAML |
| **Isolation** | git worktrees, Docker, Docker Sandbox microVMs, Kubernetes pods | a Go plugin |
| **Runs on** | your machine, Kubernetes, JetBrains Air | a Go plugin |
| **Starts on** | tracker and pull request events, CI, cron, webhooks | any program over JSON-RPC |
| **Tells you in** | Slack, any webhook | any program over JSON-RPC |
| **Traces to** | OpenTelemetry, JSON Lines, Harbor | a Go plugin |

`factory plugins` lists what your binary has, and `factory plugins tracker youtrack` prints the guide of one plugin.

## Configure a factory

`factory.yaml` says **what there is**, and `workflow.yaml` **how it connects**:

```yaml
# factory.yaml
name: app
trackers:
  issues: { adapter: github-issues, repo: acme/app, token_env: GH_TOKEN }
vcs:
  gh: { adapter: github, token_env: GH_TOKEN }
environments:
  app:
    tracker: issues
    vcs: gh
    repos: [{ name: app, url: https://github.com/acme/app, branch: main, write: true }]
roles:
  developer: { prompt: roles/developer.md }
  reviewer: { prompt: roles/reviewer.md }
agents:
  dev: { role: developer, harness: claude }
  reviewer: { role: reviewer, harness: codex }     # another model checks the work
groups:
  reviewers: { agents: [reviewer], people: { logins: [alice] } }
surfaces:
  local: { type: local, executor: host }
executors:
  host: { type: worktree }                         # or docker, docker-sandbox, pod
```

```yaml
# workflow.yaml
stages:
  final: [done]
  working:
    build: { node: implement, timeout: 1h }
    review: { node: review, timeout: 30m }
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: task.stage == "build"
    output: create-pr
    outcomes:
      done: { do: [{ stage.set: review }] }
  review:
    agent: reviewers                               # the agent starts, Alice decides when it cannot
    on: [stage.changed]
    when: task.stage == "review"
    output: read-only
    outcomes:
      approve: { do: [{ merge: { expect: { head: $pr.head } } }, { stage.set: done }] }
      changes: { do: [{ comment.put: $run.summary }, { stage.set: build }] }
settings:
  limits: { agent_runs_per_ticket: 10 }
```

Conditions are [CEL](https://cel.dev) expressions, checked before anything runs. `factory validate` needs no network
and no keys. Or let an agent write these files: the
[`factory-setup` skill](docs/configuration.md#with-the-factory-setup-skill) asks you a few questions first.

→ [Configuration](docs/configuration.md) · [groups](docs/groups.md) · [state of a process](docs/process-state.md)

## Draw the process

`workflow: [workflow.yaml, request.bpmn]` takes the order of the steps from a BPMN 2.0 diagram. Draw it in
[bpmn.io](https://demo.bpmn.io) or Camunda Modeler. `workflow.yaml` then says only who does each step.

**A request that comes by mail.** An agent estimates it, a budget is approved, failed tests send the work back, and two
reviews run side by side. [`request.bpmn`](docs/bpmn/request.bpmn)

![A request from mail: estimate, budget approval, build, tests, two parallel reviews](docs/bpmn/request.svg)

**A release.** Each component is built in a subtask of its own, another process checks the licenses, and the customer has
to agree in time. [`release.bpmn`](docs/bpmn/release.bpmn)

![A release: plan, build each component, check licenses, wait for the customer](docs/bpmn/release.svg)

There is no second engine behind it: a diagram becomes ordinary stages, nodes and rules when it loads. Timers, messages,
signals, subprocesses, compensation and [DMN decision tables](docs/dmn.md) work. An element that is not supported fails
`validate` with its name.

→ [BPMN](docs/bpmn.md) · [the complete example](docs/bpmn)

## Agents that start by themselves

An agent does not have to wait for a ticket. This one looks for news every hour and stays silent when there is none.
[`watch.bpmn`](docs/bpmn/watch.bpmn)

![Every hour: look for news, and send a message only if there are any](docs/bpmn/watch.svg)

| It can | Example |
| --- | --- |
| look around on a schedule and report only what matters | [`watch.bpmn`](docs/bpmn/watch.bpmn) |
| open a task for each mail, alert or call of a webhook | [`request.bpmn`](docs/bpmn/request.bpmn), [`workflow.yaml`](docs/bpmn/workflow.yaml) |
| hand work that it notices to another agent and go on | [ask another process](docs/process-state.md#ask-another-process) |
| split a big task into parts that wait for each other | [split a task](docs/process-state.md#let-an-agent-split-a-task) |
| study the closed tasks every night and propose a better factory | [`docs/retro`](docs/retro) |

→ [Proactive agents](docs/proactive-agents.md)

## One master chat

`factory mcp --operator` gives one agent the tools to run all your factories. You talk to it and to nobody else:

```sh
factory registry add path/to/factory       # once for each factory
echo '{ "mcpServers": { "factory": { "command": "factory", "args": ["mcp", "--operator"] } } }' > operator.json
claude --model haiku --tools "" --strict-mcp-config --mcp-config operator.json --allowedTools "mcp__factory"
```

```text
you     The export is slow for big customers, and the button says "Exprot".
agent   Two tasks in app: #412 the slow export, #413 the typo.
        …
agent   #413 is merged. #412 waits for you: the reviewer asks if 10,000 rows a page is fine.
you     Yes, go ahead.
```

It files and relays and does none of the work itself, so a small model is enough. An answer that decides something, such as a merge,
opens a dialog that only you can accept.

→ [Master chat](docs/master-chat.md)

## People stay in charge

- **A group answers for a step.** Its agent starts, and its people decide when it cannot, in a comment on the task.
- **Say it in your own words.** "Is the migration reversible?" goes to the agent that asked. `/dev rename the flag` goes
  to the developer.
- **Limits are built in.** Runs, rounds and cost for each ticket, and what happens at the limit.
- **Nothing is hidden.** `factory trace` shows how each step came to its result, down to the tool calls.
- **Strangers are not heard** unless you allow it: their comments do not reach an agent's prompt.

→ [Groups](docs/groups.md) · [trace](docs/observability.md)

## A thin core, and plugins

The core compiles the definition, decides and delivers. It knows three effects: move a task to a stage, start a run, cancel a
run. It names no tracker, no agent and no cloud, and a test fails when somebody adds one.

```mermaid
flowchart LR
  D["Your definition<br/>YAML · BPMN · DMN"] --> C
  subgraph C["Core"]
    direction TB
    A["Compile"] --> B["Decide<br/>pure, no I/O"] --> E["Deliver<br/>durable, retried"]
  end
  C <--> P1["Trackers · code hosts"]
  C <--> P2["Agents · executors"]
  C <--> P3["Surfaces · journals"]
  C <--> P4["Events · notifications"]
```

- **It survives a crash.** The state of a task is in your tracker. Locally and in Kubernetes a journal replays what was not finished.
- **A new agent CLI is a few lines of YAML.** A new tracker is a program in any language. Go is there for the rest.

→ [Write a plugin](docs/plugins.md) · [how it is built](docs/how-it-works.md)

## This factory builds itself

[`factory/`](factory) is the definition that delivers this repository: it takes its issues, writes the code, reviews
and merges it. Use it as the example of a real factory.

## Documentation

| | |
| --- | --- |
| **Start** | [Getting started](docs/getting-started.md) · [Configuration](docs/configuration.md) · [Commands](docs/cli.md) · [Glossary](GLOSSARY.md) |
| **Design the process** | [BPMN](docs/bpmn.md) · [DMN](docs/dmn.md) · [Groups](docs/groups.md) · [Process state](docs/process-state.md) · [Proactive agents](docs/proactive-agents.md) |
| **Run it** | [Master chat](docs/master-chat.md) · [Surfaces](docs/surfaces.md) · [Kubernetes](docs/kubernetes/README.md) · [Versions](docs/versions.md) · [Observability](docs/observability.md) |
| **Extend it** | [Plugins](docs/plugins.md) · [How it is built](docs/how-it-works.md) · [Architecture](docs/architecture.md) · [Rules for contributors](AGENTS.md) |

## Contribute

```sh
go build ./... && go vet ./... && go test -race -count=1 ./...
```

Read [AGENTS.md](AGENTS.md) first. It applies to people too. The license is [Apache 2.0](LICENSE).
