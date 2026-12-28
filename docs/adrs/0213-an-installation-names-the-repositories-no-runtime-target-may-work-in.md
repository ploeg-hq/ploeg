---
status: proposed
date: 2026-12-28
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-06-30
---

# An installation names the repositories no runtime target may work in

## Context and Problem Statement

One GitLab connection can cover a whole group: its service account is a Maintainer of every project in the group and mints a token for one project per Run ([ADR-0203](0203-a-gitlab-forge-connection-is-a-group-service-account-that-mints-a-project-token-per-run.md)). A person then registers a repository without connecting anything again ([ADR-0193](0193-a-proven-operator-registers-a-work-target-at-runtime-only-for-a-repository-ploegs-forge-connection-was-granted.md)). That is the easiest way to run an installation, and it makes every repository of the group a possible target, including the one that deploys the cluster Ploeg runs in. An agent's merge request there could change Ploeg itself. How does an installation keep such a repository out while the group stays connected once?

## Decision Drivers

* The rule must hold for every person and every consumer, whatever their rights at the forge or in the consumer.
* It must be reviewed like the rest of the installation, and nobody can switch it off from a screen.
* It must also stop a target registered before the rule was written.
* Connecting stays one approval for the whole group.

## Considered Options

* Name the excluded repositories in ploegd's configuration, checked at registration and at the claim
* Leave the repository out at the forge, by connecting the groups beside it
* Let the consumer hide the repository

## Decision Outcome

Chosen option: "name the excluded repositories in ploegd's configuration", because it is the only one that holds for every caller and keeps one connection.

* `targetRegistration.exclude` lists full paths, or a path and `/*` for everything under it, compared without case.
* An excluded repository is left out of a connection's repository list and refused at the dry run, the registration and a change with `422 repository_excluded`.
* A target that already names it becomes `invalid` with reason `excluded`. The claim checks the list itself, before anything is minted, so a stale row never gets a credential, and Ploeg does not act on the repository with the connection's own token.
* When the entry goes, the hourly pass restores the target.
* `targets` in the same file are not affected: an operator wrote both.

### Consequences

* Good, because one approval covers a group without making its most sensitive repository a target.
* Good, because the list is in the reviewed configuration, beside the connections it limits.
* Bad, because the service account can still reach the repository at the forge. Ploeg holds that token, no Run does. An installation that must rule this out connects the groups beside the repository, which the how-to says.
* Bad, because an entry names a path. A renamed repository is no longer excluded, so the how-to advises excluding a group. A registered target that is renamed is `repository_moved` and gets no Run either way.

### Confirmation

* `go test ./pkg/config/` checks what an entry matches and which entries are refused.
* `go test ./pkg/httpapi/ -run TestAnExcludedRepository` checks the list, the registration, the change, the claim before and after the rebuild, and the restoration.
* `go test ./internal/compat/` checks that the schema change is additive.

## Pros and Cons of the Options

### Leave the repository out at the forge

* Good, because Ploeg's account cannot reach it at all.
* Bad, because it needs a connection for each group beside it, and a repository directly in the top-level group cannot be left out.

### Let the consumer hide the repository

* Good, because Ploeg does not change.
* Bad, because another consumer, or the same one with a defect, can still register it.

## Re-evaluation triggers

* GitLab lets a group service account be limited to named projects, so the forge can hold the rule.
* An installation asks for the opposite, a list of the only repositories allowed.
* A renamed repository slips past an entry.

## More Information

* Related: [ADR-0184](0184-tracker-and-forge-connection-secrets-live-in-a-secret-store-ploeg-writes-itself-and-no-person-handles-them.md) (where the group's token lives), [ADR-0192](0192-a-runs-forge-is-resolved-from-its-work-target-and-the-claim-carries-the-forge-and-a-credential-minted-for-that-run.md) (what a Run is given).
