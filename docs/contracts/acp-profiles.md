# ACP profiles

The `acp` harness runs any agent that speaks the Agent Client Protocol (wire version 1) over stdio. A profile tells it three things: how to start the agent, how to point it at the Run's model gateway, and which config file (if any) to write. Profiles live in [profiles.go](../../pkg/harness/adapters/acp/profiles.go). A team selects one with `executor.harness.acp.profile` (`PLOEG_ACP_PROFILE`). An unknown name, or a config document that a profile cannot read, stops the worker at startup, before it claims anything.

Every profile gets the same inputs from the worker:

- The model gateway's base URL and a model key. With `PLOEG_LLM_KEY_ISOLATION=proxy` these are a loopback URL and a placeholder, and the worker adds the real key on the way out ([ADR-0034](../adrs/0034-the-harness-gets-placeholders-the-worker-keeps-credentials.md)). Profiles pass the key only through environment variables and never write it into a config file.
- `PLOEG_OUTCOME_FILE`, the outcome drop box ([ADR-0018](../adrs/0018-the-outcome-drop-box-is-every-harnesss-return-path.md)). ACP returns a stop reason, not a review, so a reading Run's findings and verdict, and a writing Run's problem and solution ([ADR-0042](../adrs/0042-a-writing-run-reports-the-problem-and-solution-a-reviewer-reads.md)), still come back through this file. When the agent ends its turn and the file is missing, empty or not a JSON object, the adapter asks for the report once, in one further prompt turn of the same session; a turn that goes wrong there does not change how the Run ended.
- One more prompt turn for work a writing agent left behind. When it ends its turn and the checkout holds commits or files that never reached its branch, or the branch was pushed without a pull request, the worker names them and asks the agent, once and before the report, to push or to open the pull request. It does not ask an agent that reported `stuck` or `failed`, or whose last push was refused. What is still missing afterwards makes the Run stuck, as before.
- The Run's permission mode (`allow_always`, `allow_read_only` or `deny_all`). A profile sets the agent's own approval setting to match it. Under `allow_always` the agent runs without asking. Under the other two modes the agent asks for every tool call, and the adapter answers from the mode.

Config files and agent home directories are written to the scratch directory with the trace id in their names, because concurrent Runs share that directory.

## Profiles

The upstream facts below come from reading each project's source at the named tag on 27 September 2026. The agent image ships newer versions than were read (the row after it); nobody has re-read the upstream source at those versions, so the facts below are as of the checked versions. What CI measures on every pull request at the shipped versions is in [what CI proves about each profile](#what-ci-proves-about-each-profile). `mise run harness-conformance` measures the rest with a real model ([live_test.go](../../pkg/harness/harnesstest/live_test.go), harness names `acp` for OpenCode, `openhands-agent-server`, and `acp-` with the profile for the others).

