---
name: to-tickets
description: Break a plan, spec, or the current conversation into a set of tracer-bullet tickets, each declaring its blocking edges, which the factory publishes to the configured tracker and links.
disable-model-invocation: true
---

# To Tickets

Break a plan, spec, or conversation into a set of **tickets**: tracer-bullet vertical slices, each declaring the tickets that **block** it.

The factory ticket in the trigger is the input. You never publish or edit tickets: report one outcome instead.

## Process

### 1. Gather context

Work from whatever is already in the conversation context. If the user passes a reference (a spec path, an issue number or URL) as an argument, fetch it and read its full body and comments.

### 2. Explore the codebase (optional)

If you have not already explored the codebase, do so to understand the current state of the code. Ticket titles and descriptions should use the project's domain glossary vocabulary, and respect ADRs in the area you're touching.

Look for opportunities to prefactor the code to make the implementation easier. "Make the change easy, then make the easy change."

### 3. Draft vertical slices

Break the work into **tracer bullet** tickets.

<vertical-slice-rules>

- Each slice cuts a narrow but COMPLETE path through every layer (schema, API, UI, tests): vertical, NOT a horizontal slice of one layer
- A completed slice is demoable or verifiable on its own
- Each slice is sized to fit in a single fresh context window
- Any prefactoring should be done first

</vertical-slice-rules>

Give each ticket its **blocking edges**: the other tickets that must complete before it can start. A ticket with no blockers can start immediately.

**Wide refactors are the exception to vertical slicing.** A **wide refactor** is one mechanical change (rename a column, retype a shared symbol) whose **blast radius** fans across the whole codebase, so a single edit breaks thousands of call sites at once and no vertical slice can land green. Don't force it into a tracer bullet; sequence it as **expand–contract**. First expand: add the new form beside the old so nothing breaks. Then migrate the call sites over in batches sized by blast radius (per package, per directory), each batch its own ticket blocked by the expand, keeping CI green batch to batch because the old form still exists. Finally contract: delete the old form once no caller remains, in a ticket blocked by every migrate batch. When even the batches can't stay green alone, keep the sequence but let them share an integration branch that all block a final integrate-and-verify ticket; green is promised only there.

### 4. Check the breakdown

Nobody approves the breakdown, so check it yourself before you report it:

- Is each ticket worth a pull request of its own, and small enough for one?
- Does each ticket only depend on tickets that genuinely gate it?
- Do all tickets together deliver everything the task asks for, and nothing else?

### 5. Hand the slices to the factory

You write no ticket. When your node has an outcome that takes `parts`, report the slices there in delivery order. The factory creates them, links them to this task and starts each one when those before it are done:

```json
[
  {"title": "Store the address of a customer", "body": "..."},
  {"title": "Show the address in the order", "body": "...", "environment": "shop", "after": ["Store the address of a customer"]}
]
```

- `title`: names the result. Every title is different. When the task was split before, report only what is missing, under titles that no earlier ticket has.
- `body`: passes intake by itself, for a reader who sees only this ticket: what to build, acceptance checks, and what is left to the other tickets.
- `after`: the titles of earlier tickets that must be merged first, also those of other projects. Leave it out when there are none.
- `environment`: the project whose repository the ticket changes, when it is not the one of this task. The outcome lists the projects. One ticket changes one project.

The summary tells the owner in a few sentences how you cut the task and why in this order.

When your node has no such outcome, report the size the ticket really has and say in one line why it does not fit in one slice.

Work the **frontier**: any slice whose blockers are all done. For a purely linear chain that means top to bottom.

<ticket-body-template>

## What to build

The end-to-end behaviour this ticket makes work, from the user's perspective, not layer-by-layer implementation.

## Acceptance criteria

- [ ] Criterion 1
- [ ] Criterion 2

## Not in this ticket

What the other tickets deliver, if a reader could expect it here.

</ticket-body-template>

Avoid specific file paths or code snippets: they go stale fast. Exception: if a prototype produced a snippet that encodes a decision more precisely than prose can (state machine, reducer, schema, type shape), inline it and note briefly that it came from a prototype. Trim to the decision-rich parts, not a working demo, just the important bits.
