---
status: proposed
date: 2026-12-29
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# A tracker binding may choose other agents for the items that carry a label

## Context and Problem Statement

A tracker binding says which agents do the work of its Scope, Role by Role ([ADR-0216](0216-an-admission-or-a-tracker-binding-may-choose-a-harness-and-a-model-for-each-role.md), [ADR-0218](0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md)). Every item in the Scope gets the same ones. Not every item needs them: a change to payments deserves a stronger builder and a stricter reviewer than a corrected sentence.

People already mark that difference in their tracker, with a label. On 2026-12-29 the owner approved a concept in which a Team page has lines for that: label *payments*, then who builds, tests and reviews.

How does an item get other agents than the rest of its Scope, and who decides which?

## Decision Drivers

* A person sees beforehand which agents an item gets, from its labels alone.
* One rule decides. Two lines that both fit never mix.
* A tracker label grants nothing that the Team did not already allow.
* Tracker items have no consumer that must be awake when they are assigned.

## Considered Options

* **A binding holds choices per label, and the first line that fits decides**
* The consumer watches each new Work Item and changes its choices
* The binding of a second Scope, one List per kind of work
* A special label per agent, such as `agent/strong-builder`

## Decision Outcome

Chosen option: "**a binding holds choices per label, and the first line that fits decides**", because it keeps the choice where the binding's other choices are, is decided in one place at Assignment, and asks nobody to label differently than they do.

1. **The request.** A tracker binding can carry `rolesByLabel`: a list of at most 20 entries, each a `label` and `roles`. `roles` has the form, the rules and the refusals of the binding's own `roles`. The Teams read says `rolesByLabel: true`.
2. **What fits.** An entry fits an item that carries its label, compared as a whole and without looking at capitals. The first entry that fits decides, in the order of the list. The order of the item's labels does not count.
3. **What it replaces.** For each Role the entry names, its choice goes before the whole choice in `roles` and is not merged with it. A Role the entry leaves out keeps what `roles` says.
4. **When.** At Assignment, together with the Work Target. The Work Item keeps what it got, so a label that is added or removed later changes nothing until the item is assigned again.
5. **Unread labels.** When Ploeg cannot read an item's labels from the tracker, it decides with the labels the event carried, or none. The work then starts with the binding's own `roles`. It is not refused: no repository depends on it.
6. **`repo/` labels.** They choose a repository ([ADR-0038](0038-a-tracker-label-may-select-a-pre-registered-work-target.md)) and are refused here, so one label never does both.
7. **Authority.** Whoever may label an item can choose between the entries that a consumer with `bindScopes` wrote, and nothing else. Every entry was admitted for its Team and Role when it was written.
8. **Storage.** A new column `label_choices` on `tracker_bindings` holds the list, with the instructions beside each entry. Dashboards cannot read it, as with a binding's `label`. The audit log records the entries without the instructions.

### Consequences

* Good, because a List needs no second List to give some work to other agents.
* Good, because a consumer that is down changes nothing about who does the work.
* Bad, because a mistyped label silently means the usual agents. A consumer can offer the labels it reads on the Scope's items ([ADR-0196](0196-an-operator-consumer-reads-a-tracker-connections-scopes-and-items-through-ploeg-and-holds-no-tracker-credential.md)).
* Neutral, because an Admission has no `rolesByLabel`. Whoever starts work there names the agents.
* Neutral, because a consumer that replaces a binding without the field removes the choices, as with every other field of a binding.

### Confirmation

* `go test ./pkg/work/`, `label_choice_test.go`: the first line that fits decides, for the Roles it names, whatever the order and the capitals of the item's labels.
* `go test ./pkg/target/`, `resolver_test.go`: the same for a rule's own repository, its default and a `repo/` label.
* `go test ./pkg/httpapi/`, `role_choices_test.go`: from binding to Work Item with labels read from the tracker, the reads against the published schema, the audit log, and each refusal.

## Pros and Cons of the Options

### The consumer changes each new Work Item

* Good, because Ploeg needs nothing new.
* Bad, because the first Run may have started before the consumer looks, and every consumer would need its own rules.

### One List per kind of work

* Good, because it works today.
* Bad, because it makes people sort their board by agent, and an item can only be in the right List after somebody moved it.

### A label per agent

* Good, because the item says exactly who works on it.
* Bad, because the tracker fills with names of agents that change, and a removed agent leaves dead labels behind.

## Re-evaluation triggers

* People want a line to fit on more than a label, such as a priority, an assignee or the files a task touches.
* A binding reaches the limit of 20 entries.
* A person expects a label they add after Assignment to change who does the next Round.

## More Information

* 2026-12-29: the owner approved the concept with "Other agents for some work". Built on that request; this record waits for the owner's acceptance.
* Code: [`pkg/work/label_choice.go`](../../pkg/work/label_choice.go), [`pkg/target/resolver.go`](../../pkg/target/resolver.go), [`pkg/httpapi/label_choices.go`](../../pkg/httpapi/label_choices.go), [`pkg/store/label_choices.go`](../../pkg/store/label_choices.go).
