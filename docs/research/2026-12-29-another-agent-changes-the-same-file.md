# What a small model does when another agent changes the same file

Status: research record, 2026-12-29. Evidence for [ADR-0220](../adrs/0220-an-agent-is-told-things-at-its-next-step-and-says-things-while-it-works-and-ploeg-passes-nothing-on-by-itself.md).

**Question.** Does an agent do something with what it is told about the agent beside it, and what does it have to be told?

**Method.** ploegd, two workers, a forge, a gateway and an operator consumer that passes messages on, as processes on one machine with live messages on. The agent is Pi, the model Qwen3.5 9B on llama-server. The repository is an invented command line shop with one command. Two Work Items start at once: the command `order` keeps an order, the command `total` says what an order costs. Each ticket says what its own command does. The second one also says that another task builds `order` at the same time. Neither says how an order is stored.

## Results

### Whole Runs

* No agent said anything to another, in five Runs of 50 to 95 minutes: three with only the prompt that asks for it, two that were also asked once, right after their first change. Asked, one agent noted that the other might need its format and went on with its tests. The other ignored the question.
* No agent stated which files it planned to change. The worker read them from the checkout, and ploegd knew within a minute that both changed `shop/orders.py`. The model took minutes over a step, so the agents read it at their next step, 7 and 23 minutes later.
* Both reacted to that warning by looking for the other's version: `git fetch` and `git rebase origin/main` in one, `git log` in the other. It was on no branch yet. Both went on, and the repository ended with two modules of the same name: one keeps a list with the items of each order in `orders.dat`, the other a map with one total in `orders.json`.

The Runs were stopped before they delivered: on this machine the model writes 1.5 tokens a second for each agent.

### One moment, twelve times

The conversation of the `total` agent was cut right after it had written its own `shop/orders.py`. From there the model was asked for its next step, four times each, with at most 900 tokens an answer: with nothing, with the warning that another agent changes the same files, and with the warning and the other's patch ([`overlapChange`](../../pkg/httpapi/run_messages.go) with edits).

| The agent is told | Goes on with its own format | Moves to the other's format |
| --- | --- | --- |
| Nothing | 4 of 4 | 0 of 4 |
| The other changes the same files | 4 of 4 | 0 of 4 |
| The same, and how the other changed them | 0 of 4 | 4 of 4 |

With the patch, two answers rewrote the module in the other's format at once, one of them with the other's fields under its own file name. Two said that they would and opened their own file first.

## What follows

* A warning alone does not change what this model does. The patch does.
* What an agent needs from the one beside it should not depend on either of them saying something. Ploeg reads it from the two checkouts.
* This says nothing yet about the result: whether two pull requests then fit together, what it costs, and whether a larger model speaks by itself. That is the measurement ADR-0220 waits for.
