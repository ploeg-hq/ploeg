---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-12-30
verified_by: "Read ops/helm/ploeg/templates/_own_computer.tpl, pkg/httpapi/computer_run.go and pkg/computertunnel; the requests and refusals below are the ones pkg/httpapi/computer_run_test.go exercises with a real gateway and tunnel, and the chart refusals are the ones scripts/helm-golden.sh checks. The containers on a computer are the consumer's and were not run here."
---

# Let people run a task on their own computer

A person can have a writing Role's agent run on their own computer instead of on the cluster. It is the same agent: the Run pod the cluster would start, with the same Harness and model, in closed containers whose only way out is the credential gateway. It cannot reach the person's files, sign-ins, forge account or tools, and it can do nothing there that it could not do on the cluster ([ADR-0232](../adrs/0232-a-run-on-a-persons-own-computer-is-the-clusters-run-pod-behind-the-credential-gateway.md)).

The person follows and steers it there. Someone who wants to use their own agent and subscription [does the Work Item themselves](do-a-work-item-yourself.md).

## Before you start

- The Team runs behind a credential gateway (`executor.credentialGateway.enabled`, [contract](../contracts/credential-gateway.md)). The chart refuses it otherwise.
- The Team has a Role that writes. A Role that only reads stays on the cluster.
- An operator consumer that supports it, with a relay: a route on a host the person's computer reaches over HTTPS, which passes requests on to the gateway's port 8085.
- On the computer: a container engine such as Docker, and room for the worker and agent images.

What the operator should know before naming a Team: the computer is the person's, and they can open the containers on it. They can read what the agent reads of the repository and change what it reports. They get the reach of that one Run and no more: its repository, its branch and its model within its budget.

## Switch it on

Name the Teams, or `"*"` for all of them, and the pods of the relay:

```yaml
executor:
  credentialGateway:
    enabled: true
  ownComputer:
    teams: [builders]
    ingressFrom:
      - namespaceSelector:
          matchLabels:
            kubernetes.io/metadata.name: console
        podSelector:
          matchLabels:
            app.kubernetes.io/name: console
```

The chart opens port 8085 of the gateway for those peers alone, and gives ploegd the Run pods of the Teams' writing Roles.

Verify: `GET /api/v1/operator/teams` shows `ownComputer: true` on the Harnesses a person may run on their computer.

## Run a task

An operator consumer makes these calls for the person. Each needs a consumer credential with a command scope and names the person in `X-Ploeg-Actor` or `X-Ploeg-Acting-User`.

1. Admit the Work Item with `{"role": "builder", "runsOn": "own-computer"}` in `roles`. Harness and model stay a choice of their own. The Work Item waits as `needs_human`, and `waitingForClient` names the person and `"runsOn": "own-computer"`.

2. Start it. The answer has the Run, the pod and a ticket that opens the gateway for this one Run:

   ```sh
   curl -X POST "$PLOEG_URL/api/v1/operator/work-items/42/computer-run" \
     -H "Authorization: Bearer $PLOEG_OPERATOR_TOKEN" -H "X-Ploeg-Actor: person-1"
   ```

3. The consumer starts the tunnel with the ticket and the pod beside it, as the [contract](../contracts/README.md#a-run-on-a-persons-own-computer) says.

Verify: the Run is `running`, and its transcript grows as a Run's on the cluster does.

A computer that sleeps or loses its connection for longer than the Lease loses the Run. The branch keeps what was pushed, and the next Run waits for the person again. That may happen as often as it does: it counts as no failed attempt. To give it to the cluster instead, now and in later Rounds, call `POST .../computer-run/to-cluster`.

## When something is refused

| Answer | Cause | Fix |
| --- | --- | --- |
| `own_computer_not_offered` | The Team is not in `executor.ownComputer.teams`, the Role only reads, or its Harness has no Run pod | Name the Team, or choose another Harness |
| `no_computer_run` | The Work Item's next Run is the cluster's | Nothing, or admit it with `runsOn` |
| `already_running` | The Run runs on the person's computer | Stop it there first |
| `team_full` | The Team has as many Runs as `maxRunning` allows | Start it when one has finished |
| `person_unknown` | The Work Item came from a tracker and its user is not in `trackers.<tracker>.people` | Add the person, or move it to the cluster |
| `not_your_run` | The Run acts for someone else | That person starts it |
| `ticket_refused` from the gateway | The hour to claim is over, a newer start replaced this one, or the Run ended | Start it again |

## If you used the earlier form

Until 0.2.0-rc.297 `executor.ownComputer.teams` let a person's own agent do the Run without isolation ([ADR-0230](../adrs/0230-a-person-does-a-writing-run-on-their-own-computer-and-the-forge-decides-what-they-delivered.md)). That form is gone: the routes `take`, `hand-in` and `hand-back`, the Harness key `own-computer`, `PLOEG_OWN_COMPUTER_TEAMS` and `PLOEG_OWN_COMPUTER_TIMEOUT`, and `executor.ownComputer.timeout`, which the chart now refuses. The same `teams` value switches on the form on this page.

Before you upgrade, have people hand in or hand back what they took. A Run that still waits under the old key is claimed by nobody: cancel its Work Item and admit it again.
