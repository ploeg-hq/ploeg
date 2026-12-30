---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-11-19
verified_by: "Read pkg/connection, pkg/httpapi/operator_connections.go, pkg/provider/clickup/handover.go and cmd/ploegd/runtime_connections.go; go test ./pkg/connection/ ./pkg/provider/clickup/; go test ./pkg/httpapi/ -run 'Connection|ClickUp|GitLab|GitHubApp|Reconnect|HandOver|ServiceAccount|OwnerToken'"
---

# Let operators connect trackers and forges

Use this when an operator consumer should connect a tracker or forge on a person's behalf: ClickUp or GitLab or Forgejo through OAuth, GitHub through an App Ploeg creates from a manifest, GitLab through a group service account Ploeg makes from an Owner's short-lived token, or a pasted token where no OAuth application exists. Ploeg starts every flow and issues its `state`; the consumer hosts the vendor's callback and relays the code to Ploeg in a request body ([ADR-0195](../adrs/0195-a-proven-operator-makes-and-manages-a-tracker-or-forge-connection-through-a-flow-ploeg-starts-and-the-consumer-only-relays-codes.md)). Every secret goes to the secret store, never to a row, log, response or event ([ADR-0184](../adrs/0184-tracker-and-forge-connection-secrets-live-in-a-secret-store-ploeg-writes-itself-and-no-person-handles-them.md)).

## Before you start

- [Configure a connection secret store](configure-a-connection-secret-store.md). Without one, every change answers `503 secret_store_unavailable`.
- Person tokens must be configured: every change needs a proven person, in every attribution mode ([ADR-0150](../adrs/0150-an-operator-consumer-proves-the-person-it-acts-for-with-a-token-exchanged-for-ploegs-audience.md)).

## 1. Opt in and name what may be connected

Add a `connections` section to the configuration file:

```yaml
connections:
  enabled: true
  max: 100
  requireClaims:
    groups: [ploeg-admins]
  stepUp:
    acrValues: [mfa]
    maxAge: 900
  allow:
    - {port: tracker, kind: clickup, instance: clickup, methods: [oauth]}
    - {port: forge, kind: github, instance: github, methods: [github_app_manifest, github_app_installation]}
    - {port: forge, kind: gitlab, instance: gitlab, methods: [oauth, gitlab_service_account]}
  instances:
    clickup:
      kind: clickup
      oauth:
        clientId: "ABC123"
        clientSecretEnv: PLOEG_CLICKUP_OAUTH_CLIENT_SECRET
        redirectUris: ["https://console.example.com/connections/callback"]
    github:
      kind: github
      url: https://github.com
    gitlab:
      kind: gitlab
      url: https://gitlab.example.com
      oauth:
        clientId: "gitlab-app-id"
        clientSecretEnv: PLOEG_GITLAB_OAUTH_CLIENT_SECRET
        redirectUris: ["https://console.example.com/connections/callback"]
        scopes: [api]
```

Every vendor URL comes from this file, never from a request. An instance with `oauth` needs an `https://` `url`, because the token and revoke URLs derived from it carry the client secret; `authorizeUrl` and `tokenUrl` must be https too. For an in-cluster instance reached deliberately over plain HTTP, set `allowInsecureHttp: true` on that instance to accept an `http://` `url`. An instance without `oauth` keeps accepting either scheme. The client secret is read from the environment variable `clientSecretEnv` names; seed it once per vendor. For GitHub, set `PLOEG_PUBLIC_WEBHOOK_BASE` to the HTTPS base vendors reach ploegd at: a manifest App's webhook goes to `<base>/webhooks/forge/github`, and its deliveries are verified with that App's own secret from the store.

## 2. Grant the consumer

In `PLOEG_OPERATOR_CONSUMERS`, give the consumer `"manageConnections": true` and its callbacks in `"connectionRedirectUris"` (exact HTTPS URLs, at most 10). An OAuth `redirectUri` must be in both this list and the instance's `redirectUris`.

## 3. What the consumer does

