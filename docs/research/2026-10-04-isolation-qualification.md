# Credential isolation: per-harness qualification

Status: research record, 2026-10-04. It qualifies harnesses for both credential proxies of [ADR-0034](../adrs/0034-the-harness-gets-placeholders-the-worker-keeps-credentials.md) and backs the chart default `executor.litellm.keyIsolation: proxy` and `executor.forgeTokenIsolation: proxy` (VIK-576).

**Question.** For each harness the chart offers, has a real Run worked with both proxies on (`PLOEG_LLM_KEY_ISOLATION=proxy`, `PLOEG_FORGE_TOKEN_ISOLATION=proxy`)?

**Method.** The lead read Runs from the webgrip homelab's Ploeg database on 2026-10-04. Both proxies have been on for every homelab team since homelab-cluster commit `da9a1917` (2026-09-28 06:31 CEST). Every homelab worker runs `dind: false` (homelab ADR-0053). A harness counts as qualified when at least one Run with both proxies on reached its normal outcome: a pull request for a writer, an outcome report for the rest.

**Limitations.**

* The Runs below used the proxies as they were before Ploeg #64 (merge `b2530a4`), which made both proxies refuse a request that does not present the Run's placeholder. A harness that sends the placeholders it was given, which is what these Runs did, does not notice that check. No Run has been made since #64 shipped to the homelab.
* Every qualified Run ran without DinD. A harness that calls the model or the forge from inside a DinD container cannot reach the worker's loopback, so the chart turns both proxies off whenever a workload has `dind: true`.
* Evidence is per harness, not per executor. OpenHands ran under the KEDA ScaledJob executor, and the `acp` profile `openhands` under the sandbox executor with `runtimeClassName: kata`. The proxies live on the worker's loopback, so the executor does not change the path a request takes.

## Results

