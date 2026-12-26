---
status: accepted
date: 2026-10-04
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-01-31
---

# The harness gets placeholders; the worker keeps the credentials

## Context and Problem Statement

The harness is the part of a Run most exposed to untrusted input: the Work Item
text, the repository's own files and every tool output reach the model that
drives it. Until 2026-09-26 it also held every credential of the Run. It
received the per-Run model key and, for a writer, the forge token in its
environment, and because it ran as the worker's user in the worker's container
it could read the worker's own environment through `/proc`, including the
long-lived worker bootstrap token and builder forge token.

Per-Run keys, budgets and revocation
([0008](0008-litellm-is-the-credential-and-metering-seam.md),
[0012](0012-two-level-budgets-authorized-and-settled.md)) bound what a stolen
per-Run key can spend. They do not stop a key or token from being written into
a commit, a pull request body or a prompt log, where it outlives the Run.

The question is where a Run's credentials live.

## Decision Drivers

* **Spend authority is the product** ([0032](0032-keep-the-dispatch-plane-and-compete-on-authorized-spend.md)).
  A credential the agent can read is a credential the agent can leak.
* **Prompt injection is expected, not exceptional.** The boundary must hold
  when the harness does what an attacker tells it to.
* **Thin glue.** No new container, sidecar or dependency if the worker can do
  it.
* **Evidence from the market.** kagent/Agent Substrate, Omnigent and NVIDIA
  OpenShell all converge on the same shape: a placeholder in the sandbox and
  the real credential attached at an egress point the sandbox cannot read.

## Considered Options

* Keep handing credentials to the harness, bounded by per-Run scope and TTL
* An egress sidecar in the Run pod that swaps placeholders for credentials
* The worker itself holds every credential, is non-dumpable, and proxies the
  harness's authenticated traffic over loopback

## Decision Outcome

Chosen option: **the worker holds every credential, is non-dumpable, and
proxies the harness's authenticated traffic over loopback.**

* `ploeg-worker` marks itself non-dumpable before it does anything else, so a
  same-user harness cannot read its environment or memory
  ([conceal_linux.go](../../pkg/worker/conceal_linux.go)).
* The per-Run model key stays in the worker. The harness receives a random
  placeholder and a loopback base URL; a reverse proxy in the worker attaches
  the real key on each request to LiteLLM
  ([llmproxy.go](../../pkg/worker/llmproxy.go)). This is opt-in
  (`PLOEG_LLM_KEY_ISOLATION=proxy`) until each harness is qualified, because a
  harness that calls the model from inside a DinD container cannot reach the
  worker's loopback.
* A writer's forge token follows the same pattern: git (redirected with
  `url.<proxy>/.insteadOf`) and the forge API reach only the Run's own
  repository through a loopback proxy that adds the token
  ([forgeproxy.go](../../pkg/worker/forgeproxy.go)); everything else gets 403.
  Opt-in as `PLOEG_FORGE_TOKEN_ISOLATION=proxy` for the same reason.

### Acceptance

The owner accepted this record on 2026-10-04 for single-tenant Runs without
DinD. By then the webgrip homelab had been running both proxies on every worker
shape since 2026-09-28 (homelab-cluster `da9a1917`, `457b9f6c`). On 2026-10-04
the live silver ScaledJobs and the bronze and copper SandboxTemplates (under
`runtimeClassName: kata`) all rendered `PLOEG_LLM_KEY_ISOLATION=proxy` and
`PLOEG_FORGE_TOKEN_ISOLATION=proxy`, and no worker carried the LiteLLM master
key.

The acceptance holds on three conditions. Until they are released, an install
cannot rely on the boundary:

* The worker refuses to claim isolation when the harness has
  `CAP_SYS_PTRACE` (VIK-1473).
* Both proxies refuse a request that does not present the Run's placeholder
  (VIK-1474).
* The forge proxy allows pushes only to the Run's own branch, and only the
  API routes the delivery contract uses (VIK-1475).

Changing the chart defaults to `proxy` still waits for a per-harness
qualification record (VIK-576).

### Consequences

* Good, because a prompt-injected harness can still spend within its budget but
  can no longer exfiltrate a key or token that outlives the Run.
* Good, because it needs no sidecar and no new dependency; the worker already
  owns the credentials' lifecycle.
* Bad, because it only holds while the harness lacks `CAP_SYS_PTRACE` and runs
  in the worker's container; a pod spec that grants the capability undoes it.
