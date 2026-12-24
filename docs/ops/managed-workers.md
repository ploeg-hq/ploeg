# Managed-worker deployment and reconciliation

The [worker-control contract](../contracts/worker-control.md) defines the implemented authority and accounting behavior. [ADR 0025](../adrs/0025-management-authority-stays-in-the-control-plane.md) records the decision and remains proposed. Configure desired state in Git; this guide does not authorize live deployment or secret-value entry by an agent.

## Upgrade existing deployments

**This is a breaking configuration change.** Managed authentication is now the default. Existing unauthenticated worker requests and worker-side LiteLLM administration do not continue automatically. An image-only upgrade with the previous configuration can fail controller or worker startup; managed mode fails closed when its identity, broker or policy inputs are missing.

Before reconciling the new application and chart revision, provision the signing and bootstrap Secret references described below, register each worker's team/role scope, and configure positive budgets and explicit model scopes in the controller. Move LiteLLM management credentials to the controller and remove them from every worker container. Update controller and worker workloads together for managed operation. Complete or explicitly stop existing executors before changing their authentication generation; a rejected old credential does not authorize a replacement paid attempt.

An existing deployment that needs temporary compatibility must opt in through `executor.workerAuth.mode: legacy` and provide the optional `executor.workerAuth.staticInferenceSecret` when its harness requires a key. The chart sets both the controller's `PLOEG_WORKER_AUTH_MODE=legacy` and the worker's `PLOEG_LLM_CREDENTIAL_MODE=static-compatibility`. Standalone deployments must set both explicitly. This compatibility path accepts the historical worker control model and lacks managed accounting guarantees; it does not restore worker-side LiteLLM administration. Do not configure managed signing or bootstrap material alongside legacy mode.

