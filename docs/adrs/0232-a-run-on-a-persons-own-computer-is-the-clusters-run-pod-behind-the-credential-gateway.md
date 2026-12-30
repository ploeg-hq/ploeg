---
status: proposed
date: 2026-12-30
decision-makers: Ryan Grippeling
supersedes: 0230
review-by: 2027-03-31
---

# A Run on a person's own computer is the cluster's Run pod behind the credential gateway

## Context and Problem Statement

[ADR-0230](0230-a-person-does-a-writing-run-on-their-own-computer-and-the-forge-decides-what-they-delivered.md) let a person do a writing Run on their own computer with their own agent. That agent acts as the person: with their files, their forge account, their sign-ins and every tool they connected. Ploeg isolates nothing there.

On 2026-12-30 the owner set the requirement that this breaks: their computer is one of the places where the agents of a task run, and an agent there can never do anything it could not do on the cluster. It has to be completely sandboxed.

How does a Run happen on a computer Ploeg does not manage, with exactly the reach it has on the cluster?

## Decision Drivers

* No more reach than on the cluster: the same repository, branch fence, model, tools and limits, and nothing of the person's own.
* No credential on the computer, neither Ploeg's nor the person's ([ADR-0197](0197-no-credential-enters-a-run-pod-and-a-credential-gateway-outside-it-attaches-each-one-a-run-uses.md)).
* One implementation of the fences. A second one for laptops would drift from the first.
* Code that may not leave an installation's own models does not leave them through a person's computer either.
* It starts only because the person it acts for asked for it, and they can follow and steer it.
* Ploeg names no cockpit and no container product ([ADR-0077](0077-ploeg-knows-work-sources-and-change-destinations-never-vendors.md)).

## Considered Options

* **The cluster's own Run pod, run by the computer's container engine, whose only network is the credential gateway**
* The person's own agent, limited by its own sandbox and permission settings
* The person's own agent inside a container, with their login
* A personal cell with its own gateway on the computer ([ADR-0143](0143-a-persons-machine-is-a-personal-cell-and-a-run-gets-a-capability-only-when-its-person-grants-it.md))
* Keep the Run on the cluster and only show it in the person's cockpit

## Decision Outcome

Chosen option: "**the cluster's own Run pod, whose only network is the credential gateway**", because every limit a Run meets on the cluster is then enforced where it always was: in ploegd and in the gateway, neither of which is on the person's computer.

1. **The choice.** `runsOn: own-computer` on a role choice ([ADR-0216](0216-an-admission-or-a-tracker-binding-may-choose-a-harness-and-a-model-for-each-role.md)) says where a Role runs. Harness and model stay a separate choice. A Role that does not write cannot run there, because who owns the computer can change what its agent says, and nobody judges their own work. It is never a default.
2. **What an operator allows.** `executor.ownComputer.teams` names the Teams. The chart refuses a Team without a credential gateway: without one a Run pod holds Ploeg's own credentials. The chart renders the Run pods of those Teams' writing Roles into a ConfigMap, from the template its own workers use, and ploegd hands out exactly those.
3. **Waiting.** The Run is stored with carrier `own-computer`. No worker on the cluster claims it. The Work Item waits as `needs_human`, and `waitingForClient.runsOn` is `own-computer`.
4. **Starting.** `POST /api/v1/operator/work-items/{id}/computer-run`, for the person the Run acts for, answers the Run, the pod and a ticket. The pod holds no secret. The ticket is random, valid for this one Run, and stored as a hash. A computer that does not claim within an hour lost it, and a new start ends the one before.
5. **The way in.** The gateway serves these pods on a listener of its own. The ticket takes the place of the pod's address: the gateway asks ploegd which session it belongs to, and that session is the pod in the pin. From there every rule is the one a pod of the cluster meets: the capability, the pin, the grant, the forge fences, the model and tool allowlists, the limits and the audit.
6. **The tunnel.** `ploeg-worker computer-tunnel` listens on the four ports the gateway has in the cluster, adds the ticket and forwards to one relay address. It runs beside the pod and is the only container with a network outside. The ticket is in the tunnel and never in the pod, so the agent cannot take it along. The relay is a consumer's, which authenticates nobody: the gateway does.
7. **From the claim on** it is a worker's Run: a Lease, the Shift's budget, a place under the Team's `maxRunning`, the worker's own checks, steering and the transcript. When the computer goes to sleep the Lease lapses, and the next Run waits for the person again. That is no failed attempt and brings no pause: nothing starts again until the person does it.
8. **Back to the cluster.** `POST .../computer-run/to-cluster` gives a waiting Run to the cluster, now and in later Rounds. Anybody may do that for a Run whose person Ploeg does not know.
9. **What the consumer must do.** The consumer that starts the containers owes the sandbox: no mount of the computer's files, no network but the tunnel, no added privilege, and a refusal of any field of the pod it does not know. The [contract](../contracts/README.md#a-run-on-a-persons-own-computer) lists it.

