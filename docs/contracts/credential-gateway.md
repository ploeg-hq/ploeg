# Credential gateway

The credential gateway of [ADR-0197](../adrs/0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md) (proposed) runs outside every Run pod and attaches the credentials ploegd minted for a Run to the requests that Run makes. This page states the contract the implementation in [pkg/credentialgateway](../../pkg/credentialgateway/) and [pkg/httpapi/credential_gateway.go](../../pkg/httpapi/credential_gateway.go) meets. The wire types are in [pkg/gatewaycontract](../../pkg/gatewaycontract/contract.go).

Gateway mode is opt-in. ploegd turns it on for the Teams that `PLOEG_CREDENTIAL_GATEWAYS` binds to a gateway. Nothing changes for a Team that no gateway serves.

## ploegd configuration

`PLOEG_CREDENTIAL_GATEWAYS` is a JSON list. Each entry names a gateway by the namespace and ServiceAccount that TokenReview reports for its projected token, and the Teams it serves:

```json
[{"namespace": "ploeg-runs", "serviceAccount": "ploeg-credential-gateway", "teams": ["builders"]}]
```

A Team belongs to one gateway at most. Gateway mode needs managed worker mode with the HMAC worker capability: the capability the gateway accepts is the Run's `controlToken`, and the key that seals grants at rest is derived from `PLOEG_WORKER_SIGNING_KEY` (HKDF-SHA256, AES-256-GCM, the Run token as additional data). ploegd refuses to start with `PLOEG_CREDENTIAL_GATEWAYS` and `PLOEG_WORKER_HMAC_CAPABILITY=off` or legacy worker mode. ploegd needs permission to create `tokenreviews.authentication.k8s.io` and its own ServiceAccount token.

## How a gateway proves itself

Every request a gateway sends ploegd carries `X-Ploeg-Gateway-Authorization: Bearer <projected token>`, a ServiceAccount token for the audience `ploegd`. ploegd verifies it with TokenReview, caches a verified token for one minute by its SHA-256, and maps it to the binding whose namespace and ServiceAccount match. No other secret identifies a gateway.

## The claim

The worker of a gateway Team sends `POST /api/v1/claim` to the gateway with no `Authorization` and its worker identity in `X-Ploeg-Worker-ID`. The gateway:

1. resolves the source address to exactly one pod of its namespace that matches the Run pod selector, is `Running`, is not being deleted and is controlled by a `Job` or a `Sandbox`. A container starts before Kubernetes reports its pod as running, so a claim from an address without a pod, or with a pending one, waits up to 10 seconds for that report;
2. checks that the worker identity is that pod's name or UID, and that the claim's `team` and `role` equal the pod's `ploeg.webgrip.dev/team` and `ploeg.webgrip.dev/role` labels;
3. attaches the bootstrap capability of that Team and Role, which only the gateway holds, its own token, and the pin headers `X-Ploeg-Gateway-Pod-Name`, `X-Ploeg-Gateway-Pod-Uid` and `X-Ploeg-Gateway-Pod-Ip`, and forwards the claim.

The gateway drops any of these headers a pod sends. Any other refusal answers `403` with `X-Ploeg-Refusal: claim_refused`.

ploegd refuses a claim for a gateway Team, before it claims anything, unless the gateway token verifies as the namespace and ServiceAccount of the Team's own binding and the pin names the claiming worker: `403` with `X-Ploeg-Refusal: claim_refused`. A worker of an older release, or one in another namespace, therefore never gets a Run of a gateway Team. For a claim that came through the gateway, ploegd mints the Run's model key, seals the grant with the forge credential it minted, the model key and the pin, stores it in `credential_gateway_grants`, and answers `"credentialGateway": true` with the Run's `controlToken` and without `forgeToken`, `forgeTokenPerRun`, `forgeTokenExpiresAt` and `transactionToken`. The `controlToken` is the only value of the Run that enters its pod. Such a claim meets the credential isolation every Role needs ([ADR-0034](../adrs/0034-the-harness-gets-placeholders-the-worker-keeps-credentials.md), amended 2026-11-18) without `forgeTokenIsolation` or `llmKeyIsolation`; its `harness` must still be a qualified one, or ploegd answers `403 credential_isolation_required`.