1. `POST /api/v1/operator/connection-flows` with `port`, `kind`, `instance`, `method` and `redirectUri`. The answer carries `flow.state` once and `next.authorizeUrl` (OAuth), `next.manifest` and `next.postUrl` (GitHub manifest) or `next.installUrl` (GitHub installation).
2. Send the person there. The vendor returns them to the consumer's callback with a code and the `state`; keep that page out of access logs and send it with `Referrer-Policy: no-referrer`.
3. `POST /api/v1/operator/connection-flows/complete` with `state` and `code` (or `installationId` and `setupAction` from GitHub's setup redirect, or `token`, with `group` for `gitlab_service_account`). A manifest completion answers with the new connection app and a follow-on installation flow.

### A GitLab service account

`gitlab_service_account` makes the GitLab connection that mints a project access token per Run ([ADR-0203](../adrs/0203-a-gitlab-forge-connection-is-a-group-service-account-that-mints-a-project-token-per-run.md)). The group's GitLab must offer service accounts (check the tier: GitLab gates them by plan), its top-level group must allow project access tokens, and gitlab.com allows those only on Premium or Ultimate. On gitlab.com the Owner must also be identity-verified to create a service account. An instance that caps the lifetime of access tokens must allow at least 91 days: when a writing Run settles, Ploeg rotates its token to an unused one that keeps the Run's user active for a day, because GitLab fails the running pipelines of a user without an active token. Under a shorter cap Ploeg deletes the token instead, and the merge request's CI fails with *The user who created this job is blocked*.

1. The person creates a personal access token with scope `api` and an expiry of one day, as an Owner of the top-level group. Nobody else ever sees it: the consumer relays it once.
2. `POST /api/v1/operator/connection-flows` with `port: forge`, `kind: gitlab`, `instance`, `method: gitlab_service_account` and an optional `label` or `id`; there is no `redirectUri` and no `next` step.
3. `POST /api/v1/operator/connection-flows/complete` with `state`, `token` and either `project`, the full path of the one project Ploeg may work in, or `group`, the full path of the group (a subgroup is allowed) whose projects Ploeg may work in.

With `project` every repository has its own account and its own token. GitLab lets a project's service account into no other project, so what one leaked token reaches is one repository, and the person needs to be only a Maintainer of the project. It needs GitLab 18.11 or later. The account is `ploeg-<project path or id>-<hash of the path>`. A repository uses one connection, so `connections.max` (100 by default) must cover them. A consumer that connects several repositories starts one flow for each and can send the same token: Ploeg tries to revoke a personal access token after the first, so for more than one repository send an OAuth access token with scope `api`, which GitLab does not let revoke itself this way, and withdraw it afterwards. The answer then carries `owner_token_not_revoked`, and the consumer owns that withdrawal.

When the project's CI includes files from another private project, or its jobs fetch from one with their job token, a pipeline works only for a user who can read that project too. Add `reads`, the full paths of those projects (50 at most), next to `project`. The account then belongs to the top-level group instead of the project, as a Maintainer of `project` and a Reporter of each project in `reads`, and is a member of nothing else. The token must then be of an Owner of the top-level group. Without `reads` Ploeg cannot start such a pipeline ([`PLOEG_START_CI`](../reference/configuration.md)) and asks a person to. A job Ploeg starts runs an agent's code with this account's reach, so name only what the CI needs. The answer repeats the list as `serviceAccount.reads`. Reconnect with a longer list when the CI starts to use another project; a project left out of a later list stays readable until someone removes the membership at GitLab.

With `group` one account reaches every project of the group.

For a group Ploeg then reuses or creates the service account `ploeg-<id or label>` in the top-level group (a name over 48 characters is cut and ends in a short hash of the whole name and the group, so two groups whose names start alike get their own accounts), makes it a Maintainer of `group` alone, creates its token with scopes `api` and `self_rotate` for 364 days (`connections.instances.<id>.serviceAccountTokenDays`, 2 to 365), keeps that token and a webhook signing token in the secret store only, probes the token as the service account, and revokes the Owner's token with `DELETE /api/v4/personal_access_tokens/self`, also when the flow fails. A failure part-way removes what the flow made: the token, the account when it created it, otherwise the membership it added. The answer carries the connection and `serviceAccount` (`username`, `group`, `topGroup`, `created`, `tokenExpiresAt`), never a token. When the Owner's token could not be revoked the connection is still made, the answer carries the warning `owner_token_not_revoked` and the audit log `connection.owner_token_not_revoked`: revoke it at GitLab. The hourly pass rotates the service account's token with itself when fewer than 30 days remain, or about half of its days when the token is made for less than 60. A new number of days applies to the next token; reconnect to have it at once. When GitLab does not rotate the token, for example because a group owner shortened the longest lifetime since, the token stays in use until it expires, `ploegd` logs `a connection's token was not renewed` with the date, and tries again every hour. Removing the connection revokes its token; the service account and its membership stay at GitLab and are named under `leftAtVendor`, because deleting them needs an Owner.

A release whose forges are all runtime connections needs no static forge block: with `targetRegistration.enabled` and a `port: forge` entry here, the chart runs the executor without `executor.<forge>.url` or any forge Secret, and a GitLab service account connection mints each Run's token, posts its card and takes its project's webhooks ([a release without a static forge](register-work-targets-at-runtime.md#a-release-without-a-static-forge)).

A `token` connection for GitLab takes a service account's token an administrator made by hand; it is accepted only for an instance without `oauth`, and it mints per Run when its probe finds `api` scope and Maintainer reach. Ploeg does not rotate or revoke a pasted token.

Read connections with `GET /api/v1/operator/tracker-connections` and `/forge-connections`, probe one with `POST .../{id}/probe`, reconnect by starting a flow with `connection: <id>` (a GitLab service account connection keeps its own account), and remove one with `DELETE .../{id}`. The full contract is in [the operator API schema](../contracts/operator-api.v1.schema.json).

### What people see in GitLab

The service account is called `Ploeg` and has Ploeg's mark as its picture. A Run that writes opens its merge request and commits as an account of its own with the same picture, named after the step, the agent and the Run: `Ploeg builder · Claude Code · run 273`. GitLab removes such an account 30 days after the Run's token ended and shows the Ghost User instead, so Ploeg's comments on the merge request name them too.

A connection of an earlier release gets the picture, and the name when its account belongs to one project, at the next hourly pass. The account of a group keeps its name until you connect again or an Owner of the group changes it.

### Keep GitLab from mailing Maintainers

GitLab mails the direct Maintainers and Owners of a project every night at 01:00 UTC about project access tokens that expire within 60 days. The token of a Run lives two days at most, so an agent that works at that hour causes the mail "Your resource access tokens will expire in 7 days or less", although nobody has to do anything. When a group makes GitLab notify inherited members too, they get it as well. Connecting, disconnecting and ordinary Runs mail nobody.

Set `connections.instances.<id>.runTokensWithoutMail: true` to stop it. Tokens then expire after 65 days. Ploeg still revokes them at the outcome, after a crash and when the connection goes, so the difference shows only when Ploeg itself stays away: a token whose revocation was lost then lives up to 65 days instead of two. The harness never holds that token.

### Stop everything at once

Remove the runtime targets that use the connection, then the connection. Before it revokes the connection's own credential, Ploeg revokes the token of every Run that is still working through it, so an agent loses the repository in the middle of its work. A token Ploeg could not revoke is named in `leftAtVendor` as `run_token` (`<project>/<token id>` at GitLab) and ends at its expiry. For GitLab an Owner then deletes the service account, which `leftAtVendor` names too.

When Ploeg itself cannot be trusted or reached, delete the service account at GitLab first: no new token can be minted from that moment. Then revoke the active tokens whose name starts with `Ploeg` and ends with a run number (it starts with `ploeg-run-` in earlier releases) under **Settings, Access tokens** of the projects; they end by themselves within 48 hours, or within 65 days with `runTokensWithoutMail`.

## Hand work over by assigning the connection's own account

A ClickUp connection's own account is how work is handed to Ploeg: there is nothing to switch on ([ADR-0207](../adrs/0207-a-tracker-connections-own-account-always-hands-work-over.md)). Connect it with a dedicated tracker member, never a person's own account, because assigning that account starts paid work. Other tracker kinds do not recognise such an assignment yet.

For a ClickUp connection:

- The account is the one the probe read through `GET /user`, by its immutable user id (the connection's `account.id`). A reconnect to another account is refused, so the agent never changes under a connection.
- Assigning that account to a task in a List bound ([ADR-0186](../adrs/0186-an-operator-consumer-binds-a-tracker-scope-to-a-team-at-runtime-and-static-routing-wins-on-conflict.md)) through this same connection admits the task to the binding's Team, through the same dedupe, routing, gates and budget as an assignment to a static agent. Removing the account withdraws it the same way.
- An assignment to anyone else on that List is ignored, unless it is another of Ploeg's own accounts ([ADR-0205](../adrs/0205-only-an-assignment-of-ploegs-own-tracker-account-hands-work-over.md)). A person assigning themselves or a colleague starts nothing.
- When ClickUp does not answer, rate-limits Ploeg or fails while Ploeg reads the assigned task, Ploeg keeps the delivery, answers 202 and tries again after 30 seconds, then each time twice as long, for half an hour. It does not refuse the delivery, because ClickUp suspends a webhook after 100 refused ones, and one person handing over a long List is enough for that. Only with 1,000 deliveries waiting it answers 503, and ClickUp delivers it again up to its own retry limit. While ClickUp refuses the connection's token, an assignment starts nothing and ClickUp does not deliver it again. After you reconnect, ploegd reads the assigned tasks again within 5 seconds and hands over the tickets assigned in the meantime ([assignments whose webhook was lost](../ops/board.md#assignments-whose-webhook-was-lost)).
- The account hands nothing over on a List any static route names, also when a binding for another Team routes it: static routing wins.
- Ploeg reads and writes a task in a List bound through a store-backed connection (mirror, comments, statuses, board reads) with that connection's token from the secret store, not with `PLOEG_CLICKUP_TOKEN`.
- Ploeg registers a missing List webhook with the connection's token, in the Workspace that holds the List, subscribed to `taskAssigneeUpdated` among the dispatch events. Its deliveries arrive on `/webhooks/tracker/clickup` and are verified with that webhook's own signing secret from the secret store; a delivery naming a webhook no live binding registered is refused like a bad signature. Without a static ClickUp tracker (no `PLOEG_CLICKUP_SECRET` or `PLOEG_CLICKUP_TOKEN`), ploegd still serves that route whenever `connections.allow` names a ClickUp tracker kind, and accepts only those deliveries. With a static ClickUp, static deliveries keep verifying with `PLOEG_CLICKUP_SECRET` and static routing wins.

## Check it

- `ploeg_connections{kind,state}` counts live connections. The chart's [PloegConnectionBroken](../ops/alerts.md#ploegconnectionbroken) alert fires on `invalid` and `token_missing`.
- When a vendor cannot be reached, the `503 vendor_unavailable` answer says why: no address in DNS, a refused connection, no answer in time, or a certificate Ploeg does not trust. ploegd logs the same reason as `connection vendor unavailable`, also when the hourly pass meets it.
- The audit log holds `connection.*` and `connection_app.*` events with the proven person as actor.
- When a forge or tracker answers 401 to a connection Ploeg is using, for a Run's credential, a merge request read or a write-back, Ploeg probes that connection at once, at most every 30 seconds. One whose token was revoked turns `invalid` within seconds; a refusal the probe does not confirm changes nothing. ploegd logs it as `the vendor refused a connection's credential while Ploeg was using it`.
- Work on the repositories of an `invalid` forge connection waits. The Run that met the broken connection fails as an infrastructure failure that names it, and no new Run starts and no attempt is spent until the connection works again. The repositories return with the connection, and the waiting work goes on at the next sweep, so nobody restarts a Work Item after a reconnect, however long the outage took. A ticket assigned in that time is admitted and waits too.
- An hourly pass probes every connection, refreshes expiring GitLab and Forgejo OAuth tokens, rotates a GitLab service account's token in its last 30 days (a token of less than 60 days about halfway) and deletes store paths nothing references.
