# Master chat: one agent for all tasks

You can talk to every factory through its tracker. With several factories, it is easier to talk to one agent that knows
them all.

```mermaid
flowchart LR
  You <--> Chat["Your agent<br/>small model, no shell"]
  Chat <-->|"factory mcp --operator"| F1["Factory app"]
  Chat <--> F2["Factory docs"]
  Chat <--> F3["Factory ops"]
```

You tell it what you need. It puts the task into the right factory, tells you what waits for you, and carries your
answers back. It does none of the work itself, so a small model is enough.

## Start it

Register the factories:

```sh
factory registry add path/to/app-factory
factory registry list
```

It picks the factory by its name and `description` in `factory.yaml`, so write a good one. Then put this in a file, here
`operator.json`:

```json
{ "mcpServers": { "factory": { "command": "factory", "args": ["mcp", "--operator"] } } }
```

Start Claude Code with these tools and no others:

```sh
claude --model haiku --tools "" --strict-mcp-config --mcp-config operator.json --allowedTools "mcp__factory"
```

Any other client that speaks MCP works too.

## What it can do

| Tool | Action |
| --- | --- |
| `list_factories`, `list_tasks`, `show_task` | What there is, where each task stands and what it waits for. |
| `submit_tasks` | Create one or more tasks, which can block each other. |
| `reply_to_task` | Send your answer to a question. |
| `move_task`, `control_factory` | Change the stage of a task. Start, stop, halt or resume a factory. |
| `watch` | Wait, up to 25 minutes, until something needs you. |

## What only you can do

An answer that decides something (a merge, any comment that can choose an outcome), a move and a change of a
factory open a dialog that only you can accept. The server asks for it through MCP elicitation, not through the
model. A client without elicitation gets a refusal with the command to run by hand, and so does `claude -p`, where
nobody can answer. This holds only while the agent has no shell: with one it can run `factory task reply` itself.

## In whose name it answers

On GitHub and YouTrack the answer is a comment from your own account, so a group sees your login. When the factory
works with an account of its own, name the variable with your token in the tracker:

```yaml
trackers:
  gh: { adapter: github-issues, repo: acme/app, token_env: GITHUB_TOKEN, reply_token_env: MY_GITHUB_TOKEN }
```

Export the token only where you start the agent, never in the cluster. Without `reply_token_env` the token of the
factory is used, or your `gh` login. A review of a pull request is still yours to give on the site.

## How it writes

How the agent words your tasks and answers is a setting of the factory, the role with the name `operator`:

```yaml
roles:
  operator: { prompt: roles/operator.md } # such as "In Russian, one or two sentences, as in a chat."
```

## Be told when something needs you

The agent calls `watch` and waits. Without an agent, `factory watch` prints the same changes, a line for each:

```sh
factory watch --attention --timeout 0          # only what needs a person, until you stop it
factory --json watch --once                    # for a script
```

`--only` limits the server to some factories, and two agents at a time need a `--cursor` each. Both flags work for `watch`
too.

## With a shell

An agent that has a shell can do everything the command line can, and more than you may want. For that case there is the
`factory-orchestrator` skill:

```sh
factory skills install --agent claude --dir .
```

It asks before it deploys, stops or removes something, but only because its text says so. The dialogs above are enforced
by the server.

## Talk inside a task

The chat is a shortcut, not a second place for decisions: questions and answers stay comments on the task. People can also
write there themselves, and call an agent by its name, as in `/dev rename the flag`. See
[Talk to the agents](groups.md#talk-to-the-agents).