## A gateway Run's worker-control routes

ploegd serves `/api/v1/runs/{token}/...` for a Run with a grant, or a Run of a gateway Team, only when the request carries a gateway token that verifies for the pin's namespace and the Run's Team, pin headers equal to the stored pin, and a worker identity that is the pinned pod's name or UID. Anything else answers `403 pinned_to_another_pod`, whatever the Run's `controlToken` or transaction token says. A renewal of a gateway Run answers no `transactionToken`.

For such a Run ploegd also answers `403 credential_gateway_mode` to `POST /api/v1/runs/{token}/llm/credential`, `POST /api/v1/runs/{token}/forge-credential` and `POST /api/v1/runs/{token}/identity`: neither the pod nor its gateway fetches a credential or a Run identity token there.

## Grants

`POST /api/v1/credential-gateway/grants`, authenticated as a gateway, with `{"capability": "<controlToken>", "sourceIp": "<address the request came from>", "sourceUid": "<UID of the one running pod at that address>"}`.

| Answer | When |
| --- | --- |
| `200` and the grant, `Cache-Control: no-store` | the capability verifies, its Run is running and before its deadline, a gateway claimed it, the asking gateway's namespace is the pin's and is bound to the Run's Team, the capability's worker is the pinned pod, and the source address and pod UID are the pinned pod's |
| `401` | the gateway token does not verify |
| `403` | anything else about the capability, the Run, the namespace or the pin |
| `410` | the Run has settled or its deadline passed |

The grant carries the Run, Work Item, Team, Role, whether it writes, its branch, whether it prepares a repository, whether its harness loads repository hooks, the forge dialect and URL, owner, repository and base branch, the forge credential and its expiry, the model key and alias, the MCP access groups, the registered MCP servers the Run's Role was given with each server's credential (read from the secret store when the grant is asked for, never sealed or stored; ADR-0199), the pin and the Run's deadline. When the forge credential expires within five minutes, ploegd mints a new one before it answers (the refresh the worker used to do), revokes the old one and reseals the grant. The orphan sweep deletes the grants of every Run that no longer runs. When ploegd signs transaction tokens it adds a `transactionToken` signed for that answer, which the gateway attaches to the Run's worker-control calls. When the forge credential expires within five minutes, ploegd mints a new one before it answers (the refresh the worker used to do), revokes the old one and reseals the grant. The orphan sweep deletes the grants of every Run that no longer runs.

## Session grants

`POST /api/v1/credential-gateway/session-grants`, authenticated as a gateway, with `{"sessionToken": "<CLAUDE_CODE_SESSION_ACCESS_TOKEN>", "sourceIp": "...", "sourceUid": "...", "podName": "...", "sessionAnnotation": "<the pod's ploeg.webgrip.dev/claude-session>"}` for a claude-runner session pod (ADR-0197 section 7). ploegd verifies the session token, refuses it with `403` before it pins or records anything when the pod's session annotation names another session (so a pod holding a stolen token cannot pin a Run first) against Anthropic's JWKS as it does for a runner's hooks, checks its creator against the routine fire that started the session and the creator pin, or, for a session the person's own client recorded on the Run it carries (ADR-0112), that a person created it, and serves the grant of the session's writing Run only to the gateway bound to the Run's Team. The first answer pins the grant to the asking runner pod (namespace, name, UID and address), records a `credential_gateway.session_pinned` audit row with the person the Run acts for as `sub` and `team:<team>/role:<role>` as actor and `act.sub`, and mints the Run's forge credential, which ploegd renews like any grant's.