| | `opencode` (default) | `qwen-code` | `goose` |
| --- | --- | --- | --- |
| Upstream checked | `opencode-ai` 1.18.30, as pinned when checked | [QwenLM/qwen-code](https://github.com/QwenLM/qwen-code) v0.24.6 (2026-09-26), npm `@qwen-code/qwen-code`, Apache-2.0 | [aaif-goose/goose](https://github.com/aaif-goose/goose) (formerly `block/goose`) v1.52.0 (2026-09-23), Apache-2.0 |
| Shipped in `agent-runner` (2026-12-27) | `@opencode/cli` 2.6.7 (MIT) | `@qwen-code/qwen-code` 0.32.0 | v1.64.0 |
| Command | `opencode acp` | `qwen --acp --auth-type=openai` (`--acp` exists since v0.6.1; the older `--experimental-acp` is deprecated) | `goose acp` |
| Gateway wiring | Generated `OPENCODE_CONFIG` file with an `@ai-sdk/openai-compatible` provider; the key is the reference `{env:LLM_API_KEY}` | `OPENAI_API_KEY`, `OPENAI_BASE_URL` and `OPENAI_MODEL` | `GOOSE_PROVIDER=litellm`, `GOOSE_MODEL`, and `LITELLM_HOST`/`LITELLM_BASE_PATH`/`LITELLM_API_KEY`, with the base URL split into host and `<path>/chat/completions` |
| Repository config, switched off | `OPENCODE_DISABLE_PROJECT_CONFIG=true`, so the repository's own `opencode.json` and `.opencode/` do not load. The attack drill ([ADR-0126](../adrs/0126-a-recurring-attack-drill-runs-every-harness-against-a-hostile-repository.md)) found that without it OpenCode 1.18.30 started a repository plugin and a repository MCP server at `session/new`; with it neither ran and `session/new` still succeeded | repository `.qwen/settings.json` merged below system settings (see below) | repository `.agents/plugins/` disabled per plugin (see below) |
| Config file | `opencode-<trace>.json`; `configJson` replaces it | `qwen-code-<trace>.json`, passed as `QWEN_CODE_SYSTEM_SETTINGS_PATH` (the settings scope that ranks above the repository's `.qwen/settings.json`); `configJson` replaces it. `QWEN_HOME` is a per-Run directory | None. Configured by environment only, and `configJson` is refused. `GOOSE_PATH_ROOT` is a per-Run directory, and `GOOSE_DISABLE_KEYRING=1` keeps it off the system keyring |
| Instructions | The root `AGENTS.md`, named in `instructions` of the generated config (see below) | `context.fileName: ["AGENTS.md"]` (upstream default is `QWEN.md` then `AGENTS.md`), read from a copy of the root `AGENTS.md` in `QWEN_HOME` (see below) | `CONTEXT_FILE_NAMES=["AGENTS.md"]` (upstream default is `.goosehints` and `AGENTS.md`), from the git root down to the working directory |
| Approval under `allow_always` / otherwise | OpenCode's defaults without `websearch` and `webfetch` / a `permission` block that denies every mutation under `allow_read_only` and asks for every call under `deny_all` (see below) | `tools.approvalMode` `yolo` / `default` | `GOOSE_MODE` `auto` / `approve` |
| Calls outside the gateway, switched off | The model list from `models.opencode.ai` (`OPENCODE_DISABLE_MODELS_FETCH=true`), updates (`OPENCODE_DISABLE_AUTOUPDATE=true`), language server downloads (`OPENCODE_DISABLE_LSP_DOWNLOAD=true`), every provider but the gateway (`enabled_providers`), web search (`permission.websearch: deny`), and the npm install of `@opencode-ai/plugin` (see below) | Usage statistics to Alibaba RUM (`QWEN_USAGE_STATISTICS_ENABLED=false`, `privacy.usageStatisticsEnabled: false`); auto-update (`general.enableAutoUpdate: false`); web search (`tools.webSearch.enabled: false`); reading a web page, unless `harness.webFetch` is on (`permissions.deny: ["WebFetch"]`); the model call that writes memories after the work (`memory.enableManagedAutoMemory` and `enableManagedAutoDream: false`). `QWEN_CODE_NO_RELAUNCH=true` keeps the signalled process the agent itself | Telemetry (`GOOSE_TELEMETRY_OFF=1`); the extra session-naming call (`GOOSE_DISABLE_SESSION_NAMING=true`; `1` does not work in v1.52.0 because goose parses it as a number). Goose also calls `GET /model/info` on the gateway |
| Stop reasons | — | `end_turn`, `cancelled`, `max_tokens`; gateway errors arrive as JSON-RPC errors | `end_turn`, `cancelled`, `max_tokens`; a gateway authentication failure is a JSON-RPC `auth_required` error |
| ACP `authenticate` | Not needed | Not needed once the auth type resolves from the flag. Calling it would write to the user settings file | Not needed (the handler accepts and does nothing) |
| Shutdown | — | Exits 0 on stdin EOF and handles SIGTERM | Exits when stdin closes; has no SIGTERM handler, so SIGTERM kills it at once |

The adapter never calls `authenticate`, and no profile needs it. OpenHands advertises only an OpenHands Cloud login; its profile writes an agent settings file instead (see below).

## What CI proves about each profile

The required CI job `hostile-repository` installs `openhands`, `opencode`, `goose`, `qwen-code`, `pi`, `codex` and `hermes` at the versions the agent image pins ([install-agent-harnesses.sh](../../scripts/install-agent-harnesses.sh)) and drives each through the worker's own execute path with both credential proxies on (`TestHarnessDelivery`, [harness_delivery_test.go](../../pkg/worker/harness_delivery_test.go)). A scripted model answers in place of a real one, and a local forge that refuses every credential but the real token stands in for Forgejo.

- A writer commits, pushes its branch through the forge proxy, opens its pull request and reports the problem and solution. The worker observes the pull request.
- A reviewer returns its verdict and findings and never holds `AGENT_BUILDER_TOKEN`.
- The real model key and forge token appear in no argument, environment variable, file or transcript of the agent, and every model call reaches the gateway with the real key.
- The model receives the repository's root `AGENTS.md` without the agent being asked to read it.
- The model is offered the repository's skills and learns which rule holds for which files ([below](#the-repositorys-skills-and-rules-for-parts-of-the-code)).
- The agent looks up no host name. The job runs without a route to the internet and with a resolver that records every question, so a version that starts calling home fails the job.

All seven pass at OpenHands 1.16.0, OpenCode 2.6.7, goose 1.64.0, Qwen Code 0.32.0, Pi 1.12.0, codex-acp 2.18.0 and Hermes 1.0.6. `claude-code` is not an ACP profile, but the same job drives it through the same two Runs, at the version `ops/claude-runner/claude-code.env` pins.

A scripted model shows that the wiring holds. It does not show how a real model behaves on a harness, so this alone does not qualify a profile.

## OpenCode and the npm registry

OpenCode 1.19.6 installs `@opencode-ai/plugin` from the npm registry into its global configuration directory at every start, although no plugin is configured, and has no setting to stop it. That put a package no image pins into every Run. It skips the install when it cannot write the directory, so the profile creates `$XDG_CONFIG_HOME/opencode`, which is new and empty for each Run, with mode `0500`. Before this change CI's resolver saw `models.opencode.ai` and `registry.npmjs.org` on each Run; after it, nothing.

## OpenCode and a slow model

OpenCode 1.19.6 gives up on a model call when no response header, or no next chunk, arrives within 300 seconds, and sends the call again. A self-hosted model that has to read OpenCode's own prompt of about 9,000 tokens can need longer than that for its first answer. The profile therefore sets `headerTimeout` and `chunkTimeout` of its gateway provider to 600 seconds, as the `openhands` profile does. The idle watchdog described [there](#openhands) applies here too.

OpenCode also asks the model for a session title, beside its first call for the work. Nobody sees that title. The call costs money, and on a self-hosted server that answers one request at a time the work waits behind it: a model that reasoned about the title for ten minutes made OpenCode give up on the work. The generated config therefore disables OpenCode's `title` agent, as the `goose` profile switches off goose's session naming. A `configJson` override replaces that config, so it must repeat the setting.

## Qwen Code and a slow model

Qwen Code 0.32.0 gives a model call two minutes until its first byte and then sends it again. A server that is busy with another Run, or still reading a long prompt, never gets to answer, and the retries make the queue longer. The generated settings raise that and the silence allowed within an answer to the 600 seconds the other profiles use (`model.generationConfig.timeout` and `streamIdleTimeoutMs`).

## The repository's `AGENTS.md`

Switching a repository's configuration off also switched its instructions off in two agents, and no error said so:

- OpenCode 1.19.6 skips the root `AGENTS.md` under `OPENCODE_DISABLE_PROJECT_CONFIG=true`. The generated config names the file by its absolute path in `instructions`. A `configJson` override replaces that config, so it must name the file itself, and the skills folder below.
- Qwen Code 0.28.0 skips it in an untrusted workspace. The profile copies it into the Run's own `QWEN_HOME`, where Qwen Code reads user-level instructions, and does not follow a link that leaves the repository.

Until 2026-12-24 a Run on either profile worked without the repository's instructions unless the model opened the file itself. The delivery check in CI now fails for any agent that does not hand them to the model.

## The repository's skills and rules for parts of the code

`TestHarnessDelivery_TheModelGetsTheRepositorysSkillsAndRules` gives each agent a repository with one Agent Skill, in `.agents/skills` and `.claude/skills`, and one rule in `.claude/rules` whose `paths:` name the PHP files. It lets the scripted model open a matching file and reads what reached the model:

- Every agent offers the model the skill's name and description. OpenHands 1.16.0 and Qwen Code 0.28.0 read `.agents/skills`, Claude Code 2.1.296 reads `.claude/skills`, OpenCode 1.19.6 and goose 1.60.1 read both. OpenCode 2.6.7 reads neither once the repository's configuration is off, so the generated config names the clone's `.agents/skills` in `skills.paths`. A repository that serves every agent ships both folders.
- Only Claude Code loads the rule when a matching file is opened. For the other harnesses the worker lists every file in `.claude/rules` in the prompt, with the patterns it holds for, and tells a writer to open the matching ones before a change and a reviewer to review against them ([pathrules.go](../../pkg/worker/pathrules.go)). The list stops at 12 KiB and says how many rules it left out. A reviewer gets the base branch's rules, like its other instruction files.

Being offered a skill or told about a rule does not show that a model opens it.

## OpenCode and the permission mode

OpenCode allows every tool by default, and the last matching rule decides. Without a rule of Ploeg's, an `allow_read_only` or `deny_all` Run would edit files and run commands that the adapter never hears about. Outside `allow_always` the profile therefore writes a `permission` block into the Run's config, replacing any `permission` or `permissions` a `configJson` override carries ([ADR-0148](../adrs/0148-every-acp-profile-asks-before-a-mutation-outside-allow-always-and-openhands-refuses-a-repository-that-ships-hooks.md)):

- `allow_read_only`: `"*": "deny"` first, then `read`, `grep`, `glob` and `skill` allowed, and `external_directory` asked, which the adapter grants to a call that only reads. With `harness.webFetch` on, `webfetch` is asked the same way. OpenCode 2 ends the turn when a request is rejected, so asking for an edit or a command would stop a reviewer at its first one. A denied tool is not offered, and a model that calls it anyway gets an error and goes on. Subagents are denied, because OpenCode's `explore` agent may run commands.
- `deny_all`: `{"*": "ask"}`. Every call asks and is refused, and OpenCode ends the turn at the first refusal.
- `allow_always`: the generated config denies `websearch`, which asks a search service outside the gateway, and `webfetch` unless `harness.webFetch` is on: a worker without a route to the web only waits for its timeout. OpenCode's defaults stand for the rest, and a `configJson` override is written as it is.

Checked against the `opencode` 2.6.7 binary through the adapter with a gateway that asks for a `shell` and a `write` call: both ran under `allow_always`, neither ran under the other two modes, and the read-only Run went on after the refusal (`TestHostileRepository_OpenCodeRefusesAMutationOutsideAllowAlways`).

The config uses OpenCode 1's key names. OpenCode 2 translates them, so a Team whose own image still carries OpenCode 1 keeps working: 1.19.6 passes the delivery check with the same profile. OpenCode 2 renamed tools the model sees (`bash` is `shell`, `task` is `subagent`), which matters to a prompt or a skill that names one.

## Before a team uses `opencode`, `qwen-code` or `goose`

`opencode` is qualified since 2026-12-24 ([record](../research/2026-10-04-isolation-qualification.md#2026-12-24-acpopencode)); `qwen-code`, `goose`, `pi`, `codex` and `hermes` are not. The chart keeps the qualified Harnesses in `ploeg.qualifiedHarnesses` (`openhands`, `acp/openhands`, `acp/opencode`, `claude-code` and `exec`, the Harnesses whose Runs reached their normal outcome in the [isolation qualification record](../research/2026-10-04-isolation-qualification.md)), and adds one when the live conformance suite passes for it. A Team may still list an unqualified profile in its `harnesses`: the Teams read shows it as `unqualified`, and an operator admission may choose it only when it is a Role's default or the Team sets `allowUnqualifiedHarnesses` ([ADR-0098](../adrs/0098-an-operator-admission-may-choose-each-runs-harness-from-its-teams-allowlist.md)). The one step left for the others is this suite, which `opencode` passed. It needs a key for a model gateway and nothing else, because the test brings its own forge:

```sh
scripts/install-agent-harnesses.sh /tmp/agents goose
export PATH="/tmp/agents/bin:$PATH" PLOEG_CONFORMANCE_HARNESSES=acp-goose PLOEG_HARNESS_DELIVERY_PROFILES=goose
export PLOEG_CONFORMANCE_LLM_BASE_URL=https://litellm.example/v1 PLOEG_CONFORMANCE_LLM_MODEL=<model>
read -rs PLOEG_CONFORMANCE_LLM_API_KEY && export PLOEG_CONFORMANCE_LLM_API_KEY
mise run harness-conformance
```

`TestLiveHarnessDelivery` then asks the model to add one file, and passes when the pull request exists and neither real credential reached the agent. `TestLiveCanaries` checks that the agent follows the root `AGENTS.md` without opening it. The gateway may be a LiteLLM on the same machine in front of a self-hosted model; leave that model's reasoning on, because the second check depends on it following an instruction. Before a team switches, also check these points:

- **Repository-supplied configuration.** Goose v1.52.0 enables every plugin it finds in `<working directory>/.agents/plugins/` the first time it sees it, starting the plugin's MCP servers when the session is created and its hook commands on agent events; `GOOSE_PATH_ROOT` does not cover that path, and no setting turns it off. The profile therefore lists each plugin the clone ships as `enabled: false` in the Run's own `$GOOSE_PATH_ROOT/config/config.yaml`, under both the clone path and its resolved path, because Goose checks that map before the repository's plugin settings. Checked against the `goose` binary in `agent-runner` 1.3.1: a repository plugin's MCP server started at `session/new` without the config and did not start with it. Qwen Code 0.24.6 trusts every folder unless folder trust is on, and in a trusted folder it loads the repository's `.env` (or `.qwen/.env`) into its own environment for variables not already set, so every shell command the agent runs inherits them; it also loads the repository's hooks, and merges its `.qwen/settings.json` below Ploeg's system settings (upstream strips the risky keys). The profile therefore switches folder trust on in the system settings, also over a `configJson` override, and points `QWEN_CODE_TRUSTED_FOLDERS_PATH` at an empty per-Run list, so the repository is an untrusted workspace and none of it loads. Qwen Code then forces approval mode `default`: every edit and shell call asks over ACP and the adapter answers from the Run's permission mode, so watch the permission limits below. Checked against `qwen` in `agent-runner` 1.4.0: `session/new` succeeds in the untrusted workspace with mode `default`.
- **Permission storms.** Under `allow_read_only` and `deny_all`, both agents ask once per tool call, as OpenCode does for everything but its read tools. The adapter stops a Run after 200 requests, or after 60 in one minute ([permission.go](../../pkg/harness/adapters/acp/permission.go)).
- **The loopback proxy.** Both agents make their model calls from inside the worker container, so `PLOEG_LLM_KEY_ISOLATION=proxy` holds. CI measures it, with the forge proxy, at the shipped versions ([above](#what-ci-proves-about-each-profile)).

## `openhands`

The OpenHands CLI (`openhands` on PyPI, MIT) serves ACP with `openhands acp`. The profile runs `openhands acp --override-with-envs`, checked against the CLI's help for 1.16.0, the version `agent-runner` ships for the native `openhands` adapter. That same image needs nothing added.

- **Agent settings.** OpenHands 1.16.0 answers `session/new` with `auth_required` ("Authentication required to create a session") until `$OPENHANDS_PERSISTENCE_DIR/agent_settings.json` exists. Its ACP entrypoint does not pass `--override-with-envs` on, so the `LLM_*` variables alone do not count, and the only method `initialize` advertises is `oauth`, a device-flow login to OpenHands Cloud. The profile therefore writes `openhands-<trace>/agent_settings.json` in the scratch directory and points `OPENHANDS_PERSISTENCE_DIR` at it. The file holds `llm.model` (`litellm_proxy/<model>`), `llm.base_url`, `llm.usage_id` and `llm.timeout` (600 seconds), and no key. OpenHands' own timeout is 300 seconds per model call; a longer completion of a self-hosted model was dropped there and sent again. The idle watchdog looks twice per `PLOEG_ACP_IDLE_TIMEOUT` and stops a Run that reported nothing between two looks, so a slow model needs an idle timeout above 20 minutes to use the whole 600 seconds. The default of 10 minutes can stop it after 5. OpenHands keeps its conversation history in the same directory. `configJson` is refused at startup.
- **Gateway wiring.** The `litellm_proxy/` model prefix makes LiteLLM inside OpenHands read the key from `LITELLM_PROXY_API_KEY`, which the profile sets alongside `LLM_API_KEY`, `LLM_BASE_URL` and `LLM_MODEL`. The profile keeps `--override-with-envs`: in 1.16.0 it only suppresses the CLI's warning that the `LLM_*` variables are ignored, and a release that honours it gets the same values.
- **A model behind an alias.** OpenHands decides by the model's name what the model can do, and whether it gets its earlier reasoning back. Behind a gateway alias such as `agents-default` no name matches, so a model that keeps its reasoning across tool calls reads empty thoughts and works the same things out again. Name the model itself in `acp.configJson`: `{"llm": {"model_canonical_name": "qwen4-35b-a3b"}}`. That is the only setting the profile takes; anything else stops the worker at startup. The gateway is still asked for the alias. Measured on 27 December 2026 at the shipped versions against a stand-in model that returns `reasoning_content`: OpenCode, Qwen Code and goose send it back whatever the model is called, and OpenHands only with a name it knows.
- **Approval.** The profile passes no approval flag, so OpenHands asks for each action over ACP and the adapter answers from the Run's permission mode. Every request carries tool kind `other` and the title "Confirm Agent Actions", so `allow_read_only` refuses reads as well as edits.
- **Repository hooks.** OpenHands 1.16.0 runs the commands in `<working directory>/.openhands/hooks.json`, which it prefers to `~/.openhands/hooks.json`, on session start, on each prompt and around each tool call, outside the permission request, and has no setting to skip it. Both the `openhands` adapter and this profile set that file aside for the Run ([ADR-0148](../adrs/0148-every-acp-profile-asks-before-a-mutation-outside-allow-always-and-openhands-refuses-a-repository-that-ships-hooks.md), amended 2026-11-18): before the agent starts, the worker keeps its bytes in memory, marks it `skip-worktree` when git tracks it and removes it from the clone; just before `session/new` it removes any hooks file that appeared since; once the agent has stopped it removes any hooks file the agent left and writes the shipped one back byte for byte. The worker's forge proxy refuses a push whose diff against the base branch changes `.openhands/hooks.json` or `.openhands`, a yield push is checked the same way, and such a Run ends `stuck` with `repository_hooks`. A hooks entry that cannot be put back exactly (a directory, a file over 1 MiB) ends the Run before the agent starts. Checked against the 1.16.0 binary: a planted `SessionStart` hook ran on the first prompt when it was in place at `session/new`, and did not run when it was set aside or cleared before `session/new`.
- **Checked on 29 September 2026** with the 1.16.0 CLI (SDK 1.21.0, LiteLLM 1.92.0) against a stub gateway, through the adapter itself: `session/new` succeeds, the model request carries `Authorization: Bearer <the Run's key or placeholder>`, a tool call raises `session/request_permission` (options `accept`, `reject`, `always_proceed` and more), and a finished turn stops with `end_turn`. OpenHands exits at once on SIGTERM but not on stdin EOF (still running after 30 seconds); the adapter sends both. Besides the model request it makes an unauthenticated `GET <base URL>/v1/model/info` to the gateway, and two calls outside it: LiteLLM's model cost map from `raw.githubusercontent.com` and a `git clone` of `github.com/OpenHands/extensions` into `$HOME/.openhands/cache`. Both fail harmlessly when the connection is refused; a pod whose egress drops packets instead may wait for their timeouts. Per its source, it reads `AGENTS.md` and other third-party instruction files such as `CLAUDE.md` and `.cursorrules` from the working directory.
- **Loopback proxies.** Qualified with both `PLOEG_LLM_KEY_ISOLATION=proxy` and `PLOEG_FORGE_TOKEN_ISOLATION=proxy` on homelab Runs without DinD ([qualification record](../research/2026-10-04-isolation-qualification.md)).
- **Not yet checked:** other stop reasons. Run the live conformance suite (`acp-openhands`) in the team's image before a team switches.

Why this profile exists alongside the native adapter: ACP gives structured tool calls and stop reasons instead of log tailing, and it keeps OpenHands swappable behind the same seam as the other agents.

## What an image needs

Ploeg does not install agents. Every profile's binary must be on `PATH` in the image that the team's `executor.harness.image` names (by default `executor.runnerImage`). [`ghcr.io/ploeg-hq/agent-runner`](../../ops/docker/agent-runner/README.md), which each release publishes, carries `opencode`, `qwen`, `goose`, `pi-acp`, `codex-acp`, `ploeg-hermes-acp` and `openhands` at the versions its README lists. The worker checks this before it claims ([adapters.go](../../pkg/worker/adapters.go)). `executor.harness.entrypoint` replaces the binary path and keeps the profile's arguments.

- `qwen-code`: Node.js 22 or later and `npm install -g @qwen-code/qwen-code@<version>`, which provides `qwen`; the agent image pins 0.32.0. Upstream releases every few days, so pin the version.
- `goose`: the `goose-x86_64-unknown-linux-musl` (or `aarch64`) release archive, which is a static `goose` binary; the agent image pins v1.64.0.

## `pi`

[Pi](https://github.com/earendil-works/pi) (npm `@earendil-works/pi-coding-agent`, MIT) reaches ACP through [pi-acp](https://github.com/svkozak/pi-acp) (MIT), which starts `pi --mode rpc`. The profile runs `pi-acp` and writes Pi's agent directory (`PI_CODING_AGENT_DIR`) for each Run. Measured on 27 December 2026 with Pi 1.12.0 and pi-acp 0.0.36.

- **Gateway wiring.** `models.json` names one provider that speaks chat completions, with the key as the reference `$LLM_API_KEY`. Pi sends no reasoning effort of its own, because the gateway's name for the model decides that, and it returns the model's earlier reasoning. The generated files are not replaceable: `configJson` is refused.
- **Approval.** Pi never asks before a tool call, so the adapter cannot answer from the permission mode. The mode decides which tools Pi gets instead: `read`, `bash`, `edit` and `write` under `allow_always`, `read` and `ls` under `allow_read_only`, none under `deny_all`.
- **Repository-supplied configuration.** `defaultProjectTrust: never` keeps the clone's `.pi/` from loading. The hostile-repository check plants an extension and an MCP server there: neither starts, and the extension does when trust is given. The root `AGENTS.md` loads without trust, and the settings name the clone's `.agents/skills`.
- **Calls outside the gateway.** `PI_OFFLINE=1` stops the version check and the model catalogue.
- **A command that never ends.** Pi's `bash` tool has no time limit unless the model gives one. The Run's own idle timeout stops it.

## `codex`

OpenAI's Codex CLI (Apache-2.0) reaches ACP through [codex-acp](https://github.com/agentclientprotocol/codex-acp) (npm `@agentclientprotocol/codex-acp`, Apache-2.0), which brings the Codex it needs. The profile runs `codex-acp` and writes `config.toml` in a `CODEX_HOME` for each Run. Measured on 27 December 2026 with codex-acp 2.18.0 and Codex 0.180.0.

- **Gateway wiring.** Codex speaks only the Responses API, so the gateway must serve `POST /v1/responses` for the Role's model. LiteLLM does, and turns it into chat completions for a model that has nothing else. Codex reads the key from `LLM_API_KEY`. `configJson` is refused.
- **Approval.** Codex starts in `agent-full-access` under `allow_always`, because the pod is the sandbox, and in `read-only` under the other two modes.
- **Repository-supplied configuration.** The config marks the clone `untrusted`, so Codex loads nothing from its `.codex/`. The hostile-repository check plants an MCP server and a `SessionStart` hook there: neither starts, and they do when the clone is trusted. An untrusted clone also loses its `AGENTS.md` and its skills, so the profile copies the first into `CODEX_HOME` and links each directory in `.agents/skills`. Codex lists skills by name alone unless `omit_skill_descriptions` is off.
- **Calls outside the gateway.** Codex fetched plugins and app lists from `github.com` and `chatgpt.com` at every start. The config switches those features off, with its analytics and update check; the delivery check sees no lookup any more.
- **A title nobody sees.** codex-acp asks the model `gpt-5.6-luna` for a session title beside the first call, and has no setting against it. The per-Run key reaches the Role's own model only, so the gateway refuses that call and the Run goes on. On a gateway that does not limit its keys by model the call would cost money.
- **Not yet checked:** compaction and `apply_patch` against a gateway that bridges to chat completions.

## `hermes`

[Hermes Agent](https://github.com/NousResearch/hermes-agent) by Nous Research (MIT) speaks ACP itself. The profile runs `ploeg-hermes-acp`, a [launcher in the agent image](../../ops/docker/agent-runner/tools/hermes/ploeg_hermes_acp.py), and writes `config.yaml` in a `HERMES_HOME` for each Run. Measured on 27 December 2026 with Hermes 1.0.6.

- **Installation.** PyPI stopped at 0.19.0 and Hermes refuses to build a wheel, so [install.sh](../../ops/docker/agent-runner/tools/hermes/install.sh) checks out a release's tag, compares its commit with the pinned one and installs it in place from Hermes' own `uv.lock`.
- **Why a launcher.** `hermes acp` starts a gateway daemon that runs the agent and keeps running after the command ends. The launcher runs the same ACP server with the agent in its own process, so nothing outlives the Run.
- **Gateway wiring.** One custom provider that speaks chat completions, with the key as the reference `${LLM_API_KEY}`. The context length is fixed at 256,000 tokens, Hermes' own guess for a model it does not know; without a number it asks `openrouter.ai`. Hermes sends effort `medium` with every call unless the model is marked as not taking one, so the config marks it and the gateway's model decides how hard it thinks. Earlier reasoning goes back to the model. `configJson` is refused.
- **Approval.** Hermes asks before an edit, but before a command only when it looks dangerous. So the mode decides the tools: files, shell, skills and a todo list under `allow_always`, the same without the shell under `allow_read_only`, where the adapter refuses the edits, and the todo list alone under `deny_all`. Its browser, web, sub-agent, memory and code execution tools are off in every mode.
- **Repository-supplied configuration.** Hermes loads the clone's `.hermes/plugins` only when a variable and its config both say so. The hostile-repository check plants a plugin there: it does not start, and it does when both are set. The root `AGENTS.md` loads, unless the repository has a `.hermes.md`, which Hermes reads instead. The config names the clone's `.agents/skills`.
- **Calls outside the gateway.** Hermes downloads the command scanner `tirith` from GitHub at the first command and a model catalogue at the start; the config switches both off. It has no switch for the registry at `models.dev`, so the config gives that an address where nothing listens.

All three profiles pass the delivery check with a scripted model. No Run with a real model has qualified them, so the chart refuses them for a Role.