* Bad, because both proxies are opt-in until each harness is qualified, so a
  default deployment still hands credentials over.

### Confirmation

* `go test ./pkg/worker/` runs `TestHarnessCannotReadConcealedWorkerEnvironment`
  (Linux), `TestIsolatedRunNeverHandsTheKeyToTheHarness`,
  `TestForgeProxyRefusesEverythingOutsideTheRunsRepository` and
  `TestGitPushesThroughTheForgeProxy`; CI runs them in `go test ./...`.
* The chart golden renders show no worker container with added capabilities; a
  reviewer rejects any `CAP_SYS_PTRACE` or `shareProcessNamespace` on the
  worker pod against this record.
* `go test ./internal/ledger/` validates this record.

## Pros and Cons of the Options

### Keep handing credentials to the harness

* Good, because nothing changes and every harness works.
* Bad, because a leaked key in a pull request is readable by anyone with
  repository access until the Run ends, and a leaked bootstrap token for much
  longer.

### An egress sidecar

* Good, because it also covers traffic from containers the harness starts, if
  routed through it.
* Bad, because it adds a container per Run and a second place credentials
  live, for a benefit the worker can provide for in-container harnesses.

## Re-evaluation triggers

Any one of these reopens this record:

* A qualified harness needs model or forge access from inside a DinD container
  (the loopback proxy cannot serve it; revisit the sidecar option).
* agent-sandbox, OpenShell or Agent Substrate ship per-sandbox credential
  injection that can bind a different credential per Run.
* A Run's pod spec gains `CAP_SYS_PTRACE` or `shareProcessNamespace` for any
  reason.
* A customer Tenant's Runs share a cluster with another Tenant. The owner's
  target is a cluster per customer (2026-10-04). Phase 1 also allows a
  namespace or node pool per customer, and a Tenant placed that way needs the
  per-Tenant egress gateway (VIK-1483) before its first Run.

## More Information

* Evidence:
  [research/2026-09-26-agent-orchestration-landscape.md](../research/2026-09-26-agent-orchestration-landscape.md)
  §5 and §6.
* Related: [0013](0013-push-rights-are-minted-per-run.md) (forge tokens are
  minted per Run), [0030](0030-target-repository-instructions-rank-below-the-delivery-contract.md)
  (repository instructions rank below the delivery contract).
* 2026-10-04 — The chart now defaults both proxies to `proxy` (VIK-576). They
  apply to a qualified harness without DinD (`openhands`, `acp` profile
  `openhands`, `exec`); every other workload renders them off and
  `ploeg-worker` logs why. Qualification record:
  [research/2026-10-04-isolation-qualification.md](../research/2026-10-04-isolation-qualification.md).
  The status and the decision above are unchanged.
* 2026-10-23 — The threat model's F-24 found a gap in this boundary: the board
  watch's `git ls-remote` ran inside the harness-writable clone with the real
  forge token, so an `http.proxy` the harness wrote into `.git/config`
  received it. Every token-bearing `ls-remote` now runs in a fresh empty
  directory outside any repository (`runGitOutsideAnyRepository` in
  [git.go](../../pkg/worker/git.go));
  `TestRemoteForgeHeadIgnoresGitConfigurationTheHarnessWrote` plants
  `http.proxy` and `url.*.insteadOf` plus a credential helper and proves
  neither the token nor a request reaches the planted server. PR #230.
  The status and the decision above are unchanged.
* 2026-10-24 — [ADR 0138](0138-a-harness-runs-in-its-own-container-and-no-credential-enters-it.md)
  moves the harness into its own container of the Run's pod. The non-dumpable
  flag above covered the worker process only: `execve` makes every child
  dumpable again, so a same-user harness read the forge token from the
  environment of the worker's `git` children (#221). The placeholders and
  proxies of this record stay; the worker that holds them now runs in a
  container the harness cannot see into, and the dumpable flag is a second
  layer. The status and the decision above are unchanged.
