# Published contracts

The versioned, machine-readable seams of Ploeg (backlog #59). Go types in
`pkg/harness` are pinned to these schemas by `pkg/harness/contract_test.go`;
change either side and the test tells you.

| File | Contract |
|---|---|
| [taskspec.v1.schema.json](taskspec.v1.schema.json) | Harness input: what a run knows (work item, repo, branch, trace id, and the brief of the OpenSpec change the Work Item names). Credentials never travel here (R8). |
| [outcomereport.v1.schema.json](outcomereport.v1.schema.json) | Harness output and the body of `POST /api/v1/runs/{token}/outcome`. Stuck requires a reason (R4). The optional `createdWorkItems` carries the Work Items a Run proposes ([ADR-0031](../adrs/0031-runs-create-work-items-held-for-approval-within-limits.md)). The optional `verification` is the worker's own record of the checks it ran on a writing Run; the worker discards any value an agent sent. |
| [checkpoint.v1.schema.json](checkpoint.v1.schema.json) | The durable progress record (shared by TaskSpec, OutcomeReport, and the checkpoint endpoint). |
| [run-api.v1.schema.json](run-api.v1.schema.json) | All run-API message bodies (claim/renew/checkpoint/outcome/transcript), and the Run identity a declared plugin receives: its claims and the key set that verifies it ([ADR-0149](../adrs/0149-a-declared-plugin-may-receive-a-signed-run-identity-that-names-its-run-and-authorizes-nothing.md)). |
| [operator-api.v1.schema.json](operator-api.v1.schema.json) | Authenticated, team-scoped read projections of teams, activity summaries, work items, shifts, runs, the Run list, a Run's transcript ([ADR-0090](../adrs/0090-a-runs-agent-session-is-kept-as-a-bounded-redacted-transcript.md)), its tool calls and how each agent did ([ADR-0235](../adrs/0235-ploeg-keeps-every-tool-call-of-a-run-without-its-text-and-says-why-a-failed-one-failed.md)), checkpoints and snapshot audit pages; the delivery facts of a Work Item and the facts list, and the keyed pull request comment ([ADR-0079](../adrs/0079-run-cards-belong-to-the-consumer-and-ploeg-supplies-delivery-facts.md)); Asks and the Ask Allowance ([ADR-0082](../adrs/0082-an-ask-is-a-read-only-run-outside-the-shift-paid-from-a-periodic-allowance.md)); the Admission of a manual-origin Work Item ([ADR-0102](../adrs/0102-an-operator-consumer-admits-work-items-that-ploeg-worker-executes.md)); the claim of a client-carried Run by the person it acts for ([ADR-0112](../adrs/0112-a-claude-environment-run-uses-the-claude-login-of-the-person-it-acts-for.md)); taking, handing in and handing back a Run on a person's own computer ([ADR-0230](../adrs/0230-a-person-does-a-writing-run-on-their-own-computer-and-the-forge-decides-what-they-delivered.md)); the release and served contract versions ([ADR-0147](../adrs/0147-ploeg-serves-the-major-of-each-contract-and-keeps-its-consumers-two-newest-lines-working.md)). |
| [deploy-api.v1.schema.json](deploy-api.v1.schema.json) | `POST /api/v1/deploys`: a pipeline reports that a commit is live in an environment, with its own bearer token ([ADR-0047](../adrs/0047-ploeg-learns-where-a-merged-change-is-deployed-from-a-generic-deploy-endpoint.md), [how-to](../how-to/send-deploys-from-a-pipeline.md)). |
| [change-proof.v1.schema.json](change-proof.v1.schema.json) | The report a repository's CI job leaves at `change-proof/report.json` so that Ploeg can show a person the change: a film, pictures and a result per acceptance criterion ([ADR-0217](../adrs/0217-ploeg-has-the-change-shown-after-ci-passed-and-before-a-person-is-asked-to-review.md), [how-to](../how-to/show-a-change-before-review.md)). |
| [tracker-execution.md](tracker-execution.md), [v1 schema](tracker-execution.v1.schema.json) | Scoped source lookup and exclusive operator binding of an existing pristine tracker Work Item. |
| [acp-profiles.md](acp-profiles.md) | The `acp` harness profiles: launch command, gateway wiring, instruction files and approval mapping per agent, and what an image needs to run them. |
| [executor.md](executor.md) | The executor SPI: what any launcher (KEDA, CronJob, agent-sandbox, a human with curl) must and must not do. |
| [credential-gateway.md](credential-gateway.md) | The credential gateway of [ADR-0197](../adrs/0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md) (proposed, opt-in): how it proves itself to ploegd, the gateway claim, the grants and audit routes, its route families and refusals. |

## Schema identifiers

Every schema's `$id` is `https://ploeg-hq.github.io/ploeg/contracts/<file name>`, and schemas refer to each other by relative `$ref`s, which resolve against it ([ADR 0191](../adrs/0191-contract-schemas-are-identified-by-their-url-on-the-projects-github-pages-site.md)). [The contract pages workflow](../../.github/workflows/contract-pages.yml) publishes the schemas of `development` to that address, with an index at [ploeg-hq.github.io/ploeg/contracts/](https://ploeg-hq.github.io/ploeg/contracts/), whenever they change. Pages serves trunk; pin a release through its contract bundle below. A consumer that compiles schemas offline maps that prefix to its local copies, as `contractsLoader` in `pkg/harness/contract_test.go` does; `TestEverySchemaIDIsItsPublishedURL` keeps every `$id` on it.

## The contract bundle

Every release also publishes these contracts as one OCI artifact, so a consumer pins a released Ploeg by version and digest instead of checking out its source ([homelab ADR-0069](https://forgejo.webgrip.dev/webgrip/homelab-cluster/src/branch/main/docs/techdocs/docs/adr/adr-0069-one-delivery-contract.md), layer 4). A consumer reads it for its contract tests, its glossary, its decision records and the Ploeg pages it republishes in its own documentation.

| | |
| --- | --- |
| Reference | `ghcr.io/ploeg-hq/ploeg-contract:<version>`, the release tag without its `v` |
| Artifact type | `application/vnd.ploeg.contract.v1+json` |
| Layer | one `application/vnd.ploeg.contract.layer.v1.tar+gzip`, `ploeg-contract-<version>.tar.gz` |
| `ploeg-contract.json` | `schemaVersion` 1, `name`, `version`, `commit` (the tagged commit) and `source` |
| `docs/` | every tracked file under `docs/`: these schemas, the domain model, the ADR ledger and the guides |
| `pkg/`, `cmd/` | the non-test Go files, which define the codes no schema lists yet (Shift close reasons, `needs_human` reasons, audit actions) |
| `files.txt` | every tracked path at the tag, one per line, so a consumer can check a link into a file the bundle leaves out |

[scripts/contract-bundle.sh](../../scripts/contract-bundle.sh) builds the whole OCI artifact from a checkout of the tag, not only its layer: `git archive` with the Git settings that change its output pinned (`tar.umask`, `core.autocrlf`, `core.eol`, `core.attributesFile`), GNU `gzip -n -9`, and `oras push --oci-layout` with annotations taken from the commit, so `org.opencontainers.image.created` is the commit's committer date. A build prints the manifest digest a consumer pins, `ghcr.io/ploeg-hq/ploeg-contract:<version>@sha256:…`, and any checkout of the tag prints the same one. [The contract bundle workflow](../../.github/workflows/contract-bundle.yml) publishes it: the release candidate workflow calls it for each candidate, a successful `Release` run for a stable tag starts it, and a maintainer can dispatch it for an existing tag ([ADR 0117](../adrs/0117-every-release-publishes-a-contract-bundle-for-consumers.md)). Publishing copies the built layout with `oras cp`, so the registry holds exactly the manifest the build printed. It never overwrites a tag that resolves to another manifest digest, and a re-run that finds the same digest succeeds without pushing.

- `bash scripts/contract-bundle.sh build v0.x.y <checkout>` writes the archive and the OCI layout to `dist/contract-bundle/` and prints the digest, without publishing. Pin a consumer to that digest only after `reproduce` confirms it: a digest from a hand-run `oras push` with other annotations names a manifest the registry never holds.
- `bash scripts/contract-bundle.sh reproduce v0.x.y <checkout>` builds and compares the digest with the published tag, anonymously, and prints both manifests when they differ.
- [scripts/test-contract-bundle.sh](../../scripts/test-contract-bundle.sh), part of `mise run verify`, checks the contents, builds a second time under another umask, time zone and hostile Git configuration and requires the same archive and manifest digest, and checks that the build refuses a checkout that is not at the tag, has local changes or has a `.git/info/attributes`.
- The `contract-bundle-reproducible` CI job runs [scripts/reproduce-published-contract-bundle.sh](../../scripts/reproduce-published-contract-bundle.sh) on every pull request and trunk push. It takes the newest `v*` tag that is an ancestor of `HEAD` (`git describe --tags --match 'v*' --abbrev=0`) and runs `reproduce` for it, so it follows each release without anyone moving a pin. A tag whose bundle is not published yet, because its release is still running, gives way to the tag before it; any other registry error, and any digest mismatch, fails the job. A pull request that alters the bundle on purpose fails this job and says so; it changes future digests only and never republishes a tag.

The workflow publishes the bundle only once `proxy.golang.org` lists the tag and serves its `.info` and `.mod`, and `sum.golang.org` records it, so a consumer that sees the bundle can also resolve the Go module at the same version. [scripts/go-module-published.sh](../../scripts/go-module-published.sh) polls every 15 seconds for up to 10 minutes and fails the job, so no bundle and no consumer update follow, when the module never appears. [scripts/test-go-module-published.sh](../../scripts/test-go-module-published.sh), part of `mise run verify`, runs it against a local fake proxy.

## Contract versions and consumer expectations

Each contract's version is its major: `<name>.v<N>.schema.json` is major N, and a file without `.v<N>.` names its major in its title ([ADR 0147](../adrs/0147-ploeg-serves-the-major-of-each-contract-and-keeps-its-consumers-two-newest-lines-working.md)). [pkg/contracts](../../pkg/contracts/contracts.go) lists every served contract and major; `go test ./pkg/contracts/` fails when it and these files disagree.

`GET /api/v1/operator/version` answers `versionResponse` to any configured operator consumer, whatever its team scope:

```json
{"schemaVersion": "1.0", "ploeg": "0.2.0-rc.51", "contracts": [{"name": "operator-api", "versions": [1]}]}
```

`ploeg` is the release `ploegd` was built with, or `unknown`. A consumer compares `contracts` with the majors it requires and refuses to run against a Ploeg that does not serve one of them. A Ploeg that answers 404 here predates the route and serves major 1 of every contract it has. Two majors of one contract are listed only during the overlap minor of a breaking change.

A consumer records what it relies on in `consumers/<consumer>/<major>.<minor>.json`, one file per release line, at most its two newest lines. Every change to Ploeg runs every file (`TestEveryRecordedConsumerExpectationHolds` in `pkg/httpapi`), so a change that breaks a recorded consumer fails CI with the consumer, the request and the value named. The format, decoded strictly:

| Field | Meaning |
| --- | --- |
| `schemaVersion` | `1` |
| `consumer`, `line` | the directory and file name, such as `acme` and `0.4` |
| `requires[]` | `{"contract": "operator-api", "version": 1}`: each contract and major the consumer needs |
| `interactions[].contract`, `method`, `path` | one request the consumer sends; `{name}` marks a path parameter, and a path has no query |
| `interactions[].request` | `{"definition": "requeueRequest", "example": {…}}`: a body the consumer sends, which must still validate |
| `interactions[].response` | the response definition the consumer parses |
| `interactions[].reads[]` | `{"pointer": "/items/*/title", "types": ["string"], "required": true}`: a value the consumer reads (`*` is every array item or map value), the JSON types it accepts there, and whether it needs the value present |

The check does not compare enum values: a consumer must treat an unknown value as unknown. A consumer adds its new line by pull request and removes its oldest in the same change. When its expectation fails, fix the change or add a new major; editing the expectation to pass needs that consumer's agreement. A consumer can run the same check against a released Ploeg from the Go module with `consumers.Provider` and `(*httpapi.Server).ServesRoute`.

## Versioning policy

- **The whole policy** for every surface, with deprecation windows, rollback and supported version pairs, is [the compatibility policy](../ops/compatibility.md) ([ADR-0134](../adrs/0134-ploeg-keeps-each-release-compatible-with-the-one-before-and-removes-only-after-a-deprecated-minor.md)). `go test ./internal/compat/` compares these schemas with the newest release tag and fails on a break not recorded in [breaking-changes.yaml](breaking-changes.yaml).
- **v1 is frozen.** Additive *optional* fields are allowed (with a schema
  update in the same commit); renames, removals, type changes, or new
  required fields are v2 — a new schema file and explicit adapter
  negotiation, not an edit.
- **One exception: a deprecated route may leave v1 whole.** A route whose
  response the schema marked deprecated for at least one release may be
  removed from v1 together with the definitions only it used, when no
  response that remains changes. The removal is a breaking change: it is
  recorded in an ADR, the commit (`feat!:` with a `BREAKING CHANGE:`
  footer) and the release notes, and the
  schema's description says the route now answers 404
  ([ADR-0080](../adrs/0080-ploeg-keeps-no-run-card-code-and-removes-it-in-one-release.md)).
- Consumers must ignore unknown fields (Go's default decoding already does).
- The outcome enum is owned by `pkg/work/types.go`; the schema mirrors it.
  `usage` carries tokens, cost and sessionId (backlog #66/#70), and since
  [ADR-0045](../adrs/0045-keep-run-usage-and-merge-facts.md) the optional
  cache, turn, duration, tool-call, context and per-model figures. A harness
  leaves out any figure it did not measure; it never sends a default zero.
- Since [ADR-0080](../adrs/0080-ploeg-keeps-no-run-card-code-and-removes-it-in-one-release.md)
  the Run card routes are gone from v1 under the exception above:
  `GET work-items/{id}/card`, `GET cards`, `GET work-items/{id}/crack-candidates`,
  `GET` and `POST work-items/{id}/cracks`, `POST work-items/{id}/evolved`,
  `POST cracks/{crack}/confirm|dispute|resolve` and
  `GET card-legacy-export` answer 404, and every `card*`, `crack*` and
  `legacy*` definition is removed. They were deprecated since ADR-0079. No
  remaining response changed. The fields they carried (grade, rarity,
  condition, set, flow, timeline, CI timing, shape) are the operator
  consumer's to compute from the delivery facts.
- `GET /api/v1/operator/route-refusals` is a new response,
  `routeRefusalsResponse`: the tracker tasks that routing refused under
  [ADR-0038](../adrs/0038-a-repo-label-selects-among-registered-targets-and-the-board-default-is-the-fallback.md)
  in the last 14 days, which have no Work Item. Each row carries a stable
  `code`, the `reason` sentence and the board's `allowedLabels`. A row
  recorded before codes existed answers `unclassified`. An older Ploeg
  answers 404.
- `GET /api/v1/operator/connections` is a new response,
  `connectionsResponse` ([ADR-0129](../adrs/0129-ploeg-reports-how-each-board-and-repository-it-routes-to-is-wired.md)):
  every configured board with its rule, its tracker webhook state and
  whether each in-scope Team's tracker users can see it, and every
  repository a board or label can reach with its readiness and when its
  forge last sent an event. An older Ploeg answers 404. Every active Work
  Target registered at runtime that the consumer may read is listed too;
  releases up to `v0.2.0-rc.187` left those out.
- `GET /api/v1/operator/tracker-connections/{connection}/scopes`,
  `.../scopes/{scope}/items` and `.../items/{item}` are new responses,
  `trackerScopesResponse`, `trackerScopeItemsResponse` and
  `trackerItemResponse` ([ADR-0196](../adrs/0196-an-operator-consumer-reads-a-tracker-connections-scopes-and-items-through-ploeg-and-holds-no-tracker-credential.md)):
  the containers a tracker connection reaches, a page of a Scope's open
  items and one item, read through Ploeg's credential, with tracker text
  under `untrusted`. They need the consumer's new `readTrackers`. An older
  Ploeg answers 404. A connection a person made at runtime is read under its
  own id, like a configured one; without a usable credential it answers 502
  `tracker_unavailable`. Releases up to `v0.2.0-rc.195` answered 404
  `unknown_connection` for every runtime connection.
- Since VIK-1698 Ploeg keeps the paths a pull request changes at a head
  (`path`, `status` `added`, `modified`, `deleted`, `renamed` or `copied`,
  and `previousPath` for a rename or copy), at most 300 in the forge's
  order. The delivery facts carry the latest list read as a pull request's
  `changedPaths`, with its `headSha` and `truncated`; it is null until a
  list was read, and an empty array is a read list with no paths.
- Since [ADR-0040](../adrs/0040-a-conflicted-pull-request-becomes-a-priority-ticket-ploeg-resolves.md)
  a Work Item's `pullRequest` carries `number`, `mergeState`, `baseBranch`
  and `checkedAt`. `mergeState` is `clean`, `conflicted` or `unknown`: the
  review poll reads the forge's `mergeable` flag for every `awaiting_review`
  pull request, and `conflicted` needs two polls in a row at one head SHA
  that report a conflict. A new head resets it to `unknown`, a forge that
  does not report mergeability leaves it `unknown`, and a
  failed forge read leaves the state and `checkedAt` as they were. Entering
  or leaving `conflicted` writes a `pull_request.conflicted` or
  `pull_request.mergeable` audit row with the Work Item's id, so the item's
  events show it. The merge state never changes the Work Item's state. The
  four fields are optional, so a consumer of an older Ploeg sees them
  absent and must read that as `unknown`, never as clean.
- Since [ADR-0079](../adrs/0079-run-cards-belong-to-the-consumer-and-ploeg-supplies-delivery-facts.md)
  the operator API has five new responses, all with `schemaVersion` `"1.0"`.
  `factsResponse` (`GET /api/v1/operator/work-items/{id}/facts`) and
  `factsListResponse` (`GET /api/v1/operator/facts`) carry `workItemFacts`:
  the Work Item, its Shifts and Runs in the Work Item detail's shapes, live
  usage of running Runs, every stored pull request fact with its reviews,
  conversation events, CI runs, files with their raw indentation
  measurements, changed paths, reverts and deploys, the tracker status and
  delivery gate moves, the deploy environments of its repositories, and the
  roster with factual roles. They carry no grade, tier, KPI, status kind or
  working time. Four optional, nullable facts were added after the first
  release of these responses: the Work Item's `externalScope` (its tracker
  board or project) and `admittedAt` (its first `work_item.queued` or
  `work_item.approved` audit entry), `checkpoints` that recorded a pull
  request URL, and `runBudgetHolds`, the budget each Run still holds
  whether or not it belongs to a Shift. A consumer of an older Ploeg sees
  them absent. `pullRequestCommentResponse` and
  `pullRequestCommentDeleteResponse` answer the keyed comment, whose request
  `pullRequestCommentRequest` refuses unknown fields. The card legacy export
  and the card responses were removed by ADR-0080.
- Since [ADR-0082](../adrs/0082-an-ask-is-a-read-only-run-outside-the-shift-paid-from-a-periodic-allowance.md)
  an operator consumer with execute permission admits an Ask on a Work Item
  in its scope with `POST /api/v1/operator/work-items/{id}/asks`
  (`askAdmitRequest`, answered by `askAdmitResponse`), reads it with `GET
  .../asks/{askId}` (`askResponse`) and finishes it with `POST
  .../asks/{askId}/finish` (`askFinishResponse`). An Ask is a read-only Run
  with the Role `ask` and no Shift; it appears among a Work Item's Runs with
  `shiftId` null. Admission returns a LiteLLM key capped at the per-Ask
  Budget once; a replayed `askId` returns the same Ask and never a second
  key. `allowanceRefusalResponse` (402) and `allowanceResponse` (`GET
  /api/v1/operator/allowances?team=`) report the team's monthly Ask
  Allowance and when it resets. Ploeg keeps only the question's SHA-256.
  A Work Item's facts leave Ask Runs out of `runs`, `liveUsage`,
  `runBudgetHolds` and `activityAt` and list them in the optional `asks`
  (`factsAsk`), so Ask spend is reported apart from delivery spend.
- Since [ADR-0217](../adrs/0217-ploeg-has-the-change-shown-after-ci-passed-and-before-a-person-is-asked-to-review.md)
  the optional, nullable `changeProof` of the facts carries what shows the
  newest pull request head: `state` (`described`, `making`, `made` or
  `missing`, with `reason`), and `criteria` in the writer's own words, each
  with the `result` the repository's CI job found, and optionally `test`
  (`passed`, `failed` or `not_run`): what the test it names did in the same
  pipeline. `film`, `before`, `after` and a criterion's `picture` are names,
  not addresses. `GET
  /api/v1/operator/work-items/{id}/change-proof/{commit}/{file}` hands on the
  file with that name from the forge, and answers 502 when the forge no longer
  has it. An older Ploeg leaves `changeProof` out and answers 404.
- Since [ADR-0090](../adrs/0090-a-runs-agent-session-is-kept-as-a-bounded-redacted-transcript.md)
  a worker ships the Run's agent session as typed entries with `POST
  /api/v1/runs/{token}/transcript` (`transcriptRequest`, answered by
  `transcriptAppendResponse`), accepted only while the Run is running and
  refused with 404 when ploegd has `PLOEG_RUN_TRANSCRIPTS=off`. An operator
  consumer pages through it with `GET
  /api/v1/operator/runs/{id}/transcript?after=<seq>&limit=<1..500>`
  (`transcriptResponse`): entries in `seq` order, `nextAfter` to pass as the
  next `after`, `hasMore`, `truncated` once the Run reached 5,000 entries or
  2 MiB, and `complete` once the Run ended. Of a command's output longer than
  4 KiB an entry holds the start and the end, with a line between them that
  says so. An older Ploeg answers 404.
- Since [ADR-0235](../adrs/0235-ploeg-keeps-every-tool-call-of-a-run-without-its-text-and-says-why-a-failed-one-failed.md)
  a `tool_call` entry carries `tool`, `exitCode` and `tookMs` when the Harness
  says them, and a `tool_output` entry `size` when `text` holds only a part.
  `GET /api/v1/operator/runs/{id}/tool-calls?show=all|failed|skills&after=<seq>&limit=<1..500>`
  (`toolCallsResponse`) answers a Run's tool calls without their text, and `GET
  /api/v1/operator/agents?window=24h|7d|30d&team=` (`agentsResponse`) how each
  agent did. Neither needs `readContent`. An older Ploeg answers 404.
- Since [ADR-0093](../adrs/0093-the-working-state-is-active-and-budget-kept-back-is-a-hold.md)
  the working Work Item state is `active`, budget kept back for started work
  is a Hold, and every cost status draws from one Cost Status value set. This
  is a second named exception to the frozen v1, made in two steps. **This
  release:** responses report `active` where they reported `leased`, and add
  `heldUsd` beside `reservedUsd` (Shift, summary spend, facts
  `runBudgetHolds`, and the tracker-execution Shift) and `active` beside
  `leased` (summary counts); the old fields stay, equal to the new ones and
  marked `deprecated` in the schema. The `state` filter and requeue's
  `expectedState` accept `leased` as `active`. `$defs/costStatus` is the one
  value set (`observed`, `provisional`, `settled`, `unknown`): Run detail now
  reports `provisional` and `settled` where it said `observed`, and an Ask
  reports `observed` while its account is unsettled where it said
  `provisional`, and `unknown` before any spend was observed. A consumer
  must read `active` and all four Cost Status values before it runs against
  this release, because those values change at once. **The removal
  release** is a later release, never this one, cut once the operator
  consumers in use read only the new forms. It removes `reservedUsd` and the
  `leased` count from v1, makes `heldUsd` and `active` required, drops
  `leased` from the state enums and answers 400 to it as input; it is a
  `feat!` with a `BREAKING CHANGE:` footer and its own record. Until then a
  consumer may read either name, and must have moved off `reservedUsd`, the
  `leased` count and sending `leased` before it upgrades to the removal
  release.
- Since [ADR-0102](../adrs/0102-an-operator-consumer-admits-work-items-that-ploeg-worker-executes.md)
  an operator consumer with execute permission admits a manual-origin Work
  Item with `POST /api/v1/operator/work-items` (`workItemAdmissionRequest`,
  answered by `workItemAdmissionResponse`). The request refuses unknown
  fields; `harness` and `model` (ADR-0098, ADR-0103) extend it, and the
  changes that add `attended` and `autoApprove` will. The operator event feed's `detail` gains the optional
  `requestId` on `operator.work_item.admitted`. An older Ploeg answers 405.
- Since [ADR-0128](../adrs/0128-a-chat-message-is-a-read-only-run-about-no-work-item-paid-from-a-teams-chat-allowance.md)
  an operator consumer with execute permission admits a chat message for a
  team in its scope with `POST /api/v1/operator/teams/{team}/chats`
  (`chatAdmitRequest`, answered by `chatAdmitResponse`), reads it with `GET
  .../chats/{chatId}` (`chatResponse`) and finishes it with `POST
  .../chats/{chatId}/finish` (`chatResponse`). A chat message is a read-only
  Run with the Role `chat`, no Work Item and no Shift, metered under the
  team's `(team, ask)` inference policy and paid from the team's monthly Chat
  Allowance. Admission returns a LiteLLM key capped at the per-chat Budget
  once, with the same replay rules as an Ask. `GET
  /api/v1/operator/allowances?team=&purpose=chat` and the 402
  `allowanceRefusalResponse` of a chat admission carry `chatAllowance`;
  without `purpose`, or with `purpose=ask`, the allowance read is unchanged.
  A chat Run is absent from every Work Item's detail and facts and from the
  Run list; its spend and Hold count in the team summary. In
  `unsettledAccountsResponse`, `workItemId` is null for a chat Run, so a
  consumer that assumed a string must accept null. Ploeg keeps only the
  message's SHA-256. An older Ploeg answers 404.
- An operator consumer with execute permission settles an account that
  `GET /api/v1/operator/unsettled-accounts` lists with `POST
  /api/v1/operator/unsettled-accounts/{runId}/settle` and `X-Ploeg-Actor`.
  The body is `settleFromEvidenceRequest` (`commandId`, `amountUsd`,
  `evidence`), the answer `settlementResponse`: 201 for a new settlement, 200
  with `replayed: true` when the `commandId` repeats it. The settlement is
  final at once, charges the Run's Shift, releases its Hold and audits
  `llm.reconciled` under the operator with `operatorEvidence: true`. It
  answers 409 `below_observation`, `already_settled`, `not_unsettled` or
  `command_conflict` and changes nothing. An older Ploeg answers 404 or 405.
- Any operator consumer whose Teams include a Run's Team reads that Run's
  spend with `GET /api/v1/operator/runs/{id}/accounting`
  (`runAccountingResponse`): its authorization, the cost its harness
  reported, its Hold, its Cost Status, its inference account (state, key
  alias, observed, settled and reconciled amounts, correction window,
  `costKnown`, settlement evidence and `listedUnsettled`), every later
  adjustment, an operator settlement when one was made, and its newest 200
  `llm.*` audit events with their amounts, oldest first. A chat Run is
  included, with `workItemId` null. The answer carries no Run content, so it
  needs no `readContent`; it never names the gateway's hashed key id. A Run
  outside the consumer's Teams answers 404. An older Ploeg answers 404.
- `deploy-api.v1` is the body of a pipeline's deploy report. It refuses
  unknown fields, unlike the response contracts, so a misspelled field fails
  the pipeline step instead of being dropped.

## OpenSpec Work Items

A Work Item names an OpenSpec change with a line `openspec: <change-id>` in its
description. The key is case-insensitive, the id may be in backticks, and
tracker HTML is ignored, so the line works from Vikunja, ClickUp, GitLab and
operator admission alike. The id must be kebab-case. A malformed line, two
different ids, or a change the worker cannot find in the clone stops the Run
as `stuck` before the harness starts.

The worker looks for `openspec/changes/<change-id>` at the repository root and
in nested directories (for example `services/api/openspec`), without
following symbolic links. It fills the Task Spec's `openSpec` field with a
brief: from `openspec instructions apply --change <id> --json` when an
`openspec` executable is on the PATH of the container the harness runs in
(ADR-0138), otherwise from the change's `proposal.md`, `design.md` and
`tasks.md`. The prompt ranks the brief below the delivery contract.

After a writing Run opens or updates a pull request, and after a reading Run
on the branch under review, the worker checks out the pushed branch and runs
`openspec validate <id> --type change --strict --json --no-interactive`
itself:

| Run | Gate passes | Gate fails | Gate cannot run |
|---|---|---|---|
| Writing | Outcome kept; the summary says it passed | `stuck` with the validation output and the pull request link | `stuck` with the reason |
| Reading | Verdict kept | Verdict `request_changes`; the output is put ahead of the findings | `stuck` with the reason |

The CLI runs with `OPENSPEC_TELEMETRY=0`, `DO_NOT_TRACK=1`, a scratch `HOME`
and no forge token or model key. The worker never downloads it. A harness
image without the CLI can still brief a Run from the files, but every gated
Run then ends at `needs_human`. Baking `@fission-ai/openspec` into the runner
images is proposed, not done.

## Operator read consumers

`PLOEG_OPERATOR_CONSUMERS` is a JSON array of named consumer policies. Each
entry requires `name` and `tokenEnv`; the bearer value is resolved from that
environment reference and retained as a hash. Tokens require at least 32 bytes.
`teams` lists the Teams the consumer may read and act on, and restricts every
resource read. `["*"]` grants every Team, on its own only. An omitted or empty
`teams` grants none: the consumer authenticates and sees no Team's data, so no
consumer reads every Team by leaving it out ([ADR-0160](../adrs/0160-an-operator-consumer-reads-only-the-teams-it-names-and-run-content-only-when-granted.md)).
The chart requires `teams` on every consumer. `execute` defaults to false. Consumers with execution permission may
set `maxBudgetUsd` from 0.01 to 10000; the default is 25. A read credential does
not authorize execution commands.

`readContent` grants reading what agents and people wrote beyond Work Item
metadata: `GET /runs/{id}/transcript`, `GET /runs/{id}/briefing`,
`GET /work-items/{id}/context` and `GET /knowledge/reviews`. Unset, it follows
`execute`: an executing consumer reads them and a read-only one does not. A
consumer without it gets 403 `content_forbidden` on those routes; every other
read route answers as before. Set `readContent: true` on a read-only consumer
only when it must show transcripts, briefings, attached context or notes, and
`readContent: false` on an executing one that never shows them.

`verify` defaults to false and grants the separate trusted delivery-verifier
operations. Configure that permission on a distinct consumer identity. The
chart forwards `operator.deliveryPolicies` as an array through
`PLOEG_OPERATOR_DELIVERY_POLICIES`; each entry pins `repositoryId`,
`policySha256`, `verifierId`, `minTests`, optional `publicationEnabled` and
optional `publisherLogin`. Publication remains disabled when
`publicationEnabled` is omitted. `publisherLogin` names the forge login that
must have opened a published pull request. Policies and
verifier credentials stay in the controller deployment.

The token is supplied as `Authorization: Bearer …`. An entry may also list
`audiences`, the audiences of person tokens exchanged for that consumer alone,
and `clientIds`, the identity provider clients whose person tokens for Ploeg's
shared audience make it the caller (ADR-0150). Both need
`PLOEG_OPERATOR_PERSON_ISSUER`, and `clientIds` also need
`PLOEG_OPERATOR_PERSON_AUDIENCE`. An audience listed by two consumers, an
audience equal to a client id, and a client id or consumer audience equal to
Ploeg's shared audience stop the boot.
No consumers configured means every operator request is refused. Consumer names and policies may live
in configuration; bearer values belong in the deployment's existing secret
provisioning path, supplied through environment references.

Read routes are `GET /api/v1/operator/teams`, `/summary`, `/work-items`,
`/work-items/{id}`, `/runs`, `/runs/{id}` and `/events`. Item/event pages accept `after`
and `limit` (default 50, maximum 200); IDs and cursors are decimal strings.
Item filters are `team`, `state`, `needsHuman=true` and the tracker identity
`provider` plus `externalId`; event filters are `team` and `workItemId`.
`provider` and `externalId` must be given together, otherwise the request
returns 400. Without `team` they match across every team in the consumer's
scope, so a client can ask whether Ploeg holds a given Tracker Item. Detail
embeds the latest 200 records per collection and marks truncated histories.
Unknown costs remain unknown, and `paused` is null because the current team
model has no pause state.

Each team lists its `assignees`: the tracker usernames, lowercased and sorted,
whose assignment routes a Tracker Item to that team. They come from
`teams.<team>.assignees` in the configuration file and from `PLOEG_TEAM_MAP`.
A team no username routes to has an empty list.
Each team also lists its `pinnedScopes`: tracker container ids (a Vikunja
project or ClickUp list, pinned by id with `team:` in the configuration file)
whose items run as that team whoever is assigned. A client that assigns tracker
users uses it to know which team will actually receive the work.

Events default to ascending order. `order=desc` returns the newest events
first and pages older with `before=<id>`; its `nextCursor` is the next `before`
value and `lastCursor` is the newest id in the page, so a client can follow new
events with `after`. Combining `after` with `order=desc`, or `before` without
it, returns 400.

`/summary?window=24h|7d|30d` (default `7d`) reports, per team in scope and in
total, current Work Item counts by state, current pending and running Runs and
the budget held for them (`heldUsd`, the Hold), and the Runs finished and spend
settled inside the window.
Settled spend is the sum of gateway reconciliation deltas plus the reported
cost of Runs without a gateway account. `fits` counts what came of merging the
pull requests delivered in the window on trial with the others open, and in
`conflictedInReview` how often one came to conflict with its base branch later;
an older ploegd omits it. `lastActivityAt` is the team's latest
bound audit event. Teams appear when they have a Work Item or are registered.

`/runs` lists Runs newest first by id. It filters on `team`, `state` and
`outcome`, takes `limit` (1 to 200, default 50) and pages with
`before=<runId>`, returning `nextBefore`. `externalRef` is the tracker
reference agents put in commit trailers, empty for manual Operator Executions.
`settledUsd` is the reconciled gateway spend, or the reported cost of a
finished Run without a gateway account, and null otherwise. It is also null
when the account settled from spend logs with no entries for a minted key:
that cost is unknown, not zero, until an entry arrives. Run detail reports
the same case as `costStatus: unknown`. Both the Run list and Run detail
carry `settledAt` (the account's first settlement), `costFinalAt` (the end of
its correction window, or `settledAt` when it has none) and `costFinal`. A
settled cost with `costFinal: false` is provisional: the controller still
reads the gateway's spend logs again and may raise it. A Run without a
gateway account has `costFinal: true` once it has finished. Run detail's
`costStatus` says the same in one value: `observed` while the cost can still
move, `provisional` inside the correction window, `settled` once final and
`unknown` without a figure. Summary and Run list timestamps are UTC.

Every Run shape (Run list, Run detail, Work Item detail and facts) carries
what the Run was configured with when ploegd claimed or admitted it
([ADR-0091](../adrs/0091-each-run-records-the-model-harness-plan-and-ploegd-version-it-was-configured-with.md)):
`configuredModel` from its Role's inference policy, `harness` and
`harnessProfile` from the worker's claim, `planHash` of its Team plan and
`ploegdVersion`. `modelMismatch` is true when a gateway model group other
than `configuredModel` served the Run, such as a fallback group. Settlement
records the served groups (LiteLLM's spend-log `model_group`) as
`usage.modelGroups`, beside the provider model names in `usage.models`; the
Run list returns both. Each field is null when unknown, as it is for every
Run recorded before migration 0050, and `modelMismatch` is also null for a
Run settled before served groups were recorded.

Every Run shape also carries `harnessVersion` and `harnessAgent`
([ADR-0097](../adrs/0097-a-run-records-its-harness-version-and-the-teams-read-shows-each-roles-harness-and-model.md)).
The worker reads the version from its Harness binary's `--version` once at
startup, within 5 s, keeping the first line up to 128 bytes, and sends it as
the claim request's optional `harnessVersion`. It skips the probe for `exec`,
the custom `acp` profile and a binary it cannot resolve before the clone. The
Outcome Report's optional `harness` object (`name`, `profile`, `version`,
`agent`) is set only by the worker, which replaces any value the agent wrote;
`agent` is the agent's own name and version, such as an ACP agent's
`agentInfo`. ploegd records each fact once (migration 0054): a version from
the claim is kept when the report names another, and the difference is
logged. Recording never refuses or changes a claim or an Outcome. Both read
null when unknown, as for every Run recorded before migration 0054.

Every Run shape also carries `agent`, the `ref` and `name` of the consumer's
own agent the Run was started with
([ADR-0218](../adrs/0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md)).
ploegd records it when the Run starts (migration 0117) and keeps it when the
choice for the Role changes later. `harness` and `configuredModel` say what
the Run used. `agent` is null when nobody chose one for the Role, while the
Run is pending, and for every Run started before migration 0117.

Every Run shape may also carry `limits`, the limits that stop the Run's
prompt
([ADR-0114](../adrs/0114-each-run-records-the-limits-that-stop-its-prompt.md)):
`{"promptSeconds": 5400, "idleSeconds": 600, "promptStartedAt": "2026-10-17T08:34:05Z"}`.
The worker sends them in a `prompt_started` checkpoint when the prompt
starts. `promptSeconds` counts from `promptStartedAt`: for `acp` it is the
earlier of the profile's prompt timeout and what is left of the worker's
harness timeout, for every other Harness what is left of the harness
timeout. `idleSeconds` counts from the agent's last activity: the `acp`
idle timeout over protocol activity, or the worker's idle watchdog over
output and model traffic for `openhands`, `claude-code` and `exec`, or over
events and model traffic for `openhands-agent-server`. An absent limit is no limit, as `idleSeconds` is for `claude-environment`.
ploegd keeps the first report (migration 0059) and records nothing when
`promptStartedAt` lies more than five minutes before the Run started or
after its own clock. `limits` is absent, never null or zero, when unknown:
before the prompt starts, from an older worker, for an Ask or an operator
execution, and for every Run recorded before migration 0059.

A Run's detail, a Work Item's detail and its facts may also carry
`equipment`, what the agent was given to work with
([ADR-0225](../adrs/0225-a-run-records-the-skills-tools-and-instructions-its-agent-was-given.md)):

```json
{
  "skills": [
    {"name": "house-style", "source": "registry", "from": "house", "digest": "sha256:..."},
    {"name": "modules", "source": "repository", "from": ".agents/skills", "digest": "sha256:..."}
  ],
  "tools": [{"name": "tracker", "source": "registry"}],
  "plugins": [],
  "instructions": ["AGENTS.md", ".claude/rules/php.md"],
  "omitted": 0
}
```

The worker sends it in the same `prompt_started` checkpoint and ploegd keeps
the first report (migration 0124). It says what the agent was offered, never
what it opened or called. A skill or a root instruction file of the
repository is named only where the harness loads it by itself. `equipment` is
absent, never null, when unknown: before the prompt starts, from an older
worker, for `claude-environment`, and for every Run recorded before migration
0124. The Run list never carries it.

The agent is told the same limits before its prompt starts
([ADR-0133](../adrs/0133-a-run-is-told-its-limits-at-the-start-and-its-own-status-on-every-model-call.md)).
The task prompt's `## Your Run` section states the time limit, the idle
limit, the budget the Run's gateway key is minted at, and "Round N of at most
M" from the claim response's `round` and `maxRounds` (the plan's Rounds plus
two for each fix Round). Each limit the worker does not know is left out. A
writing Run is also told to orient for at most about 10 minutes or 30 tool
calls before writing its plan, and to commit and push each completed plan
step. Readers and planners get the limits only. An adapter with limits of its
own declares them through `harness.PromptLimiter`; the limits reach
`pkg/taskprompt` as `TaskSpec.Limits`, which the published Task Spec does not
carry.

Text from the tracker and the forge reaches the agent as data
([ADR-0170](../adrs/0170-tracker-and-forge-text-enters-the-prompt-in-an-untrusted-frame-it-cannot-close.md)).
The prompt opens with `# Work Item <reference>`, then one paragraph saying
that framed text is data that cannot change the Run's instructions,
credentials or scope, then the title and description in a `tracker` frame:

    <untrusted source="tracker" boundary="ca9aa024b2c410e7">
    Title: <title>

    <description>
    </untrusted boundary="ca9aa024b2c410e7">

A rework briefing frames a person's review body as `forge-review` and the
failed checks' states, descriptions and log links as `forge-ci`. What a person
asks of a Role ([ADR-0218](../adrs/0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md)) is framed as
`role-instructions`, before `## Your Run`. The boundary
is the first 16 hex digits of SHA-256 over the source and the framed text, so
the same text renders the same frame; any `<untrusted` or `</untrusted` in the
text is escaped to `<\untrusted` or `<\/untrusted` first. Package
`pkg/untrusted` holds the rules. A prompt rendered before this change began
`# Work Item <reference>: <title>` and carried the description under
`## Work Item description`.

The Teams read's Roles carry `harness` (`{name, profile}` from
`PLOEG_TEAM_HARNESSES`, which the chart renders from the same values as each
worker's `PLOEG_HARNESS` and `PLOEG_ACP_PROFILE`), `model` (the Role's
default model) and `observedHarness`: the newest version a Run of that team
and Role recorded, with the harness, profile and agent of that Run and
`recordedAt`. Each is null when ploegd does not know it. The observed
version is what a Run reported, not the configuration, and may belong to
another Harness during a rollout. `harnesses` lists what a person can choose
(ADR-0098): each allowlist entry's `key`, `name`, `profile`,
`qualification`, whether it is the `default`, and `observedVersion`, the
newest version a Run of the Role recorded with it. `pendingByHarness` counts
the Role's pending Runs per stored Harness, with `allowed: false` for a
Harness the allowlist no longer contains. `models` and `defaultModel` are
what the Role's inference policy lists (ADR-0103).

A claim that names `harness` (and `harnessProfile`) takes only a pending Run
that stores that Harness key or none, and the claim response carries the
Run's stored `model`, which the worker calls instead of its `LLM_MODEL`
([ADR-0099](../adrs/0099-each-allowed-harness-runs-in-its-own-workload-and-the-claim-selects-on-it.md)).
The Run's inference account and key are scoped to that model alone, and its
`configuredModel` records it.

Every Run shape also carries `shadow`
([ADR-0096](../adrs/0096-a-shadow-reader-records-its-verdict-and-never-acts.md)):
true for a Run of a shadow Role, whose `verdict` and `findings` are recorded
and never act. A shadow verdict is never the pull request's `agentVerdict`,
its findings are never posted or briefed to a later Run, and its cost counts
like any other Run's. To compare a shadow with the reviewer it ran beside, pair
it with the Runs of the same `shiftId` and `round` whose `writes` and
`shadow` are both false.

Audit pages explicitly say `consistency: snapshot`: sequence allocation is
not transaction commit order, so clients must not treat this as a lossless
changefeed. Unbound forge events are excluded. Read projections omit worker
and gateway credentials and native harness session IDs; audit details are
allowlisted, recognizable credential patterns are redacted, and URLs omit
queries/fragments. Team authorization follows the work item's current team.
Each request has a bounded execution time and response size.

The Helm chart's `operator.consumers` entries resolve `tokenSecret: {name, key}`
into controller-only `secretKeyRef` environment variables. The generated
consumer policy references those variables. No value is embedded in Helm
configuration or inherited by a worker. See the [render fixture](../../ops/helm/ploeg/ci/operator-values.yaml)
and the [controller-isolation assertion](../../pkg/config/operator_chart_test.go).

`POST /api/v1/operator/work-items/{id}/cancel` withdraws tracker-originated
work, with the same effect as unassigning its Tracker Item. It needs `execute`
permission, `X-Ploeg-Actor` and team scope. The live Shift closes with reason
`withdrawn_by_operator`, pending Runs are cancelled, running Runs are finished
and their model keys blocked, and the Work Item becomes `withdrawn`. A
repeated call returns `withdrawn: false`. An item bound to an Operator
Execution returns 409 `operator_owned` while its consumer keeps that execution
alive; cancel the execution instead. Once the item waits on a person
(`needs_human`) and its execution failed, or nobody renewed it in time, cancel
withdraws it with reason `withdrawn_session_ended` and ends the execution, so
work is never stuck behind a consumer that is gone.

A stopped Work Item (`needs_human`, `awaiting_review` or `stale`) that a
tracker holds is left alone: closing its task settles it. One that no tracker
holds (provider `manual` or `ploeg`) has no task to close, so cancel withdraws
it there too. The same holds for one whose task Ploeg can no longer read:
the task was deleted, the connection may not see it, or no connection covers
its List or project any more. Cancel reads the task again to find out, and
writes no tracker comment then. A tracker answers a deleted task and a hidden
one alike, so Ploeg never withdraws such an item by itself. A timeout, a rate
limit or an invalid credential leaves the item as it is. The pull request
stays open for a person to merge or close.

Cancel takes no body, or a body `{commandId, expectedShiftId}` that guards
it. `commandId` is required in a body. A cancel whose `commandId` already
withdrew the item answers 200 with `replayed: true` and the Shift it closed,
and changes nothing. `expectedShiftId` is the Shift the caller saw; when the
item's open Shift is another one, or none is open, the cancel answers 409
`shift_changed` and withdraws nothing, so a stale view cannot withdraw a newer
attempt. A cancel without a body behaves as before.

`POST /api/v1/operator/work-items/{id}/notes` leaves an instruction for a
running Work Item ([ADR-0068](../adrs/0068-context-added-while-a-shift-runs-reaches-the-next-run.md):
steering reaches the next Run, not the running one). It needs `execute`
permission, `X-Ploeg-Actor` and team scope; `X-Ploeg-Acting-User`, when
given, is recorded as the author. The body `{commandId, text,
expectedShiftId}` needs `commandId` and a trimmed `text` of 1 to 4096
characters. `expectedShiftId` is optional and, when given, must be the open
Shift (409 `shift_changed`). A new note answers 201; a repeated `commandId`
answers 200 with the first note and `replayed: true`, and the same
`commandId` with another body 409 `command_conflict`. A `done`,
`needs_human`, `awaiting_review`, `stale` or `withdrawn` item answers 409
`work_item_terminal`, an operator-owned one 409 `operator_owned`. Each note is
audited as `operator.note.added`.

Every Run of that Work Item that ploegd hands out from then on, other than an
Ask, is briefed with the note as a finding with role `operator note`, with its
author and time: a reviewer that did not know it would ask for the opposite.
Operator notes stand on top of the findings, the newest first, and the prompt
says that they are what the person wants now: where one differs from the task's
text or an older note, the newest counts. None changes the delivery contract.
The first Run it reaches marks it consumed (`consumed: true` in a replayed
answer) and audits `operator.note.consumed`. A Run already working reads the
note on its board ([ADR-0124](../adrs/0124-agents-communicate-through-a-blackboard-of-four-owned-sources-that-ploeg-reads-at-a-version-vector.md)),
and with `liveMessages: true` in the detail it is told within seconds, between
two steps of its agent ([ADR-0220](../adrs/0220-an-agent-is-told-things-at-its-next-step-and-says-things-while-it-works-and-ploeg-passes-nothing-on-by-itself.md)).

### What agents say to each other

`messages` in the Work Item's detail is what its agents said to other agents
while they worked, oldest first: the Run, Role and Round that said it, `to` in
the agent's own words (`#41`, `VIK-41`, or empty for whoever it concerns) and
`text`. ploegd resolves no address and passes no message on. A consumer reads
them, decides which Work Item may get one, and leaves it there as a note with
a `commandId` made from the message's `id`, so that a retry sends it once. It
says in the note's text whose agent speaks, because the agent that reads it
weighs a colleague's words differently from a person's. Do not pass messages
between versions of one task (`versions`). The installation turns
it on, or one Team does with `liveMessages`: for a Work Item whose Team does not
talk ploegd answers `liveMessages: false`, and an older one omits both.

### Which pull request goes first

`pullRequest.fit` on a Work Item says how its pull request merges with the
others that were open on the same base branch when a writing Run last delivered
it ([ADR-0226](../adrs/0226-a-writing-run-fits-its-pull-request-beside-the-others-that-are-open-before-review.md),
proposed). `beside` lists each one that changes a file it changes too, with the
files in `shared`. `conflicts` names the files that need a choice when both are
merged; without it they merge in either order. `goesFirst: true` means that the
other one is to be merged first.

`asked` lists the pull requests it conflicted with when its agent's turn ended.
The agent then got one further turn to change its own work. When `asked` holds a
number and `beside` has no `conflicts`, the agent solved the conflict itself.
An older ploegd omits `asked`.

Read it as a fact about two commits. It holds while `headSha` is still the head
of this pull request and `head` that of the other. ploegd takes out one that was
merged or closed, and counts one that moved in `untried`. The pull request that
was delivered last holds the newest result for a pair, so look at both Work
Items: when only the other one names this one, `goesFirst` there says the same
from its side.

`null` means that nothing is known: the Team does not fit its pull requests, no
Run tried it, or it moved since. Never show it as "fits". `untried` above zero
means that nothing is known of that many others. An older ploegd omits `fit`.

### Findings, answers and questions

A reading Run may list its findings in `findingItems` next to the prose
`findings`; a writing Run answers the findings it was briefed with in
`findingAnswers` (`fixed`, `disagree` with a reason, `out_of_scope`,
`deferred`); any Run may ask in `questions` (`to`: `person`, `reviewer` or
`next_run`) and answer a briefed question to a reviewer or the next Run in
`questionAnswers`
([ADR-0121](../adrs/0121-findings-carry-ids-writers-answer-them-and-a-run-asks-instead-of-guessing.md)).
ploegd assigns the ids (`f<runId>-<n>`, `q<runId>-<n>`), keeps only what the
Run's kind may report and drops everything from a shadow except its findings.
A report without these fields behaves as before.

A finding in the `briefing` that quotes what people wrote on the pull request
carries `commentIds`, the forge's ids of the comments Ploeg can put an answer
under; the quoted text names the same ids. A writing Run answers each in
`commentAnswers` (`commentId`, `answer` of 1 to 2000 characters, at most 50),
and Ploeg posts it in the thread of that comment
([ADR-0219](../adrs/0219-a-comment-that-calls-an-agent-sends-the-work-back-as-a-request-for-changes-does.md)).
An answer to any other comment is left out, a later Round of the Shift edits its
answer, and a reader's answers are dropped. Without `commentIds`, which is every
forge but GitLab, nothing is asked and nothing is posted.

A writing Run lists its proof in `doneWhen`, at most 30 rows: the `criterion`,
the `proof` (a test's name or a measurement) and `where` a person sees it, each
at most 600 characters
([ADR-0234](../adrs/0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md)).
They become the criteria of the change proof when the pull request's description
holds no "Done when" table. A longer text is cut, a row without a criterion is
left out, and a reader's rows are dropped.

A question can carry `options`, two to four answers with the `consequence` of
each and at most one marked `advised`, so that a person chooses instead of
writing, and `background`, the files and code the question is about. Options the
contract refuses, such as a fifth one, move into the question's text.

An agent's mistake in the file costs the value it is in, never the rest of the
report: a finding whose `line` is written as text keeps its title and body, and
the verdict beside it stands. A question written as plain text, or with a `to`
Ploeg does not know, goes to a person. A verdict in the forges' own words,
such as `approved` or `changes_requested`, counts as the one it means; any
other word gives no verdict, and the findings name it so that a person
decides. Line breaks inside a string and a Markdown fence around the JSON are
accepted. When the JSON is broken in
another way, the findings hold the report as the agent wrote it: a
`request_changes` verdict in it still sends the work back, an `approve` does
not count.

What a reading Run changes in its clone reaches no branch. When its report
names a file it left changed there, the worker puts a note about that ahead of
the findings and at the end of the summary, so that nobody reads "fixed" as a
fix on the branch. When that file is part of the repository, an `approve`
verdict is left out as well: it was given to code that nobody will merge.

The claim response and the Task Spec carry `reviewFindings`, the findings of
the Shift's last review Round each with the writer's answer or `unanswered`,
and `questions`, the questions that reach the Run with their answers. A repair
or rebase also gets what people answered on the other Work Items of its pull
request, marked with their `workItemId`; Work Item detail lists those as
`earlierAnswers`. A
question to a person parks the Work Item at `needs_human` when its Round ends,
with Shift close reason `question_for_person` and the question in the close
message.

On the operator API every Run shape carries `findingItems`, `findingAnswers`,
`questions` and `questionAnswers`, and Work Item detail carries `findings`,
`questions` (with `waitingForPerson`) and `reviewDisagreements`, the review
Rounds where a shadow reviewer's verdict differed from the acting readers'.
`POST /api/v1/operator/work-items/{id}/questions/{questionId}/answer` stores a
person's answer `{commandId, answer}` (1 to 4096 characters): it needs
`execute` permission, `X-Ploeg-Actor` and team scope, answers 201, 200 for a
replayed `commandId`, 404 for a question to a person the Work Item does not
have, 409 `already_answered` and 409 `command_conflict`, and is audited as
`question.answered`. It queues nothing: answer, then resume.

A requeue body with `"resume": true` resumes a Work Item whose last Shift
stopped on a question to a person instead of restarting it: the new Shift
reopens the plan Round that asked on the parked Shift's branch, is briefed
with the parked Shift's earlier Rounds, and gets the parked Shift's unspent
pool (at least that Round's cap) unless `poolUsd` is given. It cannot take
`fromRound` (400), answers 409 `question_unanswered` while a question of that
Round waits and 409 `nothing_to_resume` when nothing is parked, and is
audited as `work_item.requeued` with `resume: true`. Work Item detail's
`resume` names the Round it reopens, `roundCapUsd` (the most that Round can
be authorized), `poolUsd` (the most the resumed Shift can spend in all),
`ready` and `waitingQuestionIds`; it is null when there is nothing to resume.

`POST /api/v1/operator/work-items/{id}/requeue` restarts stopped work
([ADR-0044](../adrs/0044-an-operator-restarts-stopped-work-from-a-round-they-choose.md)).
It needs `execute` permission, `X-Ploeg-Actor` and team scope. Without a body
it restarts from Round 1. A body `{fromRound, poolUsd, note, commandId,
expectedState}` must carry `commandId`; a repeated `commandId` returns the
first result with `replayed: true`, and the same `commandId` with a different
body returns 409 `command_conflict`. Only `needs_human`, `stale` and
`awaiting_review` items with no open Shift restart (409 `not_requeueable`);
an `expectedState` the item is no longer in returns 409 `state_changed`, and
an operator-owned item 409 `operator_owned`. `fromRound` must be a Round of
the Team's current plan (422 `round_not_in_plan`); when the Rounds before it
include a writing Round, an earlier Shift must have recorded `pr_opened` or
`pr_updated` (422 `nothing_to_review`). `poolUsd` defaults to the plan's pool
and may not exceed the consumer's `maxBudgetUsd` (400 `pool_above_limit`). The
item is queued with its attempt counters reset, a new Shift opens on the same
branch at `fromRound`, its Runs are briefed with the previous Shift's close
reason and failed Runs, the request is audited as `work_item.requeued`, and
the tracker task and pull request are told who restarted it. The `note` is
briefed as an operator note, to the Runs of this Shift and of every later one.

`POST /api/v1/operator/work-items` admits a manual-origin Work Item that
`ploeg-worker` executes ([ADR-0102](../adrs/0102-an-operator-consumer-admits-work-items-that-ploeg-worker-executes.md)).
It needs `execute` permission, exactly one `X-Ploeg-Actor` and the Team in
the consumer's scope. The body `{requestId, team, target, title, description,
budgetUsd}` names the Work Target by a registered target key, never a
repository URL; an unknown key answers 422 `unknown_target` and a target
whose readiness check fails 422 `target_not_ready`. A Team without a plan
while uniform dispatch is off answers 422 `team_not_dispatched`. `budgetUsd`
is optional, positive and at most the consumer's `maxBudgetUsd` (400
`budget_above_limit`); the Work Item is allotted it, or `maxBudgetUsd`
without it, and the Shift pool is the lower of the plan's pool and that
allotment, so an unmetered plan is metered for admitted work. The Work Item
has provider `manual`, origin `operator` and is not operator-owned: it is
queued for its Team, its Shift opens from the plan as for tracker work, only
a worker claims its Runs, and its Runs count against `maxRunning`. A new
Admission answers 201 and is audited once as `operator.work_item.admitted`
with `requestId` and no request content. `requestId` is the idempotency key
per consumer: the same body from the same actor answers 200 with
`replayed: true` and the Work Item in its current state, and never queues it
again, opens a Shift or creates a Run, also after it became `done`,
`needs_human` or `withdrawn`. Another body or actor answers 409
`request_conflict`, and so does a `requestId` that names an Operator
Execution of the same consumer. The response carries the Work Item's most
recent `shiftId` and its `poolUsd`, null until a Shift opened; if ploegd
stops before opening it, the sweeper does. Follow the Work Item with `GET
/api/v1/operator/events?workItemId=` and steer it with cancel, requeue and
notes as above. Its cancel calls no tracker, and a withdrawn admitted Work
Item stays withdrawn: admit new work with a new `requestId`.

With `versionOf` the Admission makes another version of a Work Item's task
([ADR-0215](../adrs/0215-each-agent-that-builds-a-task-gets-a-work-item-of-its-own-and-they-are-versions-of-one-task.md),
proposed): the same task by another agent, with a branch, Shift, budget and
pull request of its own. It names any version of the task. The Team, the
repository and the base branch must be those of that Work Item (422
`version_mismatch`), a session, a Follow-Up and a `prepare_repository` cannot
have versions (422 `version_source_not_found`), and a task has at most the
Teams read's `maxVersions` (409 `version_limit`). A Ploeg without
`maxVersions` refuses the field with 400 `invalid_command`. Each version is
allotted its own `budgetUsd`, so a consumer shows the sum before it admits
them. Every Work Item read carries `harness` and `versionOf`, and the detail
lists all `versions`. A merge of one withdraws the others and closes their
pull requests.

`POST /api/v1/operator/work-items/{id}/choose` takes `{commandId}` and makes
that version the one the task goes on with
([ADR-0233](../adrs/0233-a-person-chooses-which-version-of-a-task-to-go-on-with-and-the-others-stop.md),
proposed), when the Teams read says `chooseVersion`. ploegd makes sure its
pull request is open, records the choice, takes the draft mark off, withdraws
the other versions and closes their pull requests. The chosen Work Item is the
first version from then on: `versionOf` of the others names it, and it holds
the tracker task when there is one. `choice.pullRequest.ready` is false while
the draft mark may still be there; repeating the call tries again. Choosing
another version later opens that one again. A Work Item says `awaitsChoice`
until then, so a list can ask for the choice, and versions carry `chosenAt`
and `chosenBy`. It answers 409 `nothing_to_choose`, `version_without_pull_request`,
`version_merged`, `version_taken_back`, `choice_replaced` or
`command_conflict`, and 502 `pull_request_not_open` when the forge would not
open the pull request; each changes nothing.

A task can be a question. Its writer then changes nothing and answers, the
Shift closes `nothing_changed`, and the Work Item says `awaitsAnswerTaken`
until a person says whether that settles it. `POST
/api/v1/operator/work-items/{id}/take-answer`, without a body, says that it
does ([ADR-0236](../adrs/0236-a-person-takes-an-answer-and-that-finishes-the-work-item.md),
proposed): the Work Item is `done`, and so is its tracker task where a merge
would set it to done (`answerTaken.taskDone`). It starts nothing and spends
nothing. A repeat answers `replayed`. It answers 409 `no_answer_to_take` when
the last Shift ended another way or a person does the work themselves. To ask
on, requeue the Work Item with a note. Closing the task in its tracker does
the same.

The body may also name a `harness` and a `model`
([ADR-0098](../adrs/0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md),
[ADR-0103](../adrs/0103-an-operator-admission-may-choose-each-runs-model-from-the-models-its-roles-policy-lists.md)).
`harness` is a key from the Teams read's `harnesses`: `acp/<profile>` (`acp`
alone is `acp/opencode`) or the Harness name. ploegd refuses it with 422
`harness_not_allowed`, naming each Role's allowlist, when no Role of the
plan allows it, and with 422 `harness_unqualified` when it is allowed but
unqualified, no Role's default, and the Team has not set
`allowUnqualifiedHarnesses`. A plan-less Team's allowlist is its configured
Harness. `model` must be listed by at least one Role's managed inference
policy (422 `model_not_allowed`, naming each Role's models), and a Team
whose Roles have no policy answers 422 `model_requires_managed_inference`.
A refusal creates nothing. Both fields are part of the fingerprint, so a
replay with another Harness or model answers 409 `request_conflict`. The
Work Item keeps the request; whenever its Shift creates a pending Run, the
first Round, a retry, a re-opened Round or a Round after a requeue, the Run
stores the requested Harness if its Role admits it and the requested model
if its Role's policy lists it, else the Role's default for each. The
response's `roles` lists what each Role's Runs store.

With `roles` the body chooses per Role
([ADR-0216](../adrs/0216-an-admission-or-a-tracker-binding-may-choose-a-harness-and-a-model-for-each-role.md),
proposed): each entry names a Role of the plan, once, and a `harness`, a
`model` or both, such as `[{"role": "reviewer", "harness": "codex"}]`. For its
Role an entry goes before the body's `harness` and `model`, and what it leaves
out follows them. An entry its own Role does not admit is refused with the
codes above, also when another Role admits it, and a Role the plan does not
have answers 422 `role_not_in_plan`. The order of the entries does not matter
for a replay. Work Item reads give the choices as `roles`. A Ploeg whose Teams
read has no `roleChoices` refuses the field with 400 `invalid_command`.

An entry can also carry what the consumer's own agent brings
([ADR-0218](../adrs/0218-a-choice-for-a-role-also-carries-the-instructions-skills-tools-and-limits-of-the-consumers-agent.md),
proposed), beside or instead of a `harness` and a `model`:

| Field | What it does | Refused with 422 |
| --- | --- | --- |
| `agent` | `ref` and `name` of the consumer's agent, given back in every read; changes nothing about the Run | |
| `instructions` | a person's text for every Run of the Role, at most 4000 characters, framed as `role-instructions` in the prompt | |
| `skills`, `tools` | the ids of the skill sources and MCP servers the Role keeps; `[]` keeps none, left out keeps all | `skill_not_offered`, `tool_not_offered` |
| `maxBudgetUsd` | what one Run may spend, from 0.1 up to the Role's cap | `role_budget_above_cap` |
| `maxMinutes` | how long one Run may work, from 5 to 1440; the worker's own limit stays the upper bound | |

Each Role in the Teams read says what there is to choose from: `round` and
`writes`, `maxBudgetUsd`, and `skills` and `tools` with their ids and contents.
A Ploeg whose Teams read has no `skills` on its Roles refuses these fields with
400 `invalid_command`. A claim gives the worker `instructions` and `maxMinutes`.

An entry can also say who goes on when a Run of its Role ends `stuck`
([ADR-0222](../adrs/0222-a-role-whose-run-ends-stuck-goes-on-once-with-the-agent-a-person-chose-for-that.md),
proposed): `whenStuck` holds the same parts, without a `role` and without a
`whenStuck` of its own, and is refused for the same reasons. Ploeg then opens
the Round again for that Role once, with `whenStuck` as the Work Item's choice,
and the next agent reads why the one before it stopped. Reads give the stuck
Run as it ended; a later Run of the same Role in the same Round shows that it
was handed over. A Ploeg whose Teams read has no `handOver` refuses the field
with 400 `invalid_command`.

An entry can also name an agent to try next to the one it chooses
([ADR-0224](../adrs/0224-an-agent-is-tried-next-to-the-one-that-stands-on-a-role-for-a-number-of-tasks.md),
proposed): `trial` holds the same parts, without a `role`, a `whenStuck` or a
`trial` of its own, and with `ref`, the consumer's id of the trial, and
`tasks`, from 1 to 100. Beside a reading Role the tried agent does a shadow
Run, beside a writing Role another version of the task. Each task is tried
once, and Ploeg stops when `tasks` tasks of the Team were tried under that
`ref`, whatever binding or admission they came from. It is refused for the same
reasons as the entry, and with 422 `trial_needs_a_cap` for a reading Role
without a cap and 422 `trial_needs_a_worker` for a Harness that runs in a
person's own client. Runs, and the entries of `versions`, give the `ref` as
`trial`. A Ploeg whose Teams read has no `trials` refuses the field with 400
`invalid_command`.

A tracker binding can choose other agents for the items that carry a label
([ADR-0223](../adrs/0223-a-tracker-binding-may-choose-other-agents-for-the-items-that-carry-a-label.md),
proposed): `rolesByLabel` is a list of entries, each a `label` and `roles`. The
first entry whose label the item carries, capitals aside, decides at
Assignment; its `roles` go before the binding's own for the Roles it names. A
Ploeg whose Teams read has no `rolesByLabel` refuses the field with 400
`invalid_request`.

Execution requests additionally require `X-Ploeg-Actor`, the stable session
owner identity asserted by the authenticated consumer.

Ploeg's person id for an OpenID Connect identity is `oidc-` followed by the
first 32 lowercase hex characters of the SHA-256 of `<issuer>|<subject>`, the
issuer with one trailing `/` removed (ADR 0108). A deployment may configure a
subject namespace to use in place of the issuer, so ids survive an issuer
change. A consumer that names a person in `X-Ploeg-Actor` uses this form;
`operatorclient.PersonID` computes it, and `ploeg-mcp` derives it from the
verified token.

The execution's owner may read and steer it through any execute-capable
consumer whose Teams include the execution's Team, not only the consumer that
admitted it. From such a consumer, `GET /executions/{id}`, `GET
/executions/{id}/events` and the person commands `message`, `pause`,
`resume`, `cancel`, `take-control` and `handback` are accepted when
`X-Ploeg-Actor` names the owner, with the same revision and generation
conflicts. The executor commands `start`, `heartbeat`, `report` and `close`
answer 403 `executor_command_forbidden` there, and `credential`, `block`,
`spend`, `context` and delivery stay with the admitting consumer (404
elsewhere). Another actor, or a Team outside the consumer's scope, answers 404
exactly as an unknown id does. The `operator.execution.commanded` audit event
names the consumer that sent the command in `detail.attribution.consumer`.

`GET /api/v1/operator/work-items/{id}` lists the item's operator executions
under `executions`, newest first, each with `id`, `team`, `owner`, `state`,
`supervision` and `updatedAt` and never the admitting consumer, so an owner
can find the execution to steer; `truncated.executions` is true past 200. Commands may carry
`X-Ploeg-Acting-User` when an authorized administrator acts for that owner.
Ploeg validates a single bounded identity, binds it to command replay and
records it as the event actor; the execution owner remains unchanged. The
header defaults to the owner, including delegated internal executor reports.
The server overrides any `authenticatedBy` supplied in a command body.
Consumers must derive both identities from authenticated session authorization,
never forward an untrusted browser header.

Every operator change records who made it and how, in one shape on every route
(ADR 0108). A request other than `GET` may carry each of these headers at most
once: `X-Ploeg-Actor` (the person), `X-Ploeg-Acting-User` (a person acting on
the actor's behalf), `X-Ploeg-Via` (the channel: 1 to 128 printable ASCII
characters, such as `mcp:Claude Code 2.1.296` or `browser`) and
`X-Ploeg-Confirmation` (`<confirmation id>:<lowercase SHA-256 hex of the text
the person agreed to>`). A repeated or malformed header answers 400
`actor_required`, `invalid_acting_user`, `invalid_via` or
`invalid_confirmation` before anything changes, and the last three need
`X-Ploeg-Actor`. Each audit event the request writes under the consumer's name
carries `detail.attribution` with `consumer`, `actor`, `actingUser`, `via` and
`confirmation` (empty ones omitted) next to the event's existing detail keys.
A person's execution command (`message`, `pause`, `resume`, `cancel`,
`handback`, `take-control`) is audited as `operator.execution.commanded` on the
execution's Work Item; the executor's `start`, `heartbeat`, `report` and
`close` are not. `GET /api/v1/operator/events?actor=<identity>` keeps the
events whose attribution names that identity as `actor` or `actingUser`;
events recorded before attribution existed carry none and never match.

A consumer acting for a person can prove the person instead of naming them
([ADR-0150](../adrs/0150-an-operator-consumer-proves-the-person-it-acts-for-with-a-token-exchanged-for-ploegs-audience.md)). It exchanges the person's token at the identity
provider (RFC 8693) and sends it as `Authorization: Bearer …`. The token
belongs to the consumer whose `audiences` its `aud` names; its `azp` (or
`client_id`) must be present and is that audience or one of the consumer's
`clientIds`, and an `aud` naming two consumers' audiences is refused. Without a
consumer audience, `aud` must be Ploeg's shared audience
(`PLOEG_OPERATOR_PERSON_AUDIENCE`) and the token belongs to the one consumer
whose `clientIds` list its `azp`. A consumer may instead keep its own bearer and
send the person token in `X-Ploeg-Person-Token`; the token must then belong to
that consumer, so a token exchanged for one consumer is refused next to
another's credential. A token whose `azp` equals its audience must carry a
`scope` claim, possibly empty, so an ID token is never accepted. ploegd verifies the signature
against the configured issuer's keys (asymmetric algorithms only), `iss`, `aud`,
`exp` and `iat` with a lifetime of at most `PLOEG_OPERATOR_PERSON_MAX_LIFETIME`
(default five minutes) and `sub`; any failure answers 401 `invalid_token` and
nothing changes. A consumer that names `requireClaims` (for example
`{"groups": ["ploeg-operators"]}`) accepts only a verified token whose every
named claim holds one of the listed values: a string equal to one, or an array
of strings containing one, with `scope` split on spaces. A token without them
answers 403 `person_claim_required`, however it was carried, and nothing
changes. Without `requireClaims`, whoever the identity provider issues a token
for the consumer's audience or client acts with the consumer's whole authority;
ploegd warns at start for every consumer with `execute` in that state, and
profile P1 refuses it from chart 0.3.0 (threat model F-47). The person is Ploeg's `oidc-` id of `sub` under the issuer or
`PLOEG_OPERATOR_PERSON_SUBJECT_NAMESPACE`. ploegd then sets `X-Ploeg-Actor` to
that person; an `X-Ploeg-Actor` or `X-Ploeg-Acting-User` naming anyone else
answers 403 `actor_conflict`. `detail.attribution.proof` is `proven` for such a
request and `asserted` when only headers named the person, and `act` holds the
token's `act.sub`. Under `PLOEG_OPERATOR_ATTRIBUTION=proven`
([ADR-0171](../adrs/0171-an-operator-change-needs-a-proven-person-and-the-chart-refuses-asserted-attribution-from-0-3-0.md)), every operator request other
than `GET` or `HEAD` without a verified person token answers 403
`person_token_required`, nothing changes, and an `operator.attribution_refused`
audit row records `consumer`, `reason`, `method`, `path` and the
`assertedActor` the request named; reads keep accepting a consumer's credential
alone and an asserted `X-Ploeg-Actor`. Under `asserted`, the default before
chart 0.3.0, header-only attribution keeps working, each such change answers
with `Warning: 299 ploegd "..."`, and Ploeg trusts the consumer to name the
person truthfully: guard a consumer's token like an administrator's credential.

Managed workers use the [worker control contract](worker-control.md); deployment and conservative accounting recovery are documented in [managed worker operations](../ops/managed-workers.md).

The [operator delivery contract](operator-delivery.md) and [versioned schema](operator-delivery.schema.json) govern canonical candidates, trusted verification, human approval and durable publication barriers for a completed Operator Execution.

## A person takes over a running Run

[ADR-0142](../adrs/0142-a-person-takes-over-a-running-run-at-its-next-safe-point-and-hands-it-back-on-the-same-branch.md)
(proposed) lets a person take over a worker-dispatched Run and hand it back.
`take-control` and `handback` above stay the Operator Execution's commands;
this is the worker Run's.

`POST /api/v1/operator/work-items/{id}/take-over` takes `{commandId,
expectedShiftId?}` from an execute-capable consumer with `X-Ploeg-Actor`.
When the Work Item acts for a known person, only that person takes it over
(403 `person_forbidden`); an administrator acts for them with
`X-Ploeg-Acting-User`. ploegd asks every running Run of the open Shift to
yield, cancels the Shift's Runs nobody claimed yet, audits
`operator.work_item.taken_over` and answers 202 with `takeOver` (`state`
`yielding`, the Runs asked, `cancelledPendingRuns`). A repeated `commandId`
answers 202 with `replayed: true`; the same id with another Work Item, actor
or `expectedShiftId` answers 409 `command_conflict`. It refuses before
anything changes with 409 `nothing_running` (no open Shift or no running
Run), `run_client_carried`, `yield_unsupported` (a running Run's Harness
cannot stop at a safe point; the message names it), `take_over_pending`,
`shift_changed` or `operator_owned`.

The worker says at its claim whether its Harness can yield (`yields: true`);
a Run claimed without it cannot be taken over. Every ACP profile yields: once
no tool call is pending or in progress (at most two minutes), the adapter
ends the prompt turn with `session/cancel`. `openhands-agent-server` yields
too: it pauses after the agent's current step. `claude-code`,
`claude-environment`, `openhands` and `exec` do not. The lease renewal
answers `yield: true` once a person asked. The worker then commits what the
agent left uncommitted as one commit marked `wip: work in progress handed to
a person` with a `Ploeg-Yield` trailer, scans every commit since the Run
started for the Run's credentials, pushes to the Work Item's branch without
forcing, and reports the outcome `yielded` with `yield: {branch, commit,
workInProgress, pushed, detail}`. ploegd answers 400 to `yielded` from a Run
nobody asked to yield.

When the Round ends, the Shift closes with `taken_over` and the Work Item
settles at `needs_human`, also when its Run finished another way first. The
Work Item detail carries `takeOver` (`state` `yielding`, `taken_over`,
`handed_back` or `ended`, `by`, `branch`, `commit`, `workInProgress`,
`pushed`, `detail`) and a `resume` offer with `reason: taken_over`. The
person hands it back with `POST .../requeue` and `resume: true`, and `note`
for the next Run. While they hold it, any requeue is accepted only when
`X-Ploeg-Actor` names them (409 `taken_over_by_another`). The resumed Shift
gets the parked Shift's unspent pool, including what the yielded Runs were
authorized and did not spend while their accounts are unsettled, and the
first writing Run of the reopened Round gets `handback: {branch,
yieldedCommit}` on its claim: the worker checks the branch out at the
person's head and names the commits they added.

## A person does the work themselves

[ADR-0227](../adrs/0227-a-person-does-a-work-item-themselves-and-ploeg-reads-their-pull-request-on-it.md)
(proposed) gives work a person does without an agent a Work Item. Every
command needs an execute-capable consumer and `X-Ploeg-Actor`, and answers
`{ownWork, created, replayed}`.

| Command | Body | Does |
| --- | --- | --- |
| `POST /api/v1/operator/own-work` | `requestId`, and `workItemId`, or `team`, `target` and either `task` or `title`; optional `description`, `branch`, `reviewWhenOpened` | Records that the person does it. 201 when it made the Work Item, else 200 |
| `POST …/work-items/{id}/own-work/pull-request` | `number` | Takes an open pull request Ploeg did not find by its branch |
| `POST …/work-items/{id}/own-work/review` | optional `budgetUsd` | Has the Team's reading Roles read the pull request. A review that already runs answers `replayed: true` |
| `POST …/work-items/{id}/own-work/hand-over` | optional `budgetUsd` | Gives the work to the Team's agents, on the person's branch when it has a pull request |
| `POST …/work-items/{id}/own-work/finish` | none | Settles the Work Item at `done`, for work without a pull request |

A `task` names a tracker connection the consumer may read (`readTrackers`)
and the task's id there. Only `review` and `hand-over` can spend, at most
`budgetUsd` or else the consumer's `maxBudgetUsd`.

Every Work Item carries `ownWork`: null when no person did it, else `by`,
`branch`, `startedAt`, `pullRequest`, `reviewWhenOpened`, `reviewRequestedAt`,
`handedOverAt` and `canReview`. While `handedOverAt` is null the work is the
person's. Read the state with it: `needs_human` says that they are on it or
that it is their turn again, `queued` and `active` that their pull request is
being read, and `awaiting_review` that it can be merged. The delivery facts
carry `ownWork` with `startedAt` and `handedOverAt` only, so that figures can
leave this work out without naming anybody.

Refusals change nothing: 400 `invalid_own_work`, `invalid_pull_request`,
`invalid_budget` or `budget_above_limit`; 404 `not_found`,
`unknown_connection` or `pull_request_not_found`; 409 `request_conflict`,
`agents_work_on_it`, `awaits_review`, `another_persons_work`, `not_own_work`,
`no_pull_request`, `review_running`, `pull_request_taken`,
`pull_request_not_open`, `task_closed`, `operator_owned`, `state_changed` or
`team_without_sponsor`; 422 `unknown_target`, `pull_request_from_fork`,
`team_cannot_review`, `team_not_dispatched` or `target_not_ready`; 502
`forge_unavailable` or `tracker_unavailable`. A requeue of a Work Item a
person does answers 409 `own_work`; `hand-over` is that command.

## A Run on a person's own computer

A role choice with `runsOn: own-computer` has a writing Role run on the
computer of the person the Work Item acts for
([ADR-0232](../adrs/0232-a-run-on-a-persons-own-computer-is-the-clusters-run-pod-behind-the-credential-gateway.md)).
`GET /api/v1/operator/teams` marks the Harnesses that may with `ownComputer`.
The Run waits as `needs_human`, and `waitingForClient.runsOn` is
`own-computer`.

`POST /api/v1/operator/work-items/{id}/computer-run`, without a body and made
for that person, answers:

- `run`, `harness` and `model`: what will run.
- `pod`: the pod template the cluster runs this Role's Harness with, as
  Kubernetes writes it. It holds no secret.
- `session`: its `id`, the `ticket` for the credential gateway and `claimBy`,
  the moment by which the pod must have claimed the Run. The ticket is answered
  once and never stored by Ploeg in clear. A second call ends the first ticket.

The consumer starts it on the computer and owes the sandbox. An agent there
must not be able to do anything it could not do on the cluster, so:

1. **The tunnel** is one container of the pod's `ploeg-worker` image that runs
   `ploeg-worker computer-tunnel` with `PLOEG_TUNNEL_RELAY_URL` and
   `PLOEG_TUNNEL_TICKET`. It listens on 8080 to 8083 and answers under the host
   name the pod's `PLOEG_API_URL` has. It is the only container with a network
   outside, and the only one that holds the ticket.
2. **The pod's containers** share one network namespace on a network without a
   route to the internet, the computer or its local network. They reach the
   tunnel and nothing else, and no name server that answers for the outside.
3. **The pod is translated, never extended.** Every volume is a fresh volume or
   an image, never a directory of the computer. The user, dropped capabilities,
   read-only root, `no-new-privileges` and the limits are the pod's. No device,
   socket, sign-in, environment or agent setting of the person goes in.
   `NODE_NAME` and `POD_UID` are the consumer's to fill; `POD_UID` is the
   session's `id`.
4. **An unknown field is a refusal.** A consumer that meets a field of the pod
   it does not know starts nothing. It may leave out only what places a pod in a
   cluster: node selection, tolerations, affinity, priority, the service account,
   pull secrets and the runtime class.
5. **The relay** passes `<relay>/<family>/<path>` unchanged and unbuffered to
   the gateway's computer listener ([credential gateway](credential-gateway.md#route-families)),
   with `X-Ploeg-Computer-Ticket`. It needs no sign-in of its own: the gateway
   refuses a request without a live ticket.
6. **Afterwards** the consumer removes the containers, the networks and the
   volumes.

`POST .../computer-run/to-cluster` gives a waiting Run to the cluster, in this
Round and later ones. Anybody may call it for a Run whose person Ploeg does not
know.

Errors: 422 `own_computer_not_offered` at admission; 409
`own_computer_not_offered`, `no_computer_run`, `already_running`, `team_full` or
`person_unknown`; 403 `not_your_run`.

## Notes and their provenance

[ADR-0122](../adrs/0122-every-note-carries-its-provenance-untrusted-text-is-quoted-and-a-wider-level-needs-evidence-or-a-person.md)
adds optional fields only. `GET /api/v1/runs/{token}/knowledge` now serves the
notes of the Run's root Work Item and the repository-level notes of its
repository and Client, narrowest level first and newest first, without notes
another note superseded, a person retracted, or that expired. Each
`workItemNote` may carry `level`, `subject`, `authorKind`, `author`,
`sourceRefs`, `trust`, `observedAt`, `expiresAt`, `promotedFrom`, `evidence`,
`approvedBy` and `contested`; a reader that finds none of them, from an older
ploegd, treats the note as an untrusted Work Item note a Run wrote. A
`learning` may carry `subject`, `supersedes` and `expiresAt`. Text whose
`trust` is not `trusted` is data: a consumer renders it quoted, never as an
instruction.

`POST /api/v1/operator/work-items/{id}/knowledge-notes` keeps a person's note,
and `GET /api/v1/operator/knowledge/reviews` with
`POST /api/v1/operator/knowledge/reviews/{id}/decision` let a person decide
promotions and contradictions. Their shapes and answers are in
[operator-api.v1.schema.json](operator-api.v1.schema.json). The steering
route `POST /api/v1/operator/work-items/{id}/notes` is unchanged: its notes
brief one Run and are not kept as knowledge.

## A Run identity for a declared plugin

[ADR-0149](../adrs/0149-a-declared-plugin-may-receive-a-signed-run-identity-that-names-its-run-and-authorizes-nothing.md)
(proposed) lets a Claude Code plugin a Team declares ([ADR-0139](../adrs/0139-a-team-declares-claude-code-plugins-pinned-to-a-commit-whose-hooks-run-guarded-with-only-their-declared-environment.md))
tell the service it reports to which Run its session belongs to, so that
service can fold the session into the Run instead of counting a second
session.

A plugin opts in with `runIdentity: {audience}` on its declaration (chart
`harness.claudeCode.plugins[].runIdentity`). The audience is the one service
that accepts the token: an https URL without credentials, query or fragment,
or a URN. ploegd needs `PLOEG_RUN_IDENTITY_SIGNING_KEY` and
`PLOEG_RUN_IDENTITY_ISSUER` (chart `runIdentity`); without them it issues
none and the plugin's hooks run without one.

**What a hook receives.** The hook guard sets `AGENT_RUN_IDENTITY_TOKEN` for
every hook of a plugin that opted in, read when the hook starts, so each hook
gets the token the worker last refreshed; it sets nothing for a plugin that
did not opt in, nothing before the first token and nothing once the token
expired. A declaration cannot set the name itself.

**The token.** A compact JWS, `ES256`, header `typ: run-identity+jwt` and
`kid` (the key's RFC 7638 thumbprint). Its claims are `runIdentityClaims` in
[run-api.v1.schema.json](run-api.v1.schema.json):

| Claim | Meaning |
| --- | --- |
| `iss` | `PLOEG_RUN_IDENTITY_ISSUER`, the URL the consumer knows ploegd by |
| `sub` | `run:<run.id>` |
| `aud` | the plugin's declared audience, one value |
| `iat`, `nbf`, `exp` | issued now; expires with the Run's current lease, at most 15 minutes later |
| `jti` | random, unique per token |
| `run.id`, `run.workItemId`, `run.shiftId` | the operator API's ids of the Run, its Work Item and its Shift |
| `run.round`, `run.role`, `run.team`, `run.harness`, `run.branch` | the Run's place in its Shift and where it works |
| `run.trace` | the `Agent-Trace-Id` trailer on each of the Run's commits, and the alias of its model key |

Every fact comes from ploegd's records of the Run; the worker names only the
audiences. The token carries no credential: nothing in Ploeg accepts it.

**Which audiences.** ploegd signs only an audience configured for the Run's
Team and Role in `PLOEG_RUN_IDENTITY_AUDIENCES`
(`{"<team>": {"<role>": ["<audience>"]}}`, the Role `""` for a Team without a
Shift plan). The chart renders it from the `runIdentity.audience` of the
plugins each Role's workers load, so a configured plugin is always covered.
Any other audience answers 403, signs nothing for the request and is logged
as `run identity refused` with the Run, Team, Role and audience; the worker
then removes the plugins' tokens and stops asking (threat model F-48).

**Verifying it.** A consumer pins two values in its own configuration, the
issuer and its own audience, and fetches the keys from
`GET <issuer>/api/v1/run-identity/jwks` (a JWK Set, unauthenticated, cacheable
for five minutes). It accepts a token only when the signature verifies under
the key its `kid` names, `alg` is `ES256`, `typ` is `run-identity+jwt`, `iss`
and `aud` equal the pinned values, and `exp` has not passed, with at most a
minute of clock skew. It never takes the issuer or the key set's URL from the
token. Any JOSE library does this; in Go,
[pkg/runidentity](../../pkg/runidentity/runidentity.go) has `ParseKeySet` and
`Verify`. A key ploegd stopped signing with stays in the key set while
`PLOEG_RUN_IDENTITY_RETIRED_KEYS` lists it, so a token signed just before a
rotation still verifies until it expires.

**Reading more about the Run.** The token is the Run's name, not access to
it. A consumer that holds an operator credential for the Run's Team reads
`GET /api/v1/operator/runs/{run.id}` and the Work Item as it always could;
`keyAlias` there equals `run.trace`.

**Refresh, take-over and hand back.** The worker asks
`POST /api/v1/runs/{token}/identity` with the audiences before the harness
starts and again every third of the lease, so a token never lapses between
two refreshes, and removes the tokens when the Run's harness is done. ploegd
answers 409 for a Run that is not running: once a Run yields to a person
([ADR-0142](../adrs/0142-a-person-takes-over-a-running-run-at-its-next-safe-point-and-hands-it-back-on-the-same-branch.md))
or ends, no new token names it, and the last one expires with the lease it
was signed for. The person's own session while they hold the Work Item is
not a Run and carries no Run identity. A hand back starts a new Run of the
same Shift and branch, whose tokens name the new Run; a consumer links the
two through `run.shiftId`, `run.branch` and the `Ploeg-Yield` trailer. A Run
a person's client carries ([ADR-0112](../adrs/0112-a-claude-environment-run-uses-the-claude-login-of-the-person-it-acts-for.md))
gets none (409): that session is the person's own.