| Answer | When |
| --- | --- |
| `200` and the grant | the token verifies, a routine fire or the person's client recorded the session, the creator matches, the Run writes and runs, the asking gateway serves its Team, and the pod is the pinned one |
| `401` | the gateway token does not verify |
| `403` | another creator, a reading Run, another gateway, or another pod than the pinned one |
| `404` `session_unknown` | neither a routine fire nor a person's client recorded the session (yet) |
| `410` | the session's Run has settled |

The grant has no model key and adds `claudeSession`, `title` and `reference`.

## Route families

The gateway serves each family on its own listener: ploegd on `:8080`, the forge on `:8081`, the model gateway on `:8082`, registered MCP servers on `:8083` at `/mcp/<server key>`, claude-runner session pods on `:8084`, and `/healthz` on `:8090`. Run pods on people's own computers have [one listener](#run-pods-on-peoples-own-computers) for all their families, on `:8085`.

- **ploegd** passes `POST /api/v1/claim` (above). A `/api/v1/runs/{token}/...` call must present the Run's `controlToken` as `Authorization: Bearer`, come from the pinned pod with its name or UID as the worker identity, and name the capability's own Run. The gateway then replaces the capability with the grant's transaction token (or keeps the `controlToken` when ploegd signs none), adds its own token and the stored pin headers, and audits the call under the `ploegd` family. After ploegd accepts the Run's outcome, the gateway forgets the Run's grant and refuses every further forge, model and MCP request of it with `run_settled`. Everything else answers `403 forbidden_route`.
- **forge** serves git smart-HTTP and the forge API of the Run's own repository behind the fences of the worker's forge proxy, one implementation in [pkg/worker](../../pkg/worker/gatewayfence.go): repository and Role allowlist, path normalisation, the push fence to `refs/heads/<run branch>` without deletion or push options, edits and comments only on the pull request whose head is the Run branch in the Run's repository (`not_the_runs_pull_request`, or `unverified_pull_request` when the forge gives no answer), the refusal of a GitLab write whose text holds a quick action (a GitLab write is one JSON document or URL-encoded form that names its `Content-Type`), the prepare-repository fence of ADR-0194, the OpenHands hooks-file fence of ADR-0148 (when the claim named an OpenHands harness) and leak inspection. The gateway checks a push's content from the pushed pack itself: it fetches the forge's base branch into a bare repository of its own, indexes the pack with `--fix-thin`, and refuses a prepare Run's push unless it only adds the root `AGENTS.md`, and an OpenHands Run's push that touches `.openhands/hooks.json`. A Run without a base branch cannot pass those checks.
- **mcp** ties the request to its Run and pin like every family, then enforces the Run's MCP grant with `pkg/mcpgateway`: only granted servers, methods and tools; no write tool to a Run that does not write; the server's credential attached; the tool list rewritten to Ploeg's annotations; tool text in an untrusted frame; server requests, redirects, oversized answers and credential echoes refused (ADR-0199 section 4). A worker reads its server keys and skill digests from `GET /api/v1/runs/{token}/tools`; a Run outside the gateway gets skills and no MCP server.
- **session** (`:8084`, only with `PLOEG_GATEWAY_SESSION_POD_SELECTOR`) serves a claude-runner session pod's hooks. Every request presents Anthropic's session token as `Authorization: Bearer`, which git sends through `http.extraHeader`; there is no capability. The source address must be exactly one running session pod owned by a Job, and its `ploeg.webgrip.dev/claude-session` annotation, which the orchestrator's `spawn-runner` hook set, must name the grant's session. `GET /api/v1/claude-sessions/run` answers the Run's repository, branch, base branch, title, reference and forge dialect, never a credential; `POST /api/v1/claude-sessions/report` passes to ploegd unchanged once the session's grant and pin check out, is audited under the `ploegd` family with credential `session_token`, and settles the Run at the gateway when ploegd accepts it; `POST /api/v1/claude-sessions/transcript` passes to ploegd the same way with the session's steps and settles nothing; everything else is the forge family's fenced git and API of the Run's repository with the minted credential attached. A session's API writes are narrower than a worker's. On Forgejo: `POST pulls` only from the Run branch onto its base branch, and `PATCH pulls/{n}` or `POST issues/{n}/comments` on the Run's own pull request. On GitLab: `POST merge_requests` only from the Run branch onto its base branch with no `target_project_id`, and `PUT merge_requests/{n}` or `POST merge_requests/{n}/notes` on the Run's own merge request; any other write under `/api/` is refused. Every other write answers `403 not_the_runs_pull_request` before the forge. Refusals add `missing_session_token`, `session_refused` and `session_unknown` (404).
- **model** forwards inference only: `POST` to `chat/completions`, `completions`, `embeddings`, `responses`, `messages` and `messages/count_tokens`, `GET` of `models` and `model/info`, each with or without a `/v1` prefix, and LiteLLM's `/mcp` routes, with or without a closing slash. The worker's own model key proxy forwards the same list ([inferenceroute.go](../../pkg/worker/inferenceroute.go)). Any other path, LiteLLM's `/key/*`, `/user/*`, `/team/*` and `/spend/*` among them, and any path that is not already clean, answers `403 forbidden_route`. It forwards to `PLOEG_GATEWAY_MODEL_URL` with the Run's key in the header the caller used (`Authorization: Bearer`, `X-Api-Key` or LiteLLM's key header), streaming unchanged, and removes every other header a capability can be presented in.

A request presents the capability where a credential goes: a Basic password, a `token` or `Bearer` authorization, `PRIVATE-TOKEN`, `X-Api-Key` or LiteLLM's key header. The gateway removes it before forwarding. A git request without any credential gets a `401` Basic challenge; any other request without one gets `403 missing_capability`.

Before any upstream is reached, the gateway resolves the source address to exactly one running pod, fetches the grant for that pod's address and UID (cached in memory for at most 10 seconds, two minutes before the forge credential expires, or the Run's deadline, whichever is first, so a Run settled elsewhere loses its capability within 10 seconds), and checks that the pod's address, UID and name are the pin's. A new pod that reuses a settled pod's address has another UID and is refused. A pod that Kubernetes evicts, preempts or drains runs until its grace period ends. In that time it still reaches the forge and its worker-control routes, so its worker delivers what it has and reports the Run as `failed` with `infra_node`; the model and MCP families refuse it. Refusals carry `X-Ploeg-Refusal`:

| Reason | Status |
| --- | --- |
| `capability_refused` | 403 |
| `run_settled` | 403 |
| `pinned_to_another_pod` | 403 |
| `rate_limited` | 429 |
| `ticket_refused` | 403, on the computer listener only |
| `credential_gateway_unavailable` | 503: ploegd or the Kubernetes API cannot be reached or answers an error. Nothing is forwarded. A worker keeps its Run and asks again; a `403` on a renewal makes it stop. |
| a forge fence's reason (`outside_repository`, `push_to_other_branch`, …) | 403, or 200 for a push whose client asked for `report-status` and `side-band-64k`: git shows nothing of an HTTP error's body, so the refusal is git's own report with every ref `ng` |

An upstream's own answer, `429` included, passes through unchanged.

A gateway that is told to stop takes no new requests and finishes the ones it carries for up to 15 minutes, because a model may take ten minutes over one answer ([main.go](../../cmd/ploeg-credential-gateway/main.go)). The chart gives its pod that time. An upgrade or a new bootstrap Secret therefore does not cut off an answer: the other replica takes the Run's next request.

## Run pods on people's own computers

With `PLOEG_GATEWAY_COMPUTER_ADDR` the gateway also serves the Run pods that people run on their own computers ([ADR-0232](../adrs/0232-a-run-on-a-persons-own-computer-is-the-clusters-run-pod-behind-the-credential-gateway.md)). One relay carries all families, so each sits under its own name in the path: `/ploegd/...`, `/forge/...`, `/model/...` and `/mcp/...`. What follows the name is the request a pod of the cluster would have sent.