**The chart default is the strict isolation profile** ([ADR 0136](../adrs/0136-the-chart-default-is-the-strict-isolation-profile-and-privileged-dind-is-an-acknowledged-opt-in.md), a recorded break against `v0.2.0-rc.47` in [breaking-changes.yaml](../contracts/breaking-changes.yaml)). `executor.harness.dind` is `false`: a worker that rendered a privileged Docker-in-Docker sidecar from the old default now renders without it, with both credential proxies on. A team or Role whose gates build inside a container sets `harness.dind: true` together with `harness.acknowledgePrivilegedDind: true` on the Role, the team or `executor.harness`; without the acknowledgement the render fails with a message naming what the harness would receive (the privileged daemon's client certificates, the real per-Run model key and, for a writer, the real forge token). The acknowledgement renders the same objects the old default did, so an existing DinD deployment changes nothing but those two values.

**The harness runs in its own container** ([ADR 0138](../adrs/0138-a-harness-runs-in-its-own-container-and-no-credential-enters-it.md), a recorded break against `v0.2.0-rc.50` in [breaking-changes.yaml](../contracts/breaking-changes.yaml)). `executor.harnessContainer` is `separate`: every workload with both credential proxies on and no DinD renders a Run pod with two containers. `harness`, a native sidecar (`initContainers[].restartPolicy: Always`) from the agent image, runs `ploeg-worker harness-serve` and mounts the work directory, the toolchains and nothing secret. `worker`, the Job's main container, runs `ploeg-worker` from the ploeg-worker image (`worker.image`, digest-pinned by the release) and keeps every `secretKeyRef`. Upgrading needs no new value, but check four things:

1. Kubernetes 1.29 or later, as the DinD sidecar already required: native sidecars are what end the pod when the worker exits.
2. A cluster that pulls from a private registry mirrors `ghcr.io/ploeg-hq/ploeg-worker` next to `ploegd`. If you set `executor.workerImage`, it now names the worker container's image too, so point it at a ploeg-worker image: the ploegd image has no git, and the worker refuses to start without it.
3. The worker namespace's quota grows by `executor.workerContainerResources` per Run pod (250m CPU and 512Mi by default).
4. The agent image's own entrypoint stays unused, as before: the harness container runs the launcher, a static binary the `worker-bin` init container copies in, and the launcher starts the harness without a TTY, exactly as the worker did.

A team that cannot move yet sets `executor.harnessContainer: shared` (or `harness.harnessContainer: shared` on one team or Role), which renders the old single container byte for byte and prints a deprecation note on install and upgrade. `shared` is deprecated now and removed in the minor after 0.2 ([compatibility policy](compatibility.md#deprecation)). Workloads with DinD, a credential proxy off or `claude-environment` keep the single container without a setting, because they are outside the profile the separate container protects; asking for `separate` on one of them fails the render.

### Credential isolation is required

**Every Role now runs with its credentials isolated from its harness** ([ADR 0034](../adrs/0034-the-harness-gets-placeholders-the-worker-keeps-credentials.md), amendment of 2026-11-18). Writers and readers alike need both `executor.forgeTokenIsolation` and `executor.litellm.keyIsolation` at `proxy`, a harness qualified for them (`openhands`, `acp` with profile `openhands` or `opencode`, or `exec`) and no DinD. This holds under every `supportProfile`, `unsupported` included. A Team behind the credential gateway of [ADR 0197](../adrs/0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md) meets it through the gateway instead of the proxies; see [Run pods without credentials](#run-pods-without-credentials-proposed).

Two places refuse what misses it, and both name the Team, the Role and what is missing under `credential_isolation_required`:

* `helm template` and `helm upgrade` fail the render.
* `ploegd` answers a worker's claim with `403 credential_isolation_required` before it claims a Run, so the Work Item stays queued. A worker from before this release sends no `llmKeyIsolation` and is refused too: upgrade `ploegd` and the workers together, as [compatibility](compatibility.md#version-pairs) already requires.

What stops, and how to fix it:

| What the values have | What happens now | Fix |
| --- | --- | --- |
| `executor.forgeTokenIsolation: ""` or `executor.litellm.keyIsolation: ""` | Every Role is refused | Set both back to `proxy`, the default |
| `harness.credentialIsolation: ""` on a Role, team or `executor.harness` | That workload is refused | Remove the override, or set it to `proxy` |
| `harness.dind: true` (with `acknowledgePrivilegedDind`) | That workload is refused; DinD turns both proxies off and reaches a daemon that is root on the node | Set `harness.dind: false` and give the Role its toolchains as image volumes ([toolchains and checks](../how-to/give-runs-a-toolchain-and-checks.md)) |
| `harness.name: claude-code` | Refused; it is not qualified with both proxies | Run the Role on `openhands`, `acp` profile `openhands` or `opencode`, or `exec` |
| `harness.name: acp` with a profile other than `openhands` or `opencode` (the default, qualified on 2026-12-24) | Refused, also as an entry of a team's `harnesses` | Use `acp.profile: openhands` or `opencode`, or another qualified harness |
| `harness.name: claude-environment` dispatched by a worker | Refused; the claude-runner holds the Run's forge credential itself | Move the Role to a qualified harness until the credential gateway carries Claude environments |
| OpenHands writers on a deployment with the forge proxy off | Refused; only the forge proxy refuses a push that changes `.openhands/hooks.json` ([ADR 0148](../adrs/0148-every-acp-profile-asks-before-a-mutation-outside-allow-always-and-openhands-refuses-a-repository-that-ships-hooks.md)) | Set `executor.forgeTokenIsolation: proxy` before upgrading |

A Team behind a credential gateway ([ADR 0197](../adrs/0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md), `PLOEG_CREDENTIAL_GATEWAYS`) meets the requirement through its gateway: a claim the gateway admitted needs no worker proxies, only a qualified harness.

Client-carried Runs (`claudeEnvironment.carrier: client`, [ADR 0112](../adrs/0112-a-claude-environment-run-uses-the-claude-login-of-the-person-it-acts-for.md)) are not affected. The requirement covers Run pods in the cluster. A client-carried Run happens in the person's own Claude Code session on their own machine with their own login. It still gets a forge credential minted per Run, for its one repository, and short-lived. The exemption does not reach a Team behind a credential gateway: ploegd refuses its client claim with `409 credential_gateway_team`.

Before upgrading, render the new chart against your values with `helm template`; every refusal it prints is a Role that would stop taking work. A standalone worker sets `PLOEG_FORGE_TOKEN_ISOLATION=proxy` and `PLOEG_LLM_KEY_ISOLATION=proxy` itself.

## Run pods without credentials (proposed)

`executor.credentialGateway.enabled: true` renders the credential gateway of [ADR-0197](../adrs/0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md). It is proposed and opt-in, off by default; with it off, nothing in the render changes. With it on, the chart renders:

* In the executor namespace, `ploeg-credential-gateway`: a Deployment of `executor.credentialGateway.replicas` (2) from the ploeg-worker image, a Service with the ports `control` 8080, `forge` 8081 and `model` 8082, a PodDisruptionBudget of one, and a ServiceAccount whose Role reads Pods in that namespace and nothing else. The gateway mounts only the bootstrap Secret's `<team>--<role>` entries of this release's teams and Roles, and a projected ServiceAccount token for the audience `ploegd` that expires after ten minutes.
* Every Run pod (ScaledJob, CronJob and SandboxTemplate) with `PLOEG_CREDENTIAL_GATEWAY=on` and its `PLOEG_API_URL`, `PLOEG_CREDENTIAL_GATEWAY_FORGE_URL` and `LLM_BASE_URL` pointing at the gateway's Service, and without `PLOEG_WORKER_BOOTSTRAP_TOKEN`, `AGENT_BUILDER_TOKEN`, `FORGE_URL` or the credential proxy variables. The render reads each Run pod back and fails if any container still takes a `secretKeyRef` or an `envFrom` Secret, if the pod has a `secret` or `projected` volume, or if it mounts a ServiceAccount token. The sandbox launcher runs no harness and keeps its bootstrap token.
* A NetworkPolicy that lets Run pods reach only cluster DNS and the gateway on 8080 to 8082, plus the telemetry endpoints and `networkPolicy.worker.extraEgress` a team opted into, which must not need a credential. The gateway accepts only Run pods of its namespace and reaches ploegd, the forge, the model gateway and the Kubernetes API.
* For ploegd: `PLOEG_CREDENTIAL_GATEWAYS`, which binds the gateway's namespace and ServiceAccount to the executor's teams; a ClusterRole `<release>-tokenreview` that lets ploegd create TokenReviews; and, without a secret store, a projected Kubernetes API token for that call.

The gateway runs on nodes without Run pods: a required pod anti-affinity against `app.kubernetes.io/name: ploeg-worker` by node, and when `executor.nodeSelector` names a Run pool, a node affinity that keeps it out. The chart cannot count nodes, so it cannot refuse a cluster where no such node exists; there the gateway stays `Pending`. `executor.credentialGateway.acknowledgeSingleNode: true` relaxes both rules to preferred and labels every Run pod and the gateway `ploeg.webgrip.dev/credential-gateway-shared-node: "true"`. It only relaxes placement; it does not detect a single node.

The render refuses gateway mode with `executor.workerAuth.mode: legacy`, with `executor.workerAuth.hmacCapability: off` (the gateway accepts the Run's HMAC capability), with `claudeRunner.enabled` or a `claude-environment` harness on any team or Role (their Anthropic traffic and pushes need the gateway's Anthropic route, which is not built), with a Claude Code plugin variable read from any Secret, with `networkPolicy.enabled: false` (a Run pod would reach ploegd, the forge and the model gateway around the gateway), and with any `executor.runtimeTeams.pools` (a pool's worker holds a pool bootstrap and the in-worker proxies; its pod would also go through the same credential-free Run pod check). Tune `executor.credentialGateway.limits` (per Run and route family: requests per second, burst and bytes per second; and `maxUpstreamConnections`), `resources`, `nodeSelector` and `tolerations` as needed.

A worker with `PLOEG_CREDENTIAL_GATEWAY=on` holds no credential. It refuses to start when it finds a credential variable (`PLOEG_WORKER_BOOTSTRAP_TOKEN`, `AGENT_BUILDER_TOKEN`, `LLM_API_KEY`, a Claude or Anthropic credential, any `PLOEG_CLAUDE_PLUGIN_ENV_*`), a mounted ServiceAccount token, an in-worker credential proxy setting, or no gateway URL. It claims through the gateway, and a claim ploegd answers without `credentialGateway: true` ends the Run `stuck` with `credential_gateway_unavailable` before anything runs: the worker never falls back to a credential of its own. It then uses the Run's capability as its forge token against the gateway's forge URL and as its model key against the gateway's model URL, for its own git and API calls and the harness's alike, and never asks ploegd for a key or a forge refresh. The gateway's contract is in [credential gateway](../contracts/credential-gateway.md). Gateway mode needs per-Run forge credentials (a forge broker that mints): ploegd hands the gateway the minted credential and never the shared token.

## Configure the controller

Keep LiteLLM management authority in the controller workload. Worker bootstrap credentials, controller signing material and the bootstrap registry originate in the vault and reach Kubernetes through the estate's ExternalSecret process. Commit Secret references and configuration structure, never their values.

| Setting | Requirement |
| --- | --- |
| `executor.workerAuth.mode` | `managed` by default; `legacy` is explicit compatibility |
| `executor.workerAuth.signingKeySecret` | Secret name and key for the controller-only signing material; at least 32 bytes |
| `executor.workerAuth.bootstrapSecret` | Secret name and `registryKey` for the controller registry |
| Bootstrap registry structure | JSON array whose entries have `token`, `team` and `role`; tokens are at least 32 bytes and unique per scope |
| Bootstrap Secret worker entries | Separate keys named `<team>--<role>`, or `<team>--default` for an empty role; each worker receives only its entry |
| `executor.workerAuth.additionalLLMPolicies` | Additional trusted team/role policies, including the `operator` role for a workbench consumer |
| `executor.litellm.masterKeySecret` | Controller-only LiteLLM management Secret reference |
| `executor.litellm.keyDuration` | Positive Go duration between one second and 24 hours |

The controller needs LiteLLM 1.103.0 or later. It finds a Run's keys with an exact `key_alias` filter on `GET /key/list`, and the orphan sweep asks for `key_alias=ploeg-&substring_matching=true&status=active`, so each lookup reads only the matching keys instead of every key the gateway has ever held. Blocked keys are kept for their spend history, so that list only grows. LiteLLM 1.102 and earlier accept only `status=deleted` and answer the sweep's request with `400`, which fails the sweep instead of skipping it. The filters were checked against LiteLLM's source at v1.103.0 and v1.105.1 (`list_keys` in `litellm/proxy/management_endpoints/key_management_endpoints.py`). `status=active` leaves out blocked and expired keys, so the sweep no longer blocks a key that has already expired; LiteLLM refuses an expired key on its own. The sweep blocks a key only when its Run is in this installation's database and has ended, so two installations can share a gateway, and a restored copy of a database can run beside the original.

The chart builds policies from each effective team/role model, `models` list and budget. An additional policy contains `team`, `role`, `budgetUsd`, `models` and `ttl`, and optionally `defaultModel`, `litellmTeamId` and `mcpAccessGroups`. `models` is what an operator admission may choose for the Role's Runs and `defaultModel`, which must be one of them, is what a Run calls otherwise; a policy with one model needs no default ([ADR-0103](../adrs/0103-an-operator-admission-may-choose-each-runs-model-from-the-models-its-roles-policy-lists.md)). A Run stores its one resolved model when its Round opens, and its Inference Account and key are scoped to that model alone, never the whole list. The claim response carries it and the worker calls it, so roll out workers that read the claim's `model` before a Role lists a second model: an older worker calls its pod's `LLM_MODEL`, which the key then refuses. Team/role combinations must be unique; budgets must be finite and positive; model scopes must be nonempty; MCP access groups need a LiteLLM team id ([ADR-0078](../adrs/0078-runs-reach-read-only-mcp-tools-only-through-the-gateway-bounded-by-a-litellm-team.md)). A team sets both with `executor.teams[].litellmTeamId` and `executor.teams[].mcpAccessGroups`: ploegd mints the Run's key with `team_id` and `object_permission.mcp_access_groups`, and a `claude-code` Run loads the gateway's `/mcp` as its only MCP server, through the worker's key proxy. `GET /api/v1/operator/mcp-servers` reports each Team whose policies carry access groups as a static server `<team>.gateway-access-groups` of kind `gateway-access-groups`, with `gatewayAccess` naming, per Role, the LiteLLM team and the access groups its Runs' keys carry; it has no URL and no tools of Ploeg's own, cannot be attached to another Team, and is listed whether or not `toolRegistry` is configured ([ADR-0199](../adrs/0199-mcp-servers-and-skill-sources-are-registered-per-tenant-attached-to-a-teams-roles-by-id-and-reached-only-through-the-credential-gateway.md) section 8). A consumer without `manageTools` sees it for the Teams it may read. The effective account authorization is the smaller of the trusted policy cap and the positive authorization already recorded on the Run. Repeated reservation must match the existing immutable account policy. When the gateway refuses a Run because that LiteLLM team budget, or a user, organization or other budget wider than the Run's key, is spent, the Run fails `shared_budget_spent` and its Work Item parks at `needs_human` naming the budget, without a retry ([ADR-0111](../adrs/0111-a-spent-litellm-budget-wider-than-the-runs-key-parks-the-work-item.md)). The Run's own key over its cap stays `infra_llm` and is retried with a fresh key.

Outside Helm, the controller reads `PLOEG_WORKER_AUTH_MODE`, `PLOEG_WORKER_SIGNING_KEY`, `PLOEG_WORKER_BOOTSTRAPS` and `PLOEG_WORKER_LLM_POLICIES`. The worker reads `PLOEG_WORKER_BOOTSTRAP_TOKEN` and `PLOEG_WORKER_ID`, falling back to downward-API `POD_UID` for identity. These are deployment inputs, not values to place in repository examples.

Rotate bootstrap or signing material through the same GitOps and vault process. Replacing the single signing key invalidates existing signed capabilities; this implementation does not provide overlapping signer generations. Plan rotation around active Runs or accept their explicit interruption and retained spend holds.

## Run the workers in a namespace of their own

By default the worker pods run beside `ploegd` and its Secrets. `executor.namespace` moves them to another namespace, and from chart 0.3.0 profile P1 requires that ([ADR-0169](../adrs/0169-worker-workloads-render-into-a-namespace-of-their-own-and-profile-p1-refuses-a-shared-one-from-chart-0-3-0.md)). The chart creates neither the namespace nor its Secrets, so do both before the upgrade.

1. Create the namespace with the Pod Security level the workers fit:

   ```sh
   kubectl create namespace ploeg-workers
   kubectl label namespace ploeg-workers pod-security.kubernetes.io/enforce=restricted
   ```

2. Put the Secrets there that the worker pods read, under the same names, from the same vault entries as their originals:

   | Secret | What to put in it |
   | --- | --- |
   | `executor.workerAuth.bootstrapSecret.name` | Only the `<team>--<role>` keys, and `pool--<tenant>--<harness>` for a runtime pool. Never the `registryKey`: it holds every token, and only `ploegd` reads it |
   | The forge token Secrets of the executor and its Teams | The same keys, for writing and for read-only Roles |
   | `imagePullSecrets` | When the worker or agent image needs a login |
   | Secrets a harness login or plugin names | The same keys |
   | `executor.scaler.passwordSecret` | Under the `keda` and `sandbox` executors |

   The signing key, the LiteLLM management key and the database password stay in the release namespace.

3. [Drain the workers](../how-to/drain-workers.md). The upgrade deletes the ScaledJobs or CronJobs in the old namespace, and a Run that still works there goes with them.
4. Set `executor.namespace: ploeg-workers` and upgrade. If you set `executor.apiUrl`, it must work from the new namespace too: use `http://<service>.<release namespace>.svc:8080`, not the short Service name.
5. Hand Ploeg a ticket and look at the first worker pods:

   ```sh
   kubectl -n ploeg-workers get pods
   ```

   `CreateContainerConfigError` means that a Secret or a key is missing, and `kubectl -n ploeg-workers describe pod` names it. Tickets wait meanwhile and no attempt is used up. The next worker pod starts once the Secret is there.

A rotated bootstrap or forge token has to reach both namespaces.

## Validate before rollout

Run the repository gates through the pinned toolchain:

```sh
mise exec -- go build ./...
mise exec -- go vet ./...
mise exec -- go test ./...
mise exec -- helm lint ops/helm/ploeg
mise exec -- ./scripts/helm-golden.sh check
```

Use the Helm version pinned in `mise.toml`. [The render script](../../scripts/helm-golden.sh) checks default, executor, CronJob, GitLab and monitoring cases. Inspect rendered worker containers for controller signing material, the full bootstrap registry, LiteLLM management credentials and operator credentials; none belongs there. Confirm workers still disable service-account token mounting. The rendered controller must receive the configured management Secret references.

The automated tests use synthetic credentials and fake external services. The [accounting tests](../../pkg/store/llm_accounts_test.go) use PostgreSQL and exercise crash boundaries, concurrent mint intent, trusted reconciliation and late charge deltas. The [worker tests](../../pkg/worker/environment_test.go) execute a child process to inspect its effective environment; [Git tests](../../pkg/worker/git_test.go) inspect a real clone's configuration. They do not qualify a live gateway's block/cache propagation or final billing latency.

Before you change a harness version in the agent image, run `mise run harness-conformance` from the repository root with that version on `PATH`; [install-agent-harnesses.sh](../../scripts/install-agent-harnesses.sh) installs the versions the image pins. The suite makes model calls and needs `PLOEG_CONFORMANCE_LLM_BASE_URL`, `PLOEG_CONFORMANCE_LLM_API_KEY` and `PLOEG_CONFORMANCE_LLM_MODEL`. It drives each ACP profile in `PLOEG_HARNESS_DELIVERY_PROFILES` through a writer Run with both credential proxies on ([ACP profiles](../contracts/acp-profiles.md#before-a-team-uses-opencode-qwen-code-or-goose)), reports which instruction files each harness loads by itself and checks that `claude-code` does not run a target repository's hooks or `.mcp.json` servers ([live_test.go](../../pkg/harness/harnesstest/live_test.go)). The offline [argv test](../../pkg/harness/adapters/claudecode/claudecode_test.go) runs a fake `claude` in every `go test` run.

## Reconcile uncertainty

1. Establish the Work Item, Shift and Run through the authorized operator view. Inspect the account state and retained budget hold. Do not extract or share raw worker credentials.
2. Stop the runtime and confirm gateway blocking through the controller. Retain the alias and hashed accounting identity. Missing key history is uncertainty, not proof of no spend.
3. Obtain trustworthy final provider/gateway evidence, including any delayed usage. Keep that evidence with the operational record. An observed gateway snapshot alone is provisional.
4. The controller's settlement sweep is the trusted caller of `Store.ReconcileLLMAccount`. On every sweep interval it pages finished Runs whose account is still `reserved`, or `blocked` and unchanged for `PLOEG_LLM_SETTLE_AFTER` (default `15m`). An account with no durable sign of a mint (no gateway key identity, no positive observation and no `llm.minting`, `llm.issued` or `llm.unknown` audit record) settles at zero with `ploegd:mint-never-began` evidence. Any other blocked account settles at the total of LiteLLM's spend logs (`GET /spend/logs?api_key=`) for its recorded hashed key and any key still carrying its alias, with the alias, key and entry counts, amount, quiet-since time and read time as evidence. The same entries fill the Run's `agent_runs.usage`: summed `prompt_tokens` and `completion_tokens` become `inputTokens` and `outputTokens`, the distinct `model` values (the provider's model names) become `models`, the distinct `model_group` values (the aliases or fallback groups that served the calls) become `modelGroups`, the same sums per model become `byModel` (`model`, `inputTokens`, `outputTokens` and `costUsd`, each cost rounded to four decimals on its own), and the settled amount becomes `costUsd`. Other keys the harness reported, such as `sessionId`, are kept. An entry without token counts adds zero tokens; it never blocks settlement. The key's own running total is never the settlement source: LiteLLM writes it asynchronously and loses it when a key is deleted. Settlement therefore requires spend logs to stay enabled on the gateway; a gateway with spend logs disabled would report no entries, and only a recorded positive observation stops that from settling at zero. A minted account settled from no entries at all records its cost as unknown (`cost_known` false): the operator API reports its `settledUsd` as null and its Run `costStatus` as `unknown`, not as a zero cost, until an entry arrives. The response shape was first qualified against fakes. On 2026-10-25 it was compared with a live LiteLLM gateway: of 200 reconciled accounts, 199 matched the sum of their spend logs within 0.0001 USD, the declared tolerance (`run_llm_accounts` stores four decimals), and one settled 0.000837 USD above its logs because it settled at its higher observation; Ploeg's 43.2281 USD total was 0.000423 USD above the logs' ([live gateway accounting](../research/2026-10-25-live-gateway-accounting.md)). The sweep never settles `minting`, `issued` or `unknown` accounts and never settles below a recorded observation: when the spend logs total less than the highest spend Ploeg observed while the Run ran, it settles at the observation and records both amounts in the evidence (`usd=…` and `settled-at-observation=…`). It never treats a missing gateway key as zero. The block sweep moves such an account of a finished Run to `blocked` when the gateway reports that it holds no key for the account (no key with its alias in `/key/list` and a `404` from `/key/info` for its recorded key identity), and records that report as `litellm:key-absent` evidence on the `llm.blocked` audit event. Any other answer, including an error or an unreachable gateway, leaves the account as it was. A blocked account with a gone key then settles from its spend logs like any other, because spend logs outlive the key. An account with no recorded key identity and no key under its alias, such as one whose mint timed out, is settled from the spend logs that carry its key alias (`GET /spend/logs/ui?key_alias=`, evidence `litellm:spend-logs-by-alias`). Only entries whose alias matches exactly count, because the gateway's filter matches a substring. A capped or unreadable result fails and keeps the hold; a result with no entries settles with its cost unknown, like any minted account without entries. Only a failed read leaves the account for this manual procedure, which ends in step 5. This store operation is not exposed as a worker or unauthenticated HTTP settlement endpoint. Lengthen the quiet period if the gateway's spend writes lag further behind a block. A spend-log settlement stays provisional for `PLOEG_LLM_CORRECTION_WINDOW` (default `24h`; `0` makes it final at once). Every 15 minutes inside that window the correction sweep reads the account's spend logs again; a higher total charges only the difference to the Shift and is recorded as a `run_llm_adjustments` row and an `llm.reconciled` audit event marked `adjustment`, while `settled_at`, `settled_spend` and the first evidence stay as they were. The operator API's `settledAt`, `costFinalAt` and `costFinal` tell a provisional cost from a final one. The window is fixed at the first settlement, so changing the setting affects later settlements only.
5. When the gateway can no longer answer for the account, settle it from that evidence with `POST /api/v1/operator/unsettled-accounts/{runId}/settle` ([ADR-0155](../adrs/0155-an-operator-settles-an-account-the-gateway-cannot-answer-for-from-evidence-and-never-below-what-ploeg-observed.md), [how-to](../how-to/investigate-a-runs-spend.md#7-settle-an-account-from-evidence)). It needs an execute-capable consumer and `X-Ploeg-Actor`, settles only an account `GET /api/v1/operator/unsettled-accounts` lists, refuses an amount below the recorded observation, is final at once, charges the Shift, releases the hold, and audits `llm.reconciled` under the operator with the evidence. A repeated `commandId` changes nothing.
6. Verify the Shift's charged spend and remaining hold. If a later charge appears, retain the positive delta and reconcile a correction; never discard history or reset authorization to hide it.

A failed or interrupted execution does not authorize another paid attempt. An expired worker may no longer authenticate its own cleanup requests; controller sweeping handles that boundary. Unresolved accounts remain visible until external effects are established. Blocking a key retains accounting history and does not itself settle cost.

Legacy compatibility is configured deliberately with `PLOEG_WORKER_AUTH_MODE=legacy` and worker `PLOEG_LLM_CREDENTIAL_MODE=static-compatibility`. Its optional static inference Secret is configured through `executor.workerAuth.staticInferenceSecret`. This path keeps historical behavior and does not provide managed authority or conservative account guarantees for unmanaged Runs.

## See rejected worker requests

ploegd answers 401 to a worker request whose token, Run or worker id does not fit, and records the address it came from. An address gets 30 such records a minute, and all addresses together 600. After that ploegd answers its rejected requests with 429 and counts them, and when the minute ends it records the sum once. Requests that carry a valid token are never limited. ploegd does not trust forwarded headers, so callers behind one proxy share that proxy's address.

```sql
SELECT detail->>'source' AS source, sum(COALESCE((detail->>'suppressed')::int, 1)) AS rejected, max(at) AS last
FROM audit_log
WHERE action IN ('worker.request_rejected', 'worker.rejections_suppressed') AND at > now() - interval '1 day'
GROUP BY 1 ORDER BY 2 DESC;
```

A sum that is still open when ploegd stops is lost; the log line for each of the first 30 is not.

## Operating limits

Gateway budgets and TTLs bound exposure but cannot prove an exact monetary ceiling for requests already in flight. A confirmed pause in the operator workbench can retain the same capped inference key for an explicit resume; the key remains usable until blocked or expired. A strict per-request pause or generation fence would require an additional gateway enforcement mechanism.

The worker container carries the team's bootstrap token, which has no expiry, and the shared builder forge token, which can push to every repository the bot reaches; a per-Run key and forge token are minted on top. Since [ADR-0138](../adrs/0138-a-harness-runs-in-its-own-container-and-no-credential-enters-it.md) the harness runs in its own container of the pod (`executor.harnessContainer: separate`, the default), which mounts no Secret and has no environment of its own, so none of them is reachable from the harness by any same-container means. They are still in the pod: a node compromise or a kernel bug that crosses containers reaches them, and moving them out of the pod is the follow-up of ADR-0138 (mandatory per-Run minting, an expiring bootstrap credential, the egress gateway). A workload with DinD, a credential proxy off, `claude-environment` or `harnessContainer: shared` keeps the harness in the worker's container, where a same-user harness reads the token from the environment of the worker's `git` children; an acknowledged privileged DinD opt-in is a further exposure on top. Read-only role intent also does not establish repository write fencing when a shared write credential is configured.

The worker container runs `ploeg-worker` from the ploeg-worker image (Wolfi git and CA certificates on an empty base, no shell; [ADR 0144](../adrs/0144-every-published-image-is-built-on-a-base-that-scans-clean-and-pulls-without-credentials.md)), sized by `executor.workerContainerResources` (250m CPU and 512Mi by default, requests equal to limits); the harness container keeps `executor.workerResources`. When the agent, its build or its tests need more memory than that (1Gi by default), the kernel kills them; the Run then ends as `agent_error` with "The system killed the agent before it finished" as its reason. Raise `executor.workerResources`, or `workerResources` of the one Role that needs it. Raise the quota of the worker namespace by the worker container's share when upgrading. Both containers run as the uid of `executor.workerSecurityContext`, because both write the work directory. See [the architecture](../architecture.md) and [ADR 0013](../adrs/0013-push-rights-are-minted-per-run.md) for the existing forge boundary.
