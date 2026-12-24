---
type: how-to
audience: [operator, contributor]
owner: ploeg
last_verified: 2026-12-24
verified_by: "Ran go test ./cmd/ploegd/ -run TestQualificationAClickUpTicketBecomesAGitLabMergeRequest against the stand-ins; read cmd/ploegd/qualify_clickup_gitlab_test.go and qualify_clickup_gitlab_steps_test.go. The live run itself has not been done yet (#511)."
---

# Qualify ClickUp with GitLab

Use this to prove that a ticket in a real ClickUp List becomes a merge request in a real GitLab project through Ploeg, and that the failure cases end safely. [Issue #511](https://github.com/ploeg-hq/ploeg/issues/511) says what "qualified" means for this pair.

One scenario runs in two places. CI runs it on every pull request against a stand-in ClickUp and a stand-in GitLab (`TestQualificationAClickUpTicketBecomesAGitLabMergeRequest`). This guide runs the same steps and the same assertions against the live services (`TestQualificationLiveClickUpWithGitLab`), which is skipped unless `PLOEG_PAIR_E2E=1`.

The scenario starts `ploegd` with an embedded PostgreSQL, runs the real worker with a scripted agent, and calls no model, so it spends nothing on inference. The secret store is in memory and is gone when the test ends. It:

1. connects ClickUp with a member's token, and GitLab through a [service account](let-operators-connect-trackers-and-forges.md#a-gitlab-service-account) made from an Owner's token;
2. connects a second group whose connection name starts alike, and checks it gets its own service account;
3. checks that a List and a project outside the accounts' reach are refused;
4. registers the project and binds the List, which registers both webhooks;
5. assigns a ticket to the Ploeg member, delivers a merge request, checks the comment and status on the ticket, merges, and checks the ticket closes;
6. gives Ploeg a refused ClickUp token, checks no work starts, reconnects and delivers;
7. revokes the service account's own GitLab token, checks nothing is pushed, reconnects to the same service account and delivers;
8. checks a person below Owner cannot connect the group;
9. removes everything it connected, and checks no webhook is left and no token was shown in a log, an answer, a ticket or a merge request.

In every Run it also checks that the agent holds only a placeholder, that the Run's token is a Developer's, expires within two days and cannot read another project, and that it stops working once the Run settles.

## What you need

Use accounts, a List and projects made for this. The run changes ticket statuses, merges a merge request and revokes every GitLab token you give it.

**ClickUp**

| Thing | Requirement |
| --- | --- |
| Ploeg's member | A Workspace member of its own, never a person's account |
| A person | Another member, who creates and assigns the tickets |
| A List | Both can edit it. It has the statuses `in review` and `complete`, or name others in the settings below |
| An unseen List | The person can open it, Ploeg's member cannot |
| Two personal API tokens | One of each member: avatar, *Settings*, *Apps*, *API Token* |

**GitLab**

| Thing | Requirement |
| --- | --- |
| A top-level group | On gitlab.com it needs Premium or Ultimate, because project access tokens do; self-managed has them on every tier. Creating project access tokens is allowed in the group's settings |
| A project in a group below it | At least one commit on the default branch, no required approval or pipeline, and `agent/*` not protected |
| A second group below it | May be empty |
| An outside project | Private, in neither group |
| An Owner | Of the top-level group, identity-verified on gitlab.com. Three personal access tokens, scope `api`, expiring tomorrow. Each is used once |
| A reviewer | A Maintainer of the project's group who is not an Owner of the top-level group. One personal access token, scope `api`, expiring tomorrow |

**Your machine**

- Go through `mise` and `git`. Run as a normal user: PostgreSQL refuses to start as root.
- An HTTPS address that reaches `127.0.0.1:18080`, for the webhooks, such as a tunnel or a reverse proxy with a public certificate. The test serves only `/webhooks/` there and answers 404 to everything else.

## Store the tokens

Each person puts their own token in a file, so no token reaches a command line, a chat or the shell history:

```sh
umask 077 && mkdir -p ~/ploeg-pair && cd ~/ploeg-pair
read -rs T && printf '%s\n' "$T" > clickup-member; unset T
read -rs T && printf '%s\n' "$T" > clickup-person; unset T
read -rs T && printf '%s\n' "$T" > gitlab-reviewer; unset T
for _ in 1 2 3; do read -rs T && printf '%s\n' "$T" >> gitlab-owners; done; unset T
```

## Run it

In a checkout of the commit you are qualifying:

```sh
export PLOEG_PAIR_E2E=1
export PLOEG_PAIR_E2E_PUBLIC_URL=https://ploeg-pair.example.com
export PLOEG_PAIR_E2E_CLICKUP_MEMBER_TOKEN_FILE=~/ploeg-pair/clickup-member
export PLOEG_PAIR_E2E_CLICKUP_PERSON_TOKEN_FILE=~/ploeg-pair/clickup-person
export PLOEG_PAIR_E2E_CLICKUP_LIST=901000000001
export PLOEG_PAIR_E2E_CLICKUP_UNSEEN_LIST=901000000002
export PLOEG_PAIR_E2E_GITLAB_OWNER_TOKENS_FILE=~/ploeg-pair/gitlab-owners
export PLOEG_PAIR_E2E_GITLAB_REVIEWER_TOKEN_FILE=~/ploeg-pair/gitlab-reviewer
export PLOEG_PAIR_E2E_GITLAB_PROJECT=example/qualification/app
export PLOEG_PAIR_E2E_GITLAB_TWIN_GROUP=example/qualification-twin
export PLOEG_PAIR_E2E_GITLAB_OUTSIDE_PROJECT=example/outside
mise exec -- go test ./cmd/ploegd/ -run TestQualificationLiveClickUpWithGitLab -count=1 -v -timeout 60m
```

The group Ploeg connects is the one that holds `PLOEG_PAIR_E2E_GITLAB_PROJECT`. A List's id is the number after `/li/` in its URL.

| Optional setting | Default |
| --- | --- |
| `PLOEG_PAIR_E2E_LISTEN` | `127.0.0.1:18080`, where the public address must lead |
| `PLOEG_PAIR_E2E_CLICKUP_REVIEW_STATUS` | `in review` |
| `PLOEG_PAIR_E2E_CLICKUP_DONE_STATUS` | `complete` |
| `PLOEG_PAIR_E2E_GITLAB_URL` | `https://gitlab.com` |

It stops at the first failing step, prints the log with every token replaced, and removes the binding, the target and the connections it made. A step waits up to five minutes for ClickUp or GitLab.

## Clean up

- `rm -r ~/ploeg-pair`, and regenerate both ClickUp tokens: a ClickUp personal token does not expire. Ploeg revoked the GitLab tokens it used; revoke any that is left after a failed run.
- An Owner deletes the two service accounts named `ploeg-ploeg-qualification-…`. Ploeg cannot, because that needs an Owner.
- Delete the tickets named *Qualification: …* and the branches `agent/CU-…`.

## Record it

A pass counts once it is written down. Add `docs/research/YYYY-MM-DD-clickup-gitlab-qualification.md` with the Ploeg commit, the GitLab version and tier, the ClickUp plan, the settings above without their values and the `--- PASS` lines of every step. Name no customer, host, id or person. Then point `tracker-clickup` in `docs/reference/support-matrix.yaml` at the record as `qualified-live`. GitLab stays outside [profile P1](../security/threat-model.md#what-the-profile-excludes) until F-31 is closed there.

## When a step fails

| Symptom | Cause | Fix |
| --- | --- | --- |
| `the live qualification needs …` | A setting or token file is missing | Set what it names |
| *connects GitLab* ends in `probe_failed` | The token is no top-level Owner's, the Owner is not identity-verified, or the tier has no service accounts | Read the failed check in the message |
| *binds the List* is not `active` | ClickUp refused the webhook, or the public address is not HTTPS | Open the public address: it must answer 404 from the test |
| *no Run delivered the ticket* | GitLab refused to mint a project access token | Check the tier and the group's setting for project access tokens |
| *GitLab does not merge* | The project requires an approval or a pipeline | Turn that off for the qualification project |
| *the ticket does not show the result* | The List has no status with that name | Add it, or set the status settings above |
