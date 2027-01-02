# Keep business rules in DMN

A [DMN](https://www.omg.org/dmn/) decision table says what follows from some values. People can read and edit it
in a modeler such as [dmn.io](https://demo.bpmn.io/dmn) without touching the process.

```yaml
# factory.yaml
workflow: [workflow.yaml, request.bpmn, approval.dmn]
```

`factory validate` reads every table and names the rule with a mistake.

## Make a decision

In a diagram, a business rule task with `camunda:decisionRef="approval"` does it. In YAML, an effect does:

```yaml
outcomes:
  done:
    do:
      - state.set: { key: estimate, value: $run.estimate }
      - decision.make: { decision: approval, key: approval }
```

The result is a [process value](process-state.md), so a later condition reads `state.approval`.

| Outputs of the table | Result |
|----------------------|--------|
| One | The value |
| Several | A map by the names of the outputs, such as `state.approval.who` |
| Any, with `COLLECT`, `RULE ORDER` or `OUTPUT ORDER` | A list, or a number with an aggregation |

Without a match the result is the default output, else `null`. In the last row it is an empty list, or `null` with an
aggregation other than `COUNT`.

## Names in an expression

An input expression such as `estimate.hours` reads the process values of the task. `input` of the effect adds more
names. A business rule task adds `task` with `id`, `title`, `labels` and `fields`. The result of a required decision has
the name of its variable. What nobody set is `null`, and no comparison with it is true.

## What is supported

| Part | Supported |
|------|-----------|
| Hit policies | `UNIQUE`, `FIRST`, `ANY`, `PRIORITY`, `COLLECT` with `SUM`, `MIN`, `MAX`, `COUNT`, `RULE ORDER`, `OUTPUT ORDER` |
| Input cells | `-`, values, `< 10`, `[1..5]`, `(1..5]`, `"a", "b"`, `not("a")`, `? * 2 > limit` |
| Expressions | Numbers, texts, `true`, `false`, `null`, lists, `a.b`, `+ - * /`, comparisons, `and`, `or`, `not()`, `in`, `if ... then ... else`, `count()`, `date("2026-12-01")` |
| Decisions | Tables, literal expressions, and decisions that need other decisions |

A name has no spaces. Other functions, contexts, loops and business knowledge models are errors. Two matches
under `UNIQUE`, or different ones under `ANY`, stop the task with an error that names the rules.
