# Getting started

## 1. Get the binary

```sh
git clone https://github.com/zaharchenko-evgeny/go-slop-factory && cd go-slop-factory
CGO_ENABLED=0 go build -o bin/factory ./cmd/factory && export PATH="$PWD/bin:$PATH"
```

`CGO_ENABLED=0` works because the SQLite driver is pure Go. The [releases](https://github.com/zaharchenko-evgeny/go-slop-factory/releases)
have binaries for macOS and Linux, but a release can be older than this page.

## 2. Run a factory without an API key

[`docs/hello`](hello) is a whole factory in three files. Its agents are shell scripts, and its tasks are in a SQLite file.

![Plan, build, a person decides, shipped](hello/hello.svg)

```sh
factory -C docs/hello validate             # checks the definition, without a network
factory -C docs/hello deploy               # sets up the state of the factory
factory -C docs/hello start --background   # the daemon
factory -C docs/hello task submit --title "Say hello" --body "Greet the factory."
factory -C docs/hello ui                   # http://127.0.0.1:8765, Ctrl-C ends it
```

After a few seconds the task is in `approve`. Nobody works on it: the people of the group `owner` were asked.

```sh
factory -C docs/hello task show T-1        # the log of the task, and the question
factory -C docs/hello task reply T-1 "Say it louder." --decision changes
factory -C docs/hello task reply T-1 "Great, ship it." --decision ship   # when it is back in approve
factory -C docs/hello trace T-1            # how each step came to its result
```

Clean up:

```sh
factory -C docs/hello stop
factory -C docs/hello undeploy --purge
```

What you saw:

| File | Says |
| --- | --- |
| [`hello.bpmn`](hello/hello.bpmn) | What follows what. |
| [`workflow.yaml`](hello/workflow.yaml) | Who does each step, and which outcomes it has. |
| [`factory.yaml`](hello/factory.yaml) | The tracker, the agents, the people and the machine. |

## 3. Put a real agent to work

Start a definition of your own. Keep it in a repository, its own or that of your project:

```sh
factory -C my-factory init my-factory --tracker github-issues --surface local --template minimal
```

Then let an agent ask you the questions and write the files:

```sh
factory skills install --agent claude --dir .
claude "/factory-setup"
```

Or edit them by hand, with [Configuration](configuration.md) and `factory plugins` beside you. Either way, look before you
start:

```sh
factory -C my-factory doctor          # also checks prompts, skills and environment variables
factory -C my-factory deploy --plan   # what would change, and changes nothing
factory -C my-factory deploy
factory -C my-factory start
```

An agent acts with the rights of the process it runs in. The executor `worktree` gives it a checkout and no isolation: use
`docker`, `docker-sandbox` or `pod` for tasks that you do not trust.

## 4. Where to go next

- Talk to one agent instead of to each factory: [Master chat](master-chat.md).
- Draw your own process: [BPMN](bpmn.md).
- Let agents start by themselves: [Proactive agents](proactive-agents.md).
- Say who decides: [Groups](groups.md).
- Move the factory off your laptop: [Kubernetes](kubernetes/README.md).
