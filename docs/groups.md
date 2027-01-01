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
| `people.logins` | People by login. When a person has several, list them for each tracker and VCS: `logins: { issues: [alice], gh: [alice-dev] }`. |

A person belongs to the group when either `access` or `logins` takes them.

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
