---
type: landing
audience: [owner, operator, integrator, contributor, agent]
owner: ploeg
last_verified: 2026-09-23
verified_by: "mise run docs-check (every link resolves); llms.txt links this page"
---

# Ploeg documentation

Use these sources for the current implementation. The [architecture](architecture.md) distinguishes implemented behavior from remaining limits; the [ADR index](adrs/README.md) distinguishes accepted decisions from proposals.

## Try it

- [Ploeg at a glance](at-a-glance.md): what Ploeg does for you, what it works with, and what is supported, experimental or planned
- [Quickstart](quickstart.md): verify a release's signatures, install it on a local kind cluster and complete one Run with a fake model and a local forge

## Operate

- [Self-hosting security contract](ops/self-hosting-security.md): chart controls, cluster responsibilities, identity gaps and version-specific qualification

- [Operator runbooks](how-to/index.md): stuck Leases and Runs, credential rotation, draining, spend, database recovery
- [Managed workers and recovery](ops/managed-workers.md)
- [Network policies](ops/network.md): what every Ploeg pod may reach, how the chart derives it, and what your CNI must enforce
- [Metrics and alerts](ops/alerts.md)
- [Data retention](ops/data-retention.md): what Ploeg keeps about work, Runs, transcripts and spend, for how long, the settings that control sensitive content, and what is never deleted for accounting
- [Briefings: versions, catch-up, usefulness and replay](ops/briefings.md)
- [Tracker configuration](ops/board.md)
- [Configuration reference](reference/configuration.md): every environment variable and Helm value, generated from the source
- [Ploeg features by bounded context](reference/features.md): every feature grouped into Dispatch, Integration, Execution and Harness in the domain model's words, with each context's ports and adapters, status and evidence
- [Support and qualification matrix](reference/support-matrix.md): per release line, what is supported, tested in CI or qualified live, with the evidence for each cell
- [Accounting invariants](reference/accounting-invariants.md): the rules Ploeg keeps for inference budgets, holds and settlement, and the tests that check them
- [Leases and cancellation](reference/leases-and-cancellation.md): the Lease lifecycle, fencing, the three-strike rule and timing bounds, with the tests that prove them
- [CI and infrastructure](ops/ci-and-infra.md)
- [Credentials](ops/credentials.md): every secret the workflows read, what stops without it, who can replace it, when it ends and how to replace it
- [Experimental releases](ops/release-versioning.md)
- [Verify a release](ops/verify-a-release.md): check a release's checksums, signatures, attestations, SBOM and provenance without an account
- [Release runbook](ops/release-runbook.md): cut, publish, check, recover and rehearse a release
- [Compatibility policy](ops/compatibility.md): what each release keeps working, deprecation, rollback and version pairs
- [Stable channel plan](ops/stable-channel-plan.md): proposed gates, promotion, support window and signing for stable releases, with open decisions

## Integrate

- [Published contracts and schemas](contracts/README.md)
- [Managed worker control](contracts/worker-control.md)
- [Tracker execution binding](contracts/tracker-execution.md)
- [Operator candidate delivery](contracts/operator-delivery.md)
- [Executor launch](contracts/executor.md)
- [ACP harness profiles](contracts/acp-profiles.md)

## Security

- [Threat model](security/threat-model.md): the supported deployment profile, trust boundaries, STRIDE per element and findings
- [Credential flow of a Run](security/credential-flow.md): every credential a Run touches, who mints it, its scope and lifetime, and what revokes it
- [Security self-assessment](security/self-assessment.md), following the CNCF TAG Security and Compliance outline
- [Reporting a vulnerability](../SECURITY.md)

## Understand and change

- [Architecture](architecture.md)
- [Domain source](domain/model.yaml), generated [overview](domain/overview.md), [glossary](domain/glossary.md), [rules](domain/rules.md), [entities](domain/entities.md) and [events](domain/events.md)
- [Decision ledger](adrs/README.md)
- [Product intent and design history](design.md)
- [Brand identity](brand/README.md) and [trademark policy](brand/TRADEMARK.md)
- [CNCF Sandbox eligibility](cncf/eligibility.md): the earliest filing date and the maintainer blocker
- [Capacity and work in progress](cncf/capacity.md): weekly hours, the work-in-progress cap and who approves paid qualification spend
- [Licence inventory](cncf/license-inventory.md): every distributed component against the CNCF licence policy
- [Day 0 technical review](cncf/day-0.md): the CNCF General Technical Review's Day 0 answers
- [Ecosystem fit](cncf/ecosystem-fit.md): Ploeg beside kagent, Hive Commons, agent-sandbox and the rest, dated and sourced
- [Sandbox application draft](cncf/application-draft.md): answers keyed to the form's fields, with the gaps before filing
- [Baseline verification record](cncf/evidence/baseline.md): the commit, commands, environment and results of a fresh-clone `mise run verify`

The [backlog](backlog.md), [OpenSpec changes](../openspec/changes/) and [research dossiers](research/) retain plans and evidence. Their existence does not establish implemented behavior or current priority.

Human readers and agents use these same Markdown pages. JSON schemas define published wire shapes; YAML is the source for generated domain views. The [machine discovery index](../llms.txt) links here without copying the specification.