Every request carries the session's ticket in `X-Ploeg-Computer-Ticket`: 64 hexadecimal characters. It takes the place of the source address. The gateway removes it and asks ploegd which session it opens:

`POST /api/v1/credential-gateway/computers` with `{"ticket": "..."}` answers `{"sessionId", "team", "role"}`, or `403` when the ticket opens no Run of this gateway's Teams: it never existed, a newer start replaced it, nobody claimed with it within its hour, or its Run ended more than five minutes ago. The gateway keeps an answer for at most 10 seconds.

The session is then the pod: its pin has the name and address `own-computer/<session id>` and the session's id as UID, which no pod of a cluster can have. The claim gets the one Run the session was started for and no other. The capability, pin, grant, fences, limits and audit are the ones above, and a capability from such a pod is refused on the cluster's listeners.

A ticket the gateway has not seen shares one limit with all others like it (`rate_limited`), so guessing reaches ploegd at most at that rate and leaves live sessions alone. A refused ticket answers `403 ticket_refused`.

## Pluggable upstreams

A route family is an `Upstream` (`Family`, `Credential`, `Serve`) that `Gateway.Register` adds. The gateway has tied the request to its Run, checked the pin and applied the Run's limits before `Serve` runs; `Serve` attaches the credential and must never forward the capability. Section 7 of ADR-0197 needs no `anthropic` family: a routine session reaches Anthropic with Anthropic's own session token, and only its forge traffic passes the gateway.

## The Run pod the chart renders

With `executor.credentialGateway.enabled` the chart refuses to render a Run pod that could hold a usable secret; the per-Run capability is the only value in it. Besides a `secretKeyRef`, an `envFrom` Secret, a Secret or projected volume and a ServiceAccount token, it refuses DinD (`harness.dind: true`, whatever `acknowledgePrivilegedDind` says), any privileged container, `hostNetwork`, `hostPID` and `hostIPC`, `DOCKER_HOST`, `DOCKER_CERT_PATH` and `DOCKER_TLS_VERIFY`, a mount at `/certs` and a `docker-` volume: a Docker daemon's client certificates are root on the node. Volumes are an allowlist: a Run pod mounts only `emptyDir` and `image` (toolchain) volumes, so `hostPath`, `csi`, `persistentVolumeClaim` and every other type are refused. The Run pod's NetworkPolicy admits DNS and the gateway's four ports and nothing else: a harness's `telemetry.endpoint` and `networkPolicy.worker.extraEgress` are not added to it, so a harness's telemetry does not leave a gateway-mode Run pod, and `executor.sandbox.networkPolicy`, whose rules agent-sandbox would add, is refused. The check reads the rendered pod, and [check-credential-gateway.py](../../scripts/check-credential-gateway.py) checks the same properties of the CI render.

## Limits and audit

`PLOEG_GATEWAY_LIMITS` sets, per route family, a token bucket of requests per second with a burst and of request bytes per second, per Run (per source pod for ploegd), and `maxUpstreamConnections` for the namespace.

The gateway logs one record for every request it ties to a Run: Run, Work Item, Team, credential kind and identity (the model key alias, never a value), family, method, path with the capability redacted, status, the declared request bytes, duration and refusal reason. Every ten seconds it sends `POST /api/v1/credential-gateway/audit` the per-Run totals by family and credential and every refusal. ploegd adds the totals to `credential_gateway_use`, writes each refusal as a `credential_gateway.refused` audit row and each MCP call the mcp family answered (server, method, tool, access, `allowed` or the refusal reason, status, bytes and duration) as an `mcp.call` audit row under the Run's Work Item, only for Runs of the asking gateway's own Teams, read from the Run, so the audit of a Run whose grant the sweep already dropped is still kept. A batch ploegd does not accept stays for the next flush.
