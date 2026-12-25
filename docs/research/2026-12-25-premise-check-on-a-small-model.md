# The premise check on a small model

Status: research record, 2026-12-25. Evidence for [ADR-0123](../adrs/0123-dispatch-waits-for-tracker-dependencies-and-an-opt-in-free-premise-check.md).

**Question.** Why does the premise check ask a person about every Work Item when its model is small, and what stops it?

**Method.** Qwen3.5 9B on llama-server, temperature 0, thinking off, the reply constrained to the check's JSON schema. Tickets written for this test, in Dutch and English, each labelled before the first run: `proceed`, `ask` or `too_big`. One call per ticket and variant, with the request `pkg/premise` sends.

## Results

A gateway that constrains a reply to a schema has the model write the fields in the schema's order. The schema was a Go map, and Go sorts a map's keys, so the model had to write `question` first, then `reason`, then `verdict`. A model that has just written a question then says `ask`.

| Variant | Clear tickets that proceed | Vague or contradicting tickets that ask | Large tickets called too big |
| --- | --- | --- | --- |
| `question`, `reason`, `verdict` (before) | 0 of 7 | not measured | not measured |
| `verdict`, `reason`, `question`, same instruction | 2 of 8 | 4 of 5 | 3 of 3 |
| `verdict`, `reason`, `question`, a rule and five examples | 7 of 8 | 4 of 5 | 3 of 3 |

* With the verdict first but the old instruction, the model still asked what the agent finds out by itself: where the calculation is, or whether a library is installed. The new instruction says to ask only when two developers would deliver different results, and that names, layout, formats and tests are the agent's.
* `reason`, `verdict`, `question` was dropped after its first clear ticket: the model wrote what could be missing, then asked for it.

The one contradiction in the first set stayed unseen: delivery is free from 25 euros, and costs 3.95 under 30. A sixth example, of a contradiction, was added. The shipped instruction then had nine tickets it was not written against:

| Kind | Right |
| --- | --- |
| Clear | 4 of 5; it asked for the present format of a date the ticket already gave |
| Vague or contradicting | 3 of 3 |
| Too large | 1 of 1 |

The contradiction between 25 and 30 euros still went through. The model finds "open on Sunday, say that we are closed", not one that takes a calculation.

In a running `ploegd` with this model as its check, a clear bug report opened its Shift and a vague one parked with its question.

## Limits

* One model, one quantisation, 25 short tickets by one author. It shows the direction, not a rate for a Team's own board.
* The false-bounce trigger of ADR-0123 stays the test for a Team that turns the check on.