The routes and the Harness key `own-computer` of ADR-0230 were deprecated in 0.2.0-rc.298, which no longer switched them on, and are gone from the release after it. An installation that could still switch on the form without isolation would break the requirement above.

### What this does not promise

The computer belongs to the person, and they can open the containers on it. They can read the repository's content the Run reads, use the Run's capability and ticket while the Run lives, and change what the agent reports. What they get that way is the reach of that one Run: one repository, one branch, the Run's model within its budget. The reviewer, the change proof and the forge judge the result as they judge any other. An operator who does not want a repository's content on a person's computer does not name that Team.

### Consequences

* Good, because an agent on a person's computer has no way to their files, sign-ins, forge account or tools: none of them is in its container, and the network ends at the gateway.
* Good, because a change to a fence, a limit or the audit reaches both places at once.
* Good, because the budget, the Lease and the checks before review now hold there too, which ADR-0230 gave up.
* Good, because the model stays the Team's. No code goes to a model the operator did not choose.
* Bad, because the person's own subscription no longer pays for the work. Someone who wants to use their own agent does the Work Item themselves ([ADR-0227](0227-a-person-does-a-work-item-themselves-and-ploeg-reads-their-pull-request-on-it.md)).
* Bad, because the computer needs a container engine, the disk for the images and a connection for the whole Run.
* Bad, because the gateway gets a listener that is reached from outside the cluster through a relay. It answers nothing without a live ticket, and an unknown ticket costs one rate-limited question to ploegd.
* Bad, because the isolation between the container and the computer is the container engine's. A Team that needs a VM on the cluster (`runtimeClassName`) gets on the computer what its engine offers.

### Confirmation

* `go test ./pkg/httpapi/ -run Computer`: a real gateway and a real tunnel between a worker's calls and ploegd. One Run per ticket, no credential in the answer or the pod, the Run's own repository only, no operator route, the ticket's hour, a newer start, another person, a full Team, the way back to the cluster.
* `go test ./pkg/credentialgateway/ ./pkg/computertunnel/`: the ticket never reaches an upstream, an unknown ticket is refused and limited, no path leaves its family.
* `scripts/check-credential-gateway.py`, run by `scripts/verify.sh`: the pod the chart offers equals the pod its worker gets, and only the named peers reach the listener. `scripts/test-check-credential-gateway.sh` proves that it fails when either is broken.
* `scripts/helm-golden.sh check`: the chart refuses a Team without a gateway, without a relay, unknown, or without a writing Role.
* Not confirmed here: the containers on a computer. The consumer that starts them tests the escape attempts.

## Pros and Cons of the Options

### The person's own agent, limited by its settings

* Good, because it needs no container engine.
* Bad, because the settings are the person's own to change, differ per agent and version, and leave its sign-ins and connected tools in reach.

### The person's own agent in a container, with their login

* Good, because the person's subscription pays.
* Bad, because the login is in the container with the agent, and the model gets code the operator may not send there.
* Bad, because Ploeg would need a second set of fences for the forge.

### A personal cell with its own gateway

* Good, because the gateway is close to the pod.
* Bad, because the gateway's credentials would be on a computer whose owner can read them. ADR-0143 stays proposed for the other thing it decides, capabilities a person grants.

### Keep the Run on the cluster and show it in the cockpit

* Good, because nothing new has to be trusted.
* Bad, because it does not use the person's computer, which is what was asked. It stays the default, and following and steering work for it as well.

## Re-evaluation triggers

* An agent in such a pod reaches something the same Run could not reach on the cluster.
* The gateway's computer listener answers a request without a live ticket.
* One in five of these Runs ends because its Lease lapsed.
* A Team needs the computer itself in a Run, such as a simulator or a signing key. That is a capability a person grants, which ADR-0143 describes.
* A container engine changes what an internal network isolates.

## More Information

* 2026-12-30: the owner's requirement, given in the project thread. This record waits for the owner's acceptance.
* Code: [`pkg/httpapi/computer_run.go`](../../pkg/httpapi/computer_run.go), [`pkg/store/computer_run.go`](../../pkg/store/computer_run.go), [`pkg/credentialgateway/computer.go`](../../pkg/credentialgateway/computer.go), [`pkg/computertunnel/tunnel.go`](../../pkg/computertunnel/tunnel.go), [`_own_computer.tpl`](../../ops/helm/ploeg/templates/_own_computer.tpl).
* How to switch it on: [Let people run a task on their own computer](../how-to/let-people-do-a-task-on-their-own-computer.md).
