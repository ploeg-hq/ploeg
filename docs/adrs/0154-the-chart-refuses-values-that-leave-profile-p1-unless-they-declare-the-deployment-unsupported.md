---
status: accepted
date: 2026-11-27
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-04-01
---

# The chart refuses values that leave profile P1 unless they declare the deployment unsupported

## Context and Problem Statement

Profile P1 is the one deployment the [threat model](../security/threat-model.md#the-supported-deployment-profile) covers, and the maintainer confirmed it on 2026-10-25 ([#15](https://github.com/ploeg-hq/ploeg/issues/15)). The chart renders P1 by default since [ADR 0136](0136-the-chart-default-is-the-strict-isolation-profile-and-privileged-dind-is-an-acknowledged-opt-in.md), but a single value still leaves it without a word: `networkPolicy.enabled: false`, `executor.workerAuth.mode: legacy`, a credential proxy set to `""`, a `credentialIsolation` override, an unqualified harness, `harnessContainer: shared`, a worker securityContext below `restricted`, the sandbox executor or the claude-runner. Finding [F-11](../security/threat-model.md#findings) records that gap, and [#16](https://github.com/ploeg-hq/ploeg/issues/16) requires such settings to fail clearly or be marked experimental. How does a values set say that it leaves P1, and what does the chart do when it does not say so?

## Decision Drivers

* A deployment outside the threat model must not look like one inside it, to its operator or to a reviewer reading the values.
* The way out must be written down in the values, the way ADR 0136 made privileged DinD a written acknowledgement.
* An upgrade must fail loudly with every departure named, never change a running deployment's shape silently.
* The chart can only check what it renders; the namespace's Pod Security level, the CNI, TLS and the gateway's version stay the installer's.

## Considered Options

* One top-level `supportProfile` value, `P1` by default: under `P1` the render fails and lists every departure; `unsupported` renders them and lists them in the install notes
* An acknowledgement value per departure, like `acknowledgePrivilegedDind`
* A warning in the install notes only
* Remove every setting that leaves P1

## Decision Outcome

Chosen option: "**One top-level `supportProfile` value**", because one value states one fact, that this deployment is outside the threat model, and the failure lists every reason at once so an operator fixes or acknowledges them in a single pass.

1. `supportProfile` is `P1` (the default) or `unsupported`; the schema refuses anything else.
2. Under `P1` the render fails when any of these holds, naming each one with the P1 value it needs: `networkPolicy.enabled: false`; `executor.workerAuth.mode: legacy`; `claudeRunner.enabled: true`; and, with the executor enabled, `executor.litellm.keyIsolation` or `executor.forgeTokenIsolation` other than `proxy`; `executor.workerSecurityContext` without `runAsNonRoot: true`, with `runAsUser: 0`, without `allowPrivilegeEscalation: false`, with `privileged: true`, without `ALL` dropped, with a capability added, or with a seccomp profile other than `RuntimeDefault` or `Localhost`; the derived worker container context failing the same checks or without a read-only root filesystem; and, for each worker workload, the sandbox executor with no resolved `runtimeClassName`, a resolved `harness.dind: true`, a harness outside `ploeg.isolationQualifiedHarnesses`, any `harness.credentialIsolation` override, or `harnessContainer` resolving to `shared`; and every image a worker pod runs that is not pinned by digest (`<reference>@sha256:<64 hex>`): the harness image (`harness.image` on the Role, the team or `executor.harness`, `executor.runnerImage`, or `claudeRunner.image` for claude-environment), each `harness.toolchains[].image`, the worker and worker-bin images (`worker.image` or `executor.workerImage` with a separate harness container, `image` or `executor.workerImage` with a shared one), `executor.dindImage` when DinD is on, the sandbox launcher's image, and `claudeRunner.image` while the claude-runner is enabled. Each message names the team and Role, the image and the value path it came from.
3. Under `unsupported` the same values render unchanged, and `NOTES.txt` lists each departure. An `unsupported` values set that meets P1 gets a note asking to set `P1` back.
4. The guards that already refuse a value keep their own message and run first: `acknowledgePrivilegedDind` (ADR 0136), a separate harness container with DinD (ADR 0138), and `security.workerAdmission` with DinD. A DinD workload therefore needs both its acknowledgement and `supportProfile: unsupported`: the first records the node-root hazard where it is taken, the second that the deployment is outside the model.
5. The P1 rows the chart cannot see stay with the installer and are not checked: Pod Security Admission on the namespace, a CNI that enforces NetworkPolicy, transport encryption, the gateway's version, the forge and its per-Run minting, Shift plans and Work Targets, webhook secrets, `ploeg-mcp` execute groups and registry egress.
6. Values that rendered before and leave P1 now fail until they set `supportProfile: unsupported`. The break is recorded against `v0.2.0-rc.72` in [breaking-changes.yaml](../contracts/breaking-changes.yaml) and ships as a `BREAKING CHANGE`; the image row is recorded against `v0.2.0-rc.82`.
7. The published chart stamps the digests of `image`, `worker.image` and `claudeRunner.image` at release (`scripts/package-chart.sh`), so an install from it pins those by default and only its agent and toolchain images need a digest. A render from a source checkout, where those digests are empty, must set them under `P1`.
8. With NetworkPolicies on, an empty `networkPolicy.ploegd.ingressFrom` leaves P1 from chart 0.3.0 ([F-45](../security/threat-model.md#findings)): the installer names the gateway, the operator consumers and Prometheus, and the chart adds its own callers. Before 0.3.0 the chart renders it and the install notes carry a warning naming the value, so a 0.2 deployment is told one minor ahead and does not break inside 0.2. The chart reads its own version (`semverCompare ">=0.3.0-0" .Chart.Version`), so the refusal starts with the first 0.3.0 candidate and no later edit is needed to switch it on. The break is recorded against `v0.2.0-rc.83`.

### Consequences

* Good, because F-11's settings no longer render under the supported label: a values set either meets P1 or says in one place that it does not.
* Good, because the failure names every departure, so an upgrade is one edit, not a loop of renders.
* Good, because a P1 worker runs only the bytes its values name: a moved tag cannot swap the agent, toolchain or worker image under a running deployment.
* Bad, because an agent image built on a moving tag must now be pinned and its digest bumped on each rebuild, by hand or by a dependency bot.
* Bad, because existing deployments outside P1 fail their next render until they add one value. Accepted: the message names the value, and the alternative is a deployment that silently claims coverage it does not have.
* Bad, because `unsupported` is coarse: once set, a further departure renders without another acknowledgement. The install notes list the current departures on every upgrade, which is where a reviewer sees them.
* Neutral: [ADR 0106](0106-a-run-declares-an-isolation-floor-and-a-cell-runs-it-at-the-strictest-class-it-can-honour.md), still proposed, names `executor.allowLegacy` for a per-Run isolation class. That gate is about one Run's class; `supportProfile` is about the deployment, and the two can coexist.

### Confirmation

* `scripts/helm-golden.sh check`, run by `mise run verify` and CI's `verify` job, renders `executor-default-worker-values.yaml` with one departure at a time (one case per condition in item 2, eleven of them unpinned images: a tag-only agent image at the global, team and Role tier, a truncated digest, a toolchain, the worker, worker-bin, sandbox launcher, DinD and claude-runner images) and requires each to fail with its own message under `P1` and to render under `unsupported`. It also requires the default values and `executor-default-worker-values.yaml` to render, `supportProfile: P2` to fail on the schema, the install notes of an `unsupported` render to list its departures, and the P1 notes to carry none. Removing the guard made all fifteen original cases fail the script, and a guard that always fails broke the default render, before this record was written. For the image row, `renders_p1` cases render a digest-pinned image at the Role and team tier, a pinned toolchain and a pinned `executor.workerImage`; an image check that never fires let all eleven image cases through (eight rendered, three failed only on their other departure), and one that always fires refused all seven `renders_p1` cases and `executor-default-worker-values.yaml`.
* `scripts/test-chart-network-policies.sh` renders `networkPolicy.enabled: false` with `supportProfile: unsupported`, so its "no policy" assertion cannot pass on a failed render.
* For clause 8, `scripts/helm-golden.sh` copies the chart at version 0.3.0 and requires an empty and a null `ingressFrom` to fail under `P1` with the F-45 message and to render under `unsupported`, a named `ingressFrom` to render a ploegd policy whose ingress lists that namespace plus the worker, launcher, ploeg-mcp and claude-runner pods, and `networkPolicy.enabled: false` not to report `ingressFrom`. On the source chart (0.2) it requires the empty list to render with the warning and the named list to render without it. `scripts/test-package-chart.sh` requires the packaged 9.9.9 chart to refuse the required values without callers. Each mutation failed the checks before this clause was written: a guard that never departs, a version gate always or never open, a check that ignores `ingressFrom`, one that ignores `networkPolicy.enabled`, and a note without its warning.
* `go test ./internal/compat/` sees an added optional property; the behavioural break is recorded in `docs/contracts/breaking-changes.yaml` under this record.

## Pros and Cons of the Options

### An acknowledgement value per departure

* Good, because each hazard is acknowledged where it is set, as DinD is.
* Bad, because ten more booleans across four levels of the override chain is a value surface nobody can review, and the threat model's question is whether the deployment is covered, which is one answer.

### A warning in the install notes only

* Good, because nothing breaks.
* Bad, because GitOps controllers do not show notes, so the warning reaches nobody, and #16 asks for a clear failure or an explicit designation.

### Remove every setting that leaves P1

* Good, because the chart could then render only the supported profile.
* Bad, because DinD gates, the claude-runner and the sandbox executor serve real deployments, and their removal is each its own decision under ADR 0134's deprecation window.

## Re-evaluation triggers

* A second supported profile is defined in the threat model, which turns `supportProfile` into a choice among profiles.
* ADR 0106 is accepted and its isolation classes cover what `supportProfile` checks for workers.
* A P1 row the chart cannot check today becomes visible to it, such as the namespace's Pod Security label through a `lookup` the chart adopts.
* Two adopters report that `unsupported` hid a departure they did not mean to make.

## More Information

* Finding: [threat model F-11](../security/threat-model.md#findings); issue [#16](https://github.com/ploeg-hq/ploeg/issues/16).
* Code: `ops/helm/ploeg/templates/_support_profile.tpl`, `ops/helm/ploeg/templates/NOTES.txt`, `supportProfile` in `values.yaml` and `values.schema.json`; tests in `scripts/helm-golden.sh`.
* 2026-10-25: proposed.
* 2026-10-25: amended. The maintainer admitted the sandbox executor to P1 under a VM runtime class, since the F-04 requalification ran on sandbox under Kata. Clause 2 refuses a sandbox workload only when it resolves no `runtimeClassName`, where it used to refuse the sandbox executor outright.
* 2026-10-27: amended. The owner decided that profile P1 requires every image a worker pod runs to be pinned by digest ([#299](https://github.com/ploeg-hq/ploeg/issues/299)). Clause 2 gains the image row, clause 7 says which digests the release stamps, and the break is recorded against `v0.2.0-rc.82`.
* 2026-10-28: amended. Finding F-45 ([#355](https://github.com/ploeg-hq/ploeg/issues/355)): clause 8 makes naming ploegd's callers part of P1, warned before chart 0.3.0 and refused from it, recorded against `v0.2.0-rc.83`.
* 2026-11-27: owner decision: accepted; the code on `development` matches the text: `supportProfile: P1` in `ops/helm/ploeg/values.yaml` with its refusal cases in `scripts/helm-golden.sh`, and `scripts/test-chart-network-policies.sh`.
* 2026-12-24: amended. The chart also refuses a value it does not know. A misspelt setting at the top level or under `image`, `worker`, `executor`, `claudeRunner.image`, `database`, `service`, `webhook` and `tracker.clickup` used to render without a word, so an operator believed in a limit or an isolation setting that was not there. The schema now closes every object with fixed names; maps with names of the operator's own (`env`, resources, selectors, security contexts, `config`) stay open, as do `global`, the `enabled` a parent chart passes down and top-level `x-` keys for YAML anchors. An unknown value had no effect before, so the refusal takes nothing away; it is recorded against `v0.2.0-rc.191`, and `scripts/test-chart-refuses-unknown-values.sh` checks it.
