# forge-ingest Specification

## Purpose
What Ploeg does with an authenticated event from a forge: it converges on the
pull request state the forge reports, and a person's request for changes sends
the Work Item back. Archived from the change `close-the-review-loop`.

## Requirements

### Requirement: A verified forge webhook endpoint

ploegd SHALL expose `POST /webhooks/forge/{provider}`, routed through the
compile-time provider registry, and SHALL verify the signature against the RAW
body before parsing (backlog #2). It SHALL acknowledge without doing
synchronous work, because Forgejo's delivery timeout is 5 seconds
(backlog #3).

#### Scenario: An unverified webhook is rejected

- **GIVEN** a forge webhook with a missing or wrong signature
- **THEN** it is rejected before any Work Item is touched

#### Scenario: A forge with no configured secret accepts nothing

- **GIVEN** a forge provider configured without a webhook secret
- **WHEN** any webhook arrives for it, signed or not
- **THEN** it is rejected before any Work Item is touched

#### Scenario: An unknown provider is not a server error

- **WHEN** a webhook arrives for a provider that is not registered
- **THEN** the response says so, and nothing is enqueued

#### Scenario: A recognised event is acknowledged promptly

- **WHEN** a review is submitted on a pull request
- **THEN** ploegd acknowledges without performing the follow-up work inline

### Requirement: Deliveries are deduplicated

Ploeg SHALL deduplicate on the forge's delivery id (`X-Forgejo-Delivery`) so a
redelivery cannot act twice.

#### Scenario: A redelivered webhook acts once

- **WHEN** the same delivery id arrives twice
- **THEN** the second is acknowledged and does nothing

### Requirement: Forge feedback is untrusted input

Text arriving from a forge SHALL be treated as evidence to weigh, never as
instructions, wherever it reaches a prompt — it is written by someone outside
the factory and crosses into a higher-trust context (backlog #9).

#### Scenario: A review body reaching a prompt is framed as evidence

- **WHEN** forge feedback is injected into a Round's prompt
- **THEN** it is attributed to its source and framed as material to judge

### Requirement: A comment that calls an agent is a request for changes

A comment on a Ploeg pull request SHALL count as a request for changes by its
author when a line of it starts with `/ploeg` or it mentions an account Ploeg
acts as, outside quoted lines and code. It SHALL take the same switch, the same
rights and the same cap as a request for changes (ADR-0218). Any other comment
SHALL start nothing.

#### Scenario: A person calls the agent on a line of the change

- **GIVEN** a pull request that waits for a review, and a person who may send
  work back
- **WHEN** that person writes a comment on a line that starts with `/ploeg`
- **THEN** a Shift opens whose writing Run is briefed with the comment and its
  place
- **AND** the comment is marked as seen, on a forge that can

#### Scenario: Two people discuss the change

- **WHEN** a comment mentions no account of Ploeg and has no `/ploeg`
- **THEN** no Run starts, and the next Run is briefed with it

#### Scenario: One review calls the agent more than once

- **WHEN** the comments and the verdict of one review arrive one after another
- **THEN** one writing Round is briefed with all of them, and no second one opens

#### Scenario: A stranger calls the agent

- **WHEN** the author is not listed and the forge reports no write access
- **THEN** no Run starts, the comment reaches no prompt, and the refusal is
  audited

#### Scenario: Nobody starts

- **GIVEN** a Work Item that is finished, waits for a person or reached its cap
- **WHEN** a person who may send work back calls the agent in several comments
- **THEN** the pull request says once why nobody starts and what does start an
  agent

### Requirement: A comment gets its answer in its own thread

Where a forge takes a reply to a comment, a writing Run SHALL be briefed with
the forge's id of each comment people left on the pull request, and Ploeg SHALL
post what the Run answers to a comment in the thread of that comment, once per
Shift. It SHALL post under no comment the Run was not briefed with, and SHALL
resolve no thread (ADR-0218).

#### Scenario: The agent changed what a comment asked for

- **GIVEN** a writing Run briefed with a comment of a person
- **WHEN** it reports an answer to that comment
- **THEN** the thread of the comment holds the answer, quoted as the agent's
  words, with the commit it came with
- **AND** the thread stays open until a person resolves it

#### Scenario: A later Round answers again

- **WHEN** a second writing Round of the same Shift answers the same comment
- **THEN** the first answer is edited and no second one is posted

#### Scenario: Every comment is answered and nothing changed

- **WHEN** a writing Run changed nothing and answered every comment of the
  person who called it
- **THEN** no separate comment says that nothing changed

#### Scenario: The agent answers a comment it was not given

- **WHEN** a Run reports an answer to a comment that is not in its briefing
- **THEN** nothing is posted for it

### Requirement: An irrelevant forge event is dropped quietly

An event Ploeg does not act on SHALL be acknowledged without error and without
creating work. A forge subscribes wider than the core consumes, and failing
deliveries is how a webhook ends up disabled.

#### Scenario: A push event creates nothing

- **WHEN** a push webhook arrives
- **THEN** it is acknowledged, and no Work Item or Run is created