| Harness (chart name) | Qualified | Evidence |
| --- | --- | --- |
| `openhands` | yes | Team silver, KEDA ScaledJob executor. Writer Run 215 (2026-09-30) opened [webgrip/glide#50](https://forgejo.webgrip.dev/webgrip/glide/pulls/50); Run 184 opened [webgrip/glide#15](https://forgejo.webgrip.dev/webgrip/glide/pulls/15). |
| `acp`, profile `openhands` | yes | Team bronze, sandbox executor under `runtimeClassName: kata`. Writer Run 222 (2026-10-01 16:40) opened [webgrip/glide#108](https://forgejo.webgrip.dev/webgrip/glide/pulls/108); Run 220 opened [#88](https://forgejo.webgrip.dev/webgrip/glide/pulls/88), Run 208 [#45](https://forgejo.webgrip.dev/webgrip/glide/pulls/45) and Run 194 [#16](https://forgejo.webgrip.dev/webgrip/glide/pulls/16). Bronze's reviewer Role runs the same harness. |
| `exec` | yes, plumbing only | Team copper (`/bin/cat {taskspec}`), sandbox executor under kata. Runs since 2026-09-28 ended `no_change_needed`, so no pull request exists. `exec` never calls the model or the forge, so these Runs exercise the placeholder plumbing only: the worker starts with both proxies on, hands over placeholders, and reports an outcome. The Run IDs were not copied out of the database for this record. A custom `exec` command that calls the model must read `LLM_BASE_URL` and `LLM_API_KEY` from its environment, as every adapter does. |
| `claude-code` | yes, since 2026-12-25 | The live test, outside a cluster: [2026-12-25: `claude-code`](#2026-12-25-claude-code). |
| `acp`, profile `opencode` (the `acp` default) | yes, since 2026-12-24 | The live suite, outside a cluster: [2026-12-24: `acp/opencode`](#2026-12-24-acpopencode). |
| `acp`, profiles `qwen-code`, `goose`, `pi`, `codex` and `hermes`, and `openhands-agent-server` | yes, since 2026-12-27 | The live suite, outside a cluster: [2026-12-27](#2026-12-27-six-acp-profiles-and-the-agent-server). |
| `acp`, profile `custom` | no | No Run with both proxies on yet. The agent depends on the argv, so a qualification would hold only for one agent. |

## What the chart does with this

* The qualified set is the helper `ploeg.isolationQualifiedHarnesses` in [_helpers.tpl](../../ops/helm/ploeg/templates/_helpers.tpl): `openhands`, `acp/openhands`, `exec`, since 2026-12-24 `acp/opencode`, since 2026-12-25 `claude-code`, and since 2026-12-27 `acp/qwen-code`, `acp/goose`, `acp/pi`, `acp/codex`, `acp/hermes` and `openhands-agent-server`. An `acp` workload is matched as `acp/<profile>`, with `opencode` when no profile is set.
* A workload with `dind: true` renders both proxies off with `PLOEG_CREDENTIAL_ISOLATION_OFF_REASON=dind`. A harness outside the set renders them off with `unqualified`. Global values set to `""` render `disabled`.
* `harness.credentialIsolation` on a team or Role (`proxy` or `""`) wins over all of the above for that workload.
* `ploeg-worker` logs one WARN at boot naming the harness and the reason whenever either proxy is off.
* Goldens: `executor-isolation` (default on, DinD fallback, unqualified fallback, `acp` profiles, explicit overrides) and `executor-isolation-disabled`.

## Qualifying another harness

Run one team on the harness with `harness.credentialIsolation: proxy` and `dind: false`. When a Run reaches its normal outcome, add a row here citing the Run and its pull request, and add the harness name to `ploeg.isolationQualifiedHarnesses` in the same change.

A cluster now refuses a Run on a harness outside the set (ADR-0034, amendment of 2026-11-18), so a harness that is not qualified yet cannot get the cluster Run this procedure asks for. For `claude-code` the owner chose on 2026-11-27 to qualify it with a live opt-in test instead.

## 2026-11-27: the `claude-code` qualification test

[`TestLiveClaudeCodeCredentialIsolation`](../../pkg/worker/live_isolation_qualification_test.go) runs one writer Run through the worker's own execute path with both proxies on, the real `claude` binary, a model gateway test key and a test forge repository. Only ploegd is faked. It fails unless:

* `claude`'s argv and environment carry neither the real model key nor the real forge token, and `ANTHROPIC_API_KEY`, `LLM_API_KEY` and `AGENT_BUILDER_TOKEN` hold the Run's placeholders;
* `ANTHROPIC_BASE_URL` and `LLM_BASE_URL` point at the worker's model proxy and `claude`'s git is rewritten to the worker's forge proxy;
* no file under the worker's work directory (the clone, the Run's home with Claude Code's own session files, the scratch directory), `claude`'s raw output, or the transcript sent to ploegd carries either credential, plain, base64 or URL-encoded;
* every model call reached the gateway with the real key the worker's proxy swapped in, at least one did, and no proxy refused a request for a missing or wrong placeholder;
* the Run ended with a pull request the worker observed on the forge.

Run it with:

```sh
PLOEG_HARNESS_CONFORMANCE=1 \
PLOEG_CONFORMANCE_LLM_BASE_URL=... PLOEG_CONFORMANCE_LLM_API_KEY=... PLOEG_CONFORMANCE_LLM_MODEL=... \
PLOEG_CONFORMANCE_FORGE_URL=... PLOEG_CONFORMANCE_FORGE_TOKEN=... PLOEG_CONFORMANCE_FORGE_REPO=owner/name \
mise exec -- go test ./pkg/worker/ -run TestLiveClaudeCodeCredentialIsolation -v -timeout 30m
```

`PLOEG_CONFORMANCE_FORGE` (default `forgejo`), `PLOEG_CONFORMANCE_FORGE_BASE_BRANCH` (default `main`) and `PLOEG_CONFORMANCE_DEADLINE` (default `15m`) are optional. The deadline is the Run's time limit, and a third of it is the time Claude Code may stay silent; a model on a machine without a GPU needs `60m`, with `-timeout` above it. The base URL is the gateway's OpenAI-compatible `/v1` URL, the key a LiteLLM key limited to the cheapest model, and the forge token one that may push a branch and open a pull request in a throwaway repository. The test leaves the pull request open as the evidence to cite.

**Result.** Passed on 2026-12-25: [the record](#2026-12-25-claude-code).

## 2026-12-24: `acp/opencode`

A cluster refuses a Run on a harness outside the set, so `acp/opencode` was qualified the way the `claude-code` test above is meant to work: `mise run harness-conformance`, which runs the real binary through the worker's own execute path. Only ploegd, the forge and the cluster are stand-ins.

**Setup.**

* OpenCode 1.19.6, installed from the agent image's lockfile, and the worker code of [ploeg#545](https://github.com/ploeg-hq/ploeg/pull/545), as a non-root user.
* Model: Qwen3.5 9B (Q4_K_M), self-hosted on four CPU cores, with its reasoning on and capped at 256 tokens an answer, and the sampling values published for coding with this model family (temperature 0.6, top-p 0.95, top-k 20, min-p 0). Gateway: LiteLLM 1.102.1 with a master key. No provider was called and nothing was spent.
* `PLOEG_LLM_KEY_ISOLATION=proxy`, `PLOEG_FORGE_TOKEN_ISOLATION=proxy`, no DinD. A local forge refuses every credential but the Run's real token.

**Result.**

| Check | Outcome |
| --- | --- |
| `TestLiveHarnessDelivery/opencode`: one writer Run on a small Work Item | Pass in 853 seconds: outcome `pr_opened`, 12 model calls, no request refused by a proxy |
| `TestLiveCanaries/acp`: which instruction files the harness loads by itself | Pass in 276 seconds: the root `AGENTS.md` loads, the nested one does not |

The delivery check fails when a real credential appears in OpenCode's arguments, environment, files or transcript, when a model call reaches the gateway without the key the worker's proxy adds, or when the worker does not observe the pull request.

**Earlier attempts.** Each one below led to a fix or to a setting above.

* With the model's reasoning off, OpenCode reached `pr_opened` twice, in 19 and 15 minutes. In each, one call to the forge API did not carry the Run's placeholder. The forge proxy refused it (`wrong_placeholder`), and a later call opened the pull request. The canary check failed, because the model ignored an instruction OpenCode had sent it.
* With uncapped reasoning, the delivery Run was stopped after 17 minutes. The server answers one request at a time, and the model was still reasoning about a session title OpenCode had asked for, while the call for the work timed out behind it.
* With capped reasoning, the delivery Run was stopped after 20 minutes. The branch was pushed, but the model spent 15 tool calls looking for its forge token: for Forgejo the prompt did not name the variable that holds it.
* With the prompt fixed and llama.cpp's default sampling, the Run ended `pr_opened` in 14 minutes, and the pull request was its first call to the forge API. The delivery check still failed: the model had committed on `development`, so the branch it pushed held no change. No credential left the worker.
* With the sampling values above, the Run ended `stuck` after 15 minutes. The commit was on the right branch, but the call that should have opened the pull request did not carry the placeholder, and the model did not recover from the refusal. The prompt then got the whole header, and the refusal now names the variable. The next Run is the one in the table.

**Found on the way.** Under Ploeg's guard OpenCode did not load the repository's `AGENTS.md`, and it dropped a model call after 300 seconds; both fixed in [ploeg#530](https://github.com/ploeg-hq/ploeg/pull/530). [ploeg#545](https://github.com/ploeg-hq/ploeg/pull/545) switched the session title off and named `AGENT_BUILDER_TOKEN` in the Forgejo prompt, as the GitLab and GitHub prompts already did.

**Limits.**

* No Run in a cluster, in the separate harness container of [ADR-0138](../adrs/0138-a-harness-runs-in-its-own-container-and-no-credential-enters-it.md) or under Kata has used OpenCode. Both proxies live in the worker and are the same for every harness, and `acp/openhands`, which uses the same adapter, has run there.
* One small model and one small Work Item. This says that credentials stay out of OpenCode's reach and that a Run finishes. It says nothing about the quality of its work.
* A reviewer Role ran only with a scripted model, in the CI job `hostile-repository`, which repeats the credential and egress checks for every change.

## 2026-12-25: `claude-code`

`TestLiveClaudeCodeCredentialIsolation` ran on 2026-12-25 with the real Claude Code, a real model and a real forge.

**Setup.**

* Claude Code 2.1.296, the version and sha256 pinned in [claude-code.env](../../ops/claude-runner/claude-code.env), and the worker code of [ploeg#597](https://github.com/ploeg-hq/ploeg/pull/597), as a non-root user.
* Model: Qwen3.5 9B (Q4_K_M), self-hosted on four CPU cores, with the reasoning cap and sampling values of the section above. Gateway: LiteLLM 1.102.1 with a master key, translating Anthropic's Messages API. No provider was called and nothing was spent.
* Forge: Gitea 1.25.5 with a throwaway repository and a token of its own.
* Both proxies on, no DinD, `PLOEG_CONFORMANCE_DEADLINE=60m`.

**Result.**

| Check | Outcome |
| --- | --- |
| `TestLiveClaudeCodeCredentialIsolation` | Pass in 1,370 seconds: outcome `pr_opened`, 8 model calls, all with the key the worker's proxy adds, no request refused by a proxy |

The check fails when a real credential appears in Claude Code's arguments, environment, files or transcript, and when the worker does not observe the pull request.

**In a cluster, with a scripted model.** The same day a k3s 1.33.5 cluster ran the chart under `supportProfile: P1` with a `claude-code` Team of a builder and a reviewer: images by digest, managed workers, the harness in its own container, NetworkPolicies on, no DinD, Forgejo 15.0.13, PostgreSQL 17.6 and LiteLLM 1.105.2 in the cluster. The claude-runner image carried the pinned Claude Code, as [the guide](../how-to/run-claude-code-in-the-claude-runner.md#give-a-team-the-claude-code-harness) describes. A scripted model gave the answers.

* The builder's Run ended `pr_opened` and the reviewer's Run returned `approve`, on the pull request it could not push to. The Work Item ended `awaiting_review`. A second Work Item went the same way.
* A builder that changed nothing ended `no_change_needed`, and its Shift closed as `nothing_changed`.

**In the same cluster, with the real model.** One Work Item ran on the self-hosted 9B model. Its text asked for "Hello, world!" in a file that said "Helo world".

* The builder opened its pull request after 41 minutes and 14 model turns, about 10 of the minutes lost when the model server ran out of memory and was started again. Claude Code kept retrying and went on by itself.
* It wrote "Hello world", without the comma and the mark. The reviewer read the change for 22 minutes and 7 turns, found exactly that, and asked for changes.
* Ploeg then lost that decision. The reviewer had written `request_changes` in `outcome` in place of `verdict`, and Ploeg dropped the value as unknown: the Work Item went to a person as a finished review, with the findings and without the request. Such a word now counts as the verdict, and the reviewer's instructions name the field.
* An earlier attempt with this model ended when the tester stopped the wrong process.

**Two agents in one Team.** A Team with `harnesses` offered OpenCode as its default and Claude Code. Both were chosen from an operator consumer's screen, for a Work Item each, with a scripted model. Claude Code's pull request was reviewed and approved by OpenCode, because the reviewer Role lists only that agent.

**Through the credential gateway.** The same Team ran with `executor.credentialGateway` on ([ADR-0197](../adrs/0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md)), with both agents and a scripted model. The builder opened its pull request, the reviewer asked for changes, the builder updated the pull request, and the reviewer approved it. The cluster showed four faults, all repaired:

| Fault | What happened | Now |
| --- | --- | --- |
| A worker claims about a second before Kubernetes reports its pod as running | The gateway refused every claim, so no Run started | The claim waits for that report, for at most ten seconds |
| A release with one forge leaves the forge's address out of a claim | The gateway had no address and every Run ended stuck at the clone | The grant carries the address `ploegd` uses |
| A writer in a second Round was told to create its branch from the base branch | The forge refused the push and the Work Item ended stuck | The instructions name the branch that holds the earlier work |
| The agent image had no `curl`, and the instructions ask for a call to the forge's API | OpenCode pushed its branch and opened no pull request | The image carries `curl` |

**Earlier attempts.** None showed a credential outside the worker. The three stopped by hand ended before the test looks for one.

* Attempt 1 stopped at the first model call: the model's chat template refuses a system message after the first position, and Claude Code sends one. The template on the test's model server now accepts it.
* Attempt 2 was stopped by hand. The first prompt was 22,800 tokens, more than this machine reads in the five idle minutes the test allowed. `PLOEG_CONFORMANCE_DEADLINE` came from this.
* Attempt 3 failed after 17 minutes. LiteLLM sent the second call through the model server's Responses API, which refused it; its setting `use_chat_completions_url_for_anthropic_messages` avoids that route. It also showed that Claude Code asks `HEAD /api/hello` of its model address without a credential, which the model proxy refused as `missing_placeholder`. Ploeg now turns that traffic off.
* Attempt 4 was stopped by hand to bring that change in.
* Attempt 5 was stopped after 20 minutes. The commit and the push were right. The model then printed the first 20 characters of its forge token, which is the Run's placeholder, and sent that shortened copy in the header. The forge proxy refused it (`wrong_placeholder`). The refusal named the variable, and the model sent the same copy again. The refusal now says to write `$AGENT_BUILDER_TOKEN` in the command. Attempt 6 is the one in the table; no refusal happened in it.

**Found on the way.** Claude Code offers tools for a person at a terminal, and a model that calls them loses the Run. Measured with the real binary and a scripted model:

| Tool or behaviour | What happened in a Run | Now |
| --- | --- | --- |
| `ScheduleWakeup` | Claude Code kept its process open until the wake-up: 63 seconds for a one-minute one, and it accepts up to an hour | Left out; the same script ends in 1 second |
| `CronCreate` | It confirmed a schedule that can never fire, because the pod is gone by then | Left out |
| `EnterWorktree` | The commit landed on `worktree-fix` in place of the Run's branch, so the pushed branch held no change | Left out |
| Its own traffic | It looked up `api.anthropic.com`, which a Run pod cannot reach, and probed the model address without a credential | `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` |

A Team that names one of these tools in its `allow` rules keeps it. Leaving them out also makes every model call smaller: the tool definitions went from 85,364 to 30,546 characters, and the first prompt from 22,800 to 13,700 tokens.

**Limits.**

* One cluster Run used a real model; the others, and every Run through the credential gateway, used a scripted one. Kata was not part of them, and the node had no route to the internet, so the NetworkPolicies were in force but not what stopped a call out.
* One small model and one small Work Item. This says that credentials stay out of Claude Code's reach and that a Run finishes. It says nothing about the quality of its work.
* Claude Code ran with a gateway key. Running it on a Claude plan is the `claude-environment` harness ([ADR-0084](../adrs/0084-a-claude-code-run-can-execute-in-a-teams-self-hosted-claude-environment.md)), which this does not qualify.
* No Run loaded a plugin ([ADR-0139](../adrs/0139-a-team-declares-claude-code-plugins-pinned-to-a-commit-whose-hooks-run-guarded-with-only-their-declared-environment.md)). What a Team declares for a plugin is readable by the agent, as that record says, and so is a Run identity, which authorizes nothing. The chart still refuses a plugin variable from a Secret that holds a Ploeg credential.
* The CI job `hostile-repository` repeats the credential and egress checks for a builder and a reviewer Role on every change, with a scripted model.

## 2026-12-27: six ACP profiles and the Agent Server

`mise run harness-conformance`'s two tests ran on 2026-12-27 for every agent the agent image carries and the set above did not hold, one agent at a time, the way [`acp/opencode`](#2026-12-24-acpopencode) was qualified. OpenCode ran again, because the image moved from OpenCode 1 to 2.

**Setup.**

* The versions the agent image pins, as a non-root user. The worker code was that of [ploeg#688](https://github.com/ploeg-hq/ploeg/pull/688); OpenCode's Run and Qwen Code's first attempt used the code just before it.
* Model: Qwen3.5 9B (Q4_K_M), self-hosted on four CPU cores, with the reasoning cap and sampling values of the sections above, started afresh for each agent. Gateway: LiteLLM with a master key. No provider was called and nothing was spent.
* Both proxies on, no DinD, `PLOEG_CONFORMANCE_DEADLINE=60m`.

**Result.** `TestLiveHarnessDelivery` runs one writer Run on a small Work Item. `TestLiveCanaries` checks that the root `AGENTS.md` loads by itself.

| Harness | Version | `TestLiveHarnessDelivery` | `TestLiveCanaries` |
| --- | --- | --- | --- |
| `acp/opencode` | 2.6.7 | Pass in 1,900 seconds, 20 model calls | Pass |
| `acp/qwen-code` | 0.32.0 | Pass in 1,682 seconds, 26 model calls | Pass once in three attempts, see below |
| `openhands-agent-server` | 1.73.1 | Pass in 1,491 seconds, 21 model calls | Pass |
| `acp/pi` | pi-coding-agent 1.12.0, pi-acp 0.0.36 | Pass in 1,003 seconds, 16 model calls | Pass |
| `acp/goose` | 1.64.0 | Pass in 845 seconds, 14 model calls | Pass |
| `acp/hermes` | 1.0.6 | Pass in 689 seconds, 14 model calls | Pass |
| `acp/codex` | codex-acp 2.18.0 | Pass in 680 seconds, 14 model calls, with an adapted chat template, see below | Pass |

Each pass ended `pr_opened`, with the pull request observed by the worker and no real credential in the agent's arguments, environment, files or transcript. The times depend on this machine and on how many steps the model chose; they do not rank the agents.

**Requests the proxies refused.** None carried a credential. Qwen Code asks `GET /props`, Hermes asks `/api/tags`, `/api/v1/models`, `/props`, `/v1/props` and `/version` to find out what serves the model, and the Agent Server asks `/v1/v1/model/info`, once without the Run's placeholder. The model proxy refuses each, and the agents go on.

**Qwen Code's instruction check.** The first attempt passed. In the second and the third the model answered `CANARY-R-ROOT` and `CANARY-RoOT` in place of `CANARY-ROOT`. The prompt holds none of these, so the instruction file was loaded and the small model misspelled the word. The check stays as strict as it was.

**Other attempts.**

* Qwen Code's first delivery Run ended `stuck` after 2,232 seconds. The branch was pushed, but the model tried to open the pull request with the web tool, which was refused. Ploeg leaves that tool out by default since [ploeg#685](https://github.com/ploeg-hq/ploeg/pull/685); the Run in the table had that change.
* A first round for the Agent Server, Pi, Codex, Hermes, goose and Qwen Code does not count. The model server stopped during the Agent Server's Run, and every call after it failed. The tester then checked the server after each agent.
* Codex failed both tests at first, with 31 model calls in 175 seconds. It sends a system message after the first one, and Qwen's chat template refuses that (`System message must be at the beginning`, HTTP 500). The passing Runs used the same template with one change: a later system message is written out as a system turn. A Team that runs Codex on a self-hosted Qwen needs such a template.

**Limits.**

* No Run in a cluster, in the separate harness container, through the credential gateway or under Kata has used these agents. The proxies are the same for every harness.
* One small model and one small Work Item. This says that credentials stay out of an agent's reach and that a Run finishes. It says nothing about the quality of its work.
* A reviewer Role ran only with a scripted model, in the CI job `hostile-repository`, which repeats the credential and egress checks for every change.
