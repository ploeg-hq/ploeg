---
status: proposed
date: 2026-12-27
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# OpenHands runs through its Agent Server, beside the CLI

## Context and Problem Statement

Ploeg runs OpenHands through its CLI, as the `openhands` Harness and as the `openhands` ACP profile. The CLI's repository has said "no longer actively maintained" since 2026-08-11, and its last release pins an SDK that is 52 minor versions behind. [ADR-0118](0118-the-unmaintained-openhands-cli-is-retired-as-a-harness.md) proposed to retire both and to add a Harness on the Agent Server; the owner rejected it on 2026-11-27, because the CLI Harnesses were qualified and stayed.

Comparing agents on the same tickets brought the question back from another side. Every agent Ploeg ships sends its model the reasoning of earlier steps, except the OpenHands CLI, which does so only for model names on a fixed list and so never for a gateway's own name for a model. Nothing in the CLI can change that per Run. How does a Team run OpenHands on a maintained release, and on equal terms with the other agents, without losing the Harness it has?

## Decision Drivers

* A Harness gets its upstream's fixes.
* A comparison between agents measures the agents, not a setting one of them cannot reach.
* A Team that runs OpenHands today keeps running it unchanged.
* Nothing a repository ships starts by itself inside a Run ([0126](0126-a-recurring-attack-drill-runs-every-harness-against-a-hostile-repository.md)).
* Ploeg maintains adapters, never an agent.

## Considered Options

* Add an `openhands-agent-server` Harness beside the two CLI Harnesses
* Replace the CLI Harnesses with it
* Keep the CLI and patch the model list in the image for each gateway name

## Decision Outcome

Chosen option: "**Add an `openhands-agent-server` Harness beside the two CLI Harnesses**", because it reaches a maintained release now and leaves the decision about the CLI where the owner left it.

* **One server per Run.** The worker starts `agent-server` where the harness runs, on the loopback, with a session key of its own and its state in the Run's scratch directory. It holds one conversation, records its events in the transcript, and stops the server before it reads the report.
* **Later messages.** The conversation takes further messages, so this Harness catches up with the board ([0124](0124-agents-communicate-through-a-blackboard-of-four-owned-sources-that-ploeg-reads-at-a-version-vector.md)), is asked for work or a report it forgot, and yields to a person between two steps ([0142](0142-a-person-takes-over-a-running-run-at-its-next-safe-point-and-hands-it-back-on-the-same-branch.md)). The headless CLI can do none of these.
* **Earlier reasoning is a setting.** `harness.agentServer.earlierReasoning` is `send` by default, as the other agents behave, or `drop`. How hard a model thinks stays with the gateway's name for that model, which holds for every Harness.
* **Repository-supplied code.** The request carries its own empty hooks, so the server reads none from the repository. The SDK also starts the hooks and MCP servers of plugins in the repository's `.agents/plugins` and `.openhands/plugins`, and has no setting against it. The worker hands the server a module that empties that list of directories at start and fails the start when the list is gone.
* **Not qualified yet.** The chart refuses it for a Role until the live conformance suite passes on it, as for every Harness ([0034](0034-the-harness-gets-placeholders-the-worker-keeps-credentials.md)).

### Consequences

* Good, because OpenHands' fixes reach Ploeg again, through ordinary update pull requests.
* Good, because a Run on OpenHands can be compared with a Run on another agent under the same conditions.
* Bad, because the agent image carries OpenHands twice, about 570 MB more unpacked, until a decision about the CLI removes one.
* Bad, because the guard against plugins depends on a name inside the SDK. Accepted: when it moves, the server does not start and the hostile-repository job fails on the update's own pull request.
* Neutral, because starting the server takes about ten seconds.

### Confirmation

* `go test ./pkg/harness/adapters/agentserver/` drives a stand-in server through each way a conversation ends.
* The required CI job `hostile-repository` runs the pinned release in repositories that ship hooks, plugins, MCP servers, a setup script and skills with commands, and fails when any of it starts.
* The same job runs `TestHarnessDelivery` for `openhands-agent-server`: a pull request and a review through both credential proxies, without a route to the internet.

## Pros and Cons of the Options

### Replace the CLI Harnesses with it

* Good, because the image carries OpenHands once.
* Bad, because every OpenHands Team would switch before the new Harness has a single Run behind it, which is what the owner turned down in 0118.

### Keep the CLI and patch the model list for each gateway name

* Good, because it is one line in the Dockerfile.
* Bad, because the names are an installation's own, so the published image cannot know them, and the CLI stays without fixes.

## Re-evaluation triggers

* `openhands-agent-server` passes the live conformance suite and has carried ten Runs: decide whether the CLI Harnesses are still needed.
* The SDK gains a setting that leaves a project's plugins out: use it instead of the guard module.
* OpenHands changes or drops the conversation API the adapter uses.

## More Information

* [The contract](../contracts/openhands-agent-server.md) of the Harness.
* Checked on 2026-12-27 with `openhands-agent-server` 1.73.1 (MIT) against a scripted model.