* 2026-11-18 — Amended by the owner: the opt-in becomes mandatory. Every Role,
  writer and reader, on every harness, runs with both
  `PLOEG_FORGE_TOKEN_ISOLATION` and `PLOEG_LLM_KEY_ISOLATION` set to `proxy`,
  on a harness qualified for them (`openhands`, `acp` profile `openhands`,
  `exec`) and without DinD. The credential gateway of
  [ADR-0197](0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md),
  once built, is the only other accepted mode: it joins
  `ploeg.credentialModesOutsideHarness` in the chart and
  `credentialModesOutsideHarness` in
  [credential_isolation.go](../../pkg/httpapi/credential_isolation.go). The
  chart refuses to render a Role workload that misses any of this, under every `supportProfile`, with
  `credential_isolation_required` naming the Team, the Role and what is
  missing. `ploegd` refuses a claim (`403 credential_isolation_required`)
  from a worker that does not send `harness`, `forgeTokenIsolation: proxy` and
  `llmKeyIsolation: proxy` for a qualified harness, before any Run is
  claimed, so the Work Item waits for a worker that isolates both. Until the
  gateway is built this stops `claude-code`, `claude-environment` dispatched by a
  worker, every `acp` profile but `openhands`, every DinD Role
  and every `credentialIsolation` override that is not `proxy`; the
  [managed-worker upgrade notes](../ops/managed-workers.md#credential-isolation-is-required)
  lists each with its fix. Confirmed by `scripts/helm-golden.sh` (the
  `reject-*-isolation-*`, `reject-dind`, `reject-unqualified-harness`,
  and `reject-claude-environment-harness` fixtures,
  `refused_in_every_profile`, and `executor-isolation` rendering every
  qualified harness) and by `TestClaim_EveryRoleNeedsItsCredentialsIsolatedFromItsHarness`,
  `TestClaim_AQualifiedHarnessBehindBothProxiesClaims` and
  `TestTheClaimCarriesBothCredentialIsolations`.
* 2026-11-18 — Scope clarified by the owner: the mandatory isolation above
  covers Run pods in the cluster. A client-carried Run
  ([ADR-0112](0112-a-claude-environment-run-uses-the-claude-login-of-the-person-it-acts-for.md))
  runs in the person's own environment, their own Claude Code session on
  their own machine with their own login, and stays allowed: the chart
  renders a `claudeEnvironment.carrier: client` Role and `ploegd` serves
  `POST /api/v1/operator/work-items/{id}/claim` as before. Its forge
  credential is still minted per Run, for the Run's one repository, and
  short-lived. Confirmed by the `executor` golden, which renders the
  client-carried `brass` team.
* 2026-11-18 — With the credential gateway of
  [ADR-0197](0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md)
  merged, a claim that a gateway Team's own gateway admitted satisfies the
  mandatory isolation without `forgeTokenIsolation` or `llmKeyIsolation`,
  because neither credential enters its Run pod; it still needs a qualified
  harness. Any other claim for a gateway Team is refused before isolation is
  judged (`claim_refused`). The client-carried exemption above does not reach
  gateway Teams: `ploegd` refuses their client claim with
  `409 credential_gateway_team`. Confirmed by
  `TestClaim_AGatewayTeamsClaimNeedsNoWorkerProxiesButAQualifiedHarness` and
  `TestAGatewayTeamsWorkIsNeverClaimedByAClient`.
* 2026-12-14 — The Agent Substrate trigger fired. Since v1.0.0 (2026-11-05)
  each actor has its own default-deny `EgressPolicy`, so two Runs can carry
  different credentials to the same host, attached at an egress gateway from a
  pluggable `CredentialProvider`, an actor JWT or an RFC 8693 exchange. It
  does not enforce forge fences. The re-evaluation ([Unfold record](https://github.com/unfold-hq/unfold/blob/development/apps/unfold/docs/research/2026-12-14-agent-substrate-fit.md))
  keeps this decision and Ploeg's own gateway (ADR-0197); Substrate would only
  matter as a separate executor for paused Runs.
* 2026-12-24 — `acp/opencode` joined the qualified harnesses. The live
  conformance suite passed for it with both proxies on
  ([record](../research/2026-10-04-isolation-qualification.md#2026-12-24-acpopencode)),
  which is the condition the [ACP profiles](../contracts/acp-profiles.md) page
  sets. No cluster Run has used it yet. The status and the decision above are
  unchanged.
* 2026-12-25 — `claude-code` joined the qualified harnesses. The live test the
  owner chose on 2026-11-27 passed for it with both proxies on
  ([record](../research/2026-10-04-isolation-qualification.md#2026-12-25-claude-code)),
  and a Team ran on it in a cluster under P1, also through the credential
  gateway. The status and the decision above are unchanged.
* 2026-12-26 — A client may now claim a gateway Team's Run (owner decision,
  [ADR-0197](0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md)).
  It receives no forge credential, and its session pushes through the
  gateway. This replaces the refusal recorded on 2026-11-18, which stays only
  where ploegd accepts no Claude sessions.
