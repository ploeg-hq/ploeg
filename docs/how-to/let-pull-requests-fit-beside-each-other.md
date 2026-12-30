# Let pull requests fit beside each other

Two agents that work on the same files each deliver a pull request that is fine by itself, and the second one conflicts once the first is merged. With this setting Ploeg finds that out before review, and the agent changes its own work so that both can be merged ([ADR-0226](../adrs/0226-a-writing-run-fits-its-pull-request-beside-the-others-that-are-open-before-review.md), proposed).

Read [Before you start](index.md#before-you-start) for names and the database session.

## Turn it on for one Team

Set it in the Team's part of the ploegd file (chart value `config.teams`):

```yaml
teams:
  silver:
    fitOpenPullRequests: true
    forgeFollowUps:
      rebaseOnConflict: true
```

ploegd logs `teams that fit their pull requests beside the others open` with their number at its start. It works on Forgejo, GitHub and GitLab. The Team's Runs need no other rights: the worker reads the other branches with the credential it already has.

Keep `rebaseOnConflict` on beside it. It takes in a pull request that was merged, which is what the second of two conflicting ones needs after the first.

## What changes

* The agent reads in its prompt which pull requests are open on the same base branch and which files they change.
* When it changes one of those files, it is shown how the other changed it.
* When its work conflicts with one of them, it gets one further turn to change its own work. It never touches the other pull request.
* A conflict that is left does not hold the work back. The pull request goes to review with a part "Ploeg fit beside other open pull requests" that says which one to merge first: the oldest, and never a draft.

Every open pull request in the repository counts, a person's too. One from a fork, and another version of the same task, does not.

## Check that it works

Look at the log of a writing Run's worker:

* `read the open pull requests beside this Run's`: how many it read of how many are open.
* `the change conflicts with open pull requests; the agent gets one more turn`: a conflict was found and given to the agent.
* `merged the delivered head on trial with the open pull requests`: the result, with `conflicting` and `untried`.

`pullRequest.fit` in the operator API holds the same result ([contract](../contracts/README.md#which-pull-request-goes-first)), with the pull requests its agent got a further turn for in `asked`. The Work Item's events show it as `pull_request.fit_tried`.

To see whether it helps, compare what was solved before review with what still conflicts after it: `ploeg_pull_request_fits_total` and `ploeg_pull_request_conflicts_total`, or `fits` in the operator API's `/summary` ([how to read them](../ops/alerts.md#how-often-pull-requests-get-in-each-others-way)). Note the second number before you turn this on.

## What it does not do

* It compares text. Two changes that merge can still break each other, so keep the merge queue or CI on the merged result.
* It takes two pull requests at a time. Three that fit in pairs can still conflict together.
* It keeps no agent waiting. When you know that one task has to follow another, set "waiting on" in the tracker, and Ploeg starts the second when the first is done.
* `exec` and `openhands` take no further turn, and a Claude environment session gets none of this. The first two still get the result on the pull request.
