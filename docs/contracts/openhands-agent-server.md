# The `openhands-agent-server` Harness

`openhands-agent-server` runs OpenHands through the [Agent Server](https://github.com/OpenHands/software-agent-sdk) (MIT), the interface OpenHands maintains for orchestrators ([ADR-0211](../adrs/0211-openhands-runs-through-its-agent-server-beside-the-cli.md)). It stands beside the `openhands` Harness and the `openhands` [ACP profile](acp-profiles.md#openhands), which both run the CLI.

It is qualified since 2026-12-27 ([record](../research/2026-10-04-isolation-qualification.md#2026-12-27-six-acp-profiles-and-the-agent-server)), so a Role may use it ([managed workers](../ops/managed-workers.md)).

## One Run

1. The worker starts `agent-server` in the clone, where the harness runs, on a free port of the loopback. The server accepts only the session key made for this Run, and does not pass that key on to the agent's shell. Its conversations, settings and caches live in the Run's scratch directory.
2. The worker starts one conversation with the Run's prompt, the gateway's name for the model, the Run's placeholder key and its MCP servers. The agent gets the tools `terminal`, `file_editor` and `task_tracker`, and answers no confirmation. The shell runs without tmux, because a tmux server would outlive the Run.
3. The worker reads the conversation's events twice a second and keeps them in the transcript: messages, reasoning, tool calls with their output, and the plan.
4. When the agent finishes, the worker sends at most three further messages in the same conversation: what changed on the board, work left in the checkout, and a report that did not arrive.
5. The worker stops the server and reads the report from `PLOEG_OUTCOME_FILE`.

| The conversation ends as | The Run reports |
| --- | --- |
| `finished` | the agent's own report; otherwise the forge decides |
| `stuck` | `stuck`: the agent repeated the same steps |
| `error`, 500 turns used | `stuck` |
| `error`, a refused model call | `failed`, `infra_llm`, or `shared_budget_spent` when a shared budget is spent |
| `error`, anything else, or a server that exits | `failed`, `agent_error` |
| never started | `failed`, `infra_node` |

The idle limit counts from the last event or the last model traffic. Reading the events is not activity. A person who takes over the Run pauses the conversation after its current step; a step that takes longer than a minute is interrupted.

## Reasoning

`executor.harness.agentServer.earlierReasoning`, also per team and Role, says whether the agent sends the model its reasoning of earlier steps: `send` (the default) or `drop`. The other agents always send it. The OpenHands CLI does so only for model names on a fixed list, so a gateway's own name for a model never gets it there.

How hard a model thinks is not a Harness setting. The gateway's name for the model decides it, for every Harness alike: give a LiteLLM model group its own `reasoning_effort` or `chat_template_kwargs`, and name that group in the Role's `model`. Claude Code also sends an effort of its own, next to what the group sets.

## Code a repository ships

- **Hooks.** The Agent Server reads `.openhands/hooks.json` only for a client that asks for it. Ploeg sends an empty set.
- **Plugins.** SDK 1.73.1 starts the hooks and MCP servers of every plugin in `.agents/plugins` and `.openhands/plugins`, in the clone and its repository root, and has no setting to leave them out. The worker writes a small module to the scratch directory and has the server import it (`--import-modules`); it empties the list of those directories. When a release renames that list, the import fails and the server does not start.
- **Skills.** The model is offered the skills in `.agents/skills` and `.openhands/skills`. A command inside a skill runs only when the agent opens that skill, in the shell the agent has anyway.

The required CI job `hostile-repository` plants each of these and a setup script and an `.mcp.json` as well, at the version the agent image ships.

## What an image needs

`agent-server` on `PATH`. [`agent-runner`](../../ops/docker/agent-runner/README.md) carries it. The program prints no version, so the Run records the one the server reports.
