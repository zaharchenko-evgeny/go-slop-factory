# Groups: who answers for a step

A role says **how an agent works**: its prompt, skills and tools. A group says **who answers for something**, and
its members are agents, people or both:

```yaml
# factory.yaml
agents:
  reviewer: { role: reviewer, model: opus }
  approver: { role: approver, model: opus }
groups:
  reviewers:
    agents: [reviewer]
    people: { access: member }
  approvers:
    agents: [approver]
    people: { logins: [alice, bob] }
```

| Key | Description |
|-----|-------------|
| `agents` | Names from `agents:`. |
| `people.access` | `member`: everyone with access to the repository or the project. `anyone`: also strangers. |
| `people.question` | The comment that asks them in a step without an agent. |
| `people.state` | A process value with logins, such as `owner` for `state.owner`. |
| `people.logins` | People by login. When a person has several, list them for each tracker and VCS: `logins: { issues: [alice], gh: [alice-dev] }`. |

A person belongs to the group when `access`, `logins` or `state` takes them.

The factory does not read teams from GitHub, LDAP or another directory. A step can: it stores the logins, and the
group reads them from the task.

```yaml
# workflow.yaml: members of a team decide
nodes:
  find-owners:
    agent: script
    settings: { command: 'factory outcome done --owners "$(gh api orgs/acme/teams/platform/members --jq "[.[].login]")"' }
    outcomes: { done: { do: [{ state.set: { key: owners, value: $run.owners } }] } }
# factory.yaml
groups:
  owners: { people: { state: owners } }
```

Who sets the value decides who may answer, so let a script set it where that matters, not an agent.

## Conditions

Use them in any CEL expression of `workflow.yaml` or of a BPMN diagram. The name is a literal, so
`factory validate` reports a group that does not exist.

| Condition | True when |
|-----------|-----------|
| `approvedBy("reviewers")` | A member, agent or person, approved the current commit of the pull request, and no member asks for changes to it. The last verdict of each member counts. |
| `approvedByPerson("reviewers")` | The same, counting people only. |
| `answeredBy("reviewers")` | A person of the group commented since the task entered its stage. |

```yaml
rules:
  - id: merge
    on: [pr.reviewed, ci.updated]
    when: task.stage == "review" && approvedBy("reviewers") && approvedByPerson("approvers") && pr.ci == "green"
    do:
      - merge: { expect: { head: $pr.head } }
```

## A group performs a step

Name a group where a node names its agent, or give a BPMN lane the name of a group:

```yaml
# workflow.yaml
stages:
  working: { approval: { node: approval, timeout: 20m } }
nodes:
  approval:
    agent: approvers
    on: [stage.changed]
    when: task.stage == "approval"
    outcomes:
      merge: { description: The change is safe., do: [{ stage.set: merged }] }
      reject: { do: [{ stage.set: rejected }] }
```

| Members | What happens |
|---------|--------------|
| One agent and people | The agent starts. When it cannot decide, it reports the outcome `hand-over`, which the factory adds to the node, and the people of the group are asked. |
| People only | They are asked as soon as the task enters the step. |
| One agent only | The same as naming the agent. |
| Several agents | `factory validate` reports an error, because nothing says which of them starts. |

The question is a comment on the task. An agent that hands over writes it: its summary is posted word for word, and
the factory only tells it whom to mention and which answers count. How to write is up to its role. In a step without
an agent the factory asks with a short text of its own, or with yours:

```yaml
groups:
  owners:
    people:
      logins: [alice]
      question: "{people}, can we release this? Answer with one of these on the first line:\n\n{answers}"
```

`{step}` is the name of the step. A person answers with a comment that
has one outcome alone on its first line, for example `merge` or `/merge`, and may add the reason below it. An
answer through an agent or `factory task reply <ref> "Checked the invoices, go ahead." --decision merge` can be any
text: the choice travels in an HTML comment at its end, which GitHub does not show. The factory then applies that outcome of the node, as if the agent had reported it with the reason as its summary.

- A person may answer before the agent is done. The factory then stops the agent.
- Where several steps of one stage wait for people, as in parallel branches, the answer also names the step:
  `merge approval`. The question shows what to write.
- An outcome that leaves the task in the step is applied once for each answer, and people can answer again.
- Only people of the group count, and only comments since the task entered the stage.
- While people are asked, the timeout of the stage does not count, and the agent starts again only to
  [read a reply](#talk-to-the-agents). To limit the wait, use a timer on the BPMN step, or a rule.
- People can choose only outcomes that need nothing but `--summary` or `--note`.
- An agent that fails does not hand over. That goes by the retries and the timeout of the stage.
- To also notify somebody, add effects to the outcome: `hand-over: { do: [{ notify: ... }] }`. It must not set the stage.
- The step must say when it is under way: it is the `node` of a working stage, or its `when` tests the task and
  not the event.

## Talk to the agents

People need not know the names of the outcomes. Nothing has to be set up for it: the process says already who takes
part and what comes next.

| A person of the group writes | What happens |
|------------------------------|--------------|
| `merge`, alone on the first line | The outcome `merge`. |
| `/dev rename the flag` | The outcome that leads to the step of the agent `dev`, with the comment as the reason. From there on everything goes as if the reviewer had asked for the changes, with the same limits on rounds and cost. |
| Anything else, such as “is the migration reversible?” or “fine, go ahead” | The agent that asked starts again and reads it. It reports the outcome the person means, or hands over again with its answer. |

- `/dev` or `@dev` is the name from `agents:` and has to begin the comment. It works when exactly one outcome of the step
  leads to that agent. On GitHub `@dev` also notifies the account of that name, so prefer `/dev`.
- Agents call each other by reporting an outcome, and for work beside their own [by opening a
  subtask](process-state.md#ask-another-process).
- In a group without an agent nobody reads free words, so there only an outcome or a call counts.
- An outcome that the agent reports after such a comment is its own. Where only the word of a person may
  decide, keep a condition such as `approvedByPerson` on the merge.

## Reviews of agents

Agents usually share one token, so a login does not tell them apart. An agent approves with the effect `review.put`
of its outcome, and the factory records which agent it was.

## Outsiders

Without any group, only people with access count. Comments and reviews of anyone else do not wake a task, do not
approve anything and do not reach the prompt of an agent. Name a person in `logins` or set `access: anyone` to
hear them. `access: anyone` opens the prompts to strangers: on a public repository, whoever can comment can then
try to talk your agents into something.

The tracker or the VCS says who has access. GitHub does. `sqlite` and `markdown` are on your own machine, and
YouTrack and `exec` adapters do not report it, so there everyone counts.

What this does not cover:

- An agent that reads the issue or the pull request itself, for example with `gh`, sees every comment.
- The title and the body of a task reach the agent whoever wrote it. Start work on a label, not on a new issue.
- The factory does not check who set a label. GitHub lets only people with the triage role do it.
