---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-12-24
verified_by: "Gave Forgejo 15.0 another host name under a running installation (chart 0.2.0-rc.181, kind cluster) on 2026-12-24, with a Run in progress and three pull requests open"
---

# Move the forge to another address

**Symptom:** Your Forgejo or GitLab gets another host name, port or protocol. The repositories, accounts and tokens stay the same.

**Goal:** Ploeg reads and writes at the new address, and the pull requests that were open before the move still settle.

Ploeg stores the owner, name and number of a pull request, so it finds open ones again at the new address. It also stores the link the forge gave at the time, and that link keeps the old address.

## 1. Keep the old address working for a while

Let the old host name redirect to the new one until the pull requests opened before the move are merged or closed. People open those links from the tracker, from Ploeg's comments and from an operator consumer. Without the redirect they are dead, and the pull request is only found through the forge itself.

## 2. Let the Runs in progress finish

[Drain the workers](drain-workers.md), steps 1 to 3. Without a drain, a Run in progress ends when it can no longer reach the forge. Its Work Item then stops with a failure reason, and the commits the Run already pushed stay on its branch. Start the Work Item again after the move.

## 3. Point Ploeg at the new address

1. Set `executor.forgejo.url`, and `publicUrl` where you use it. For GitLab these are `executor.gitlab.url` and `publicUrl`.
2. Set `networkPolicy.forge.peers` and `port` when you gave them yourself. The chart derives them from the URL otherwise.
3. Change the address in `config.connections.instances` and `networkPolicy.runtimeForgeUrls` when people connect this forge on a screen. This step was not part of the check named above: connect a test repository before you rely on it.
4. Upgrade the release with `helm upgrade --wait`. With Forgejo, the new `ploegd` stops with `read the forge version` when it cannot reach the forge at the new address, and the old one keeps serving meanwhile.
5. After a drain, [resume the workers](drain-workers.md#6-resume).

The webhook on the forge needs no change, because it holds Ploeg's address and not the forge's.

An operator consumer that clones repositories itself has its own setting for the address. In Unfold that is `workspaceGitRewrites`.

## Verify

1. The log of `ploegd` holds no `pull request state unavailable` for a repository that exists.
2. Merge a pull request that was open before the move. Its Work Item becomes `done` at once through the webhook, or within ten minutes without it.
3. Assign a ticket. Its pull request has a link with the new address.

## Symptom, cause, fix

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| A Work Item stopped during the move, and its summary says that Ploeg could not confirm what the writer delivered | The Run finished while the forge did not answer at the old address | Start the Work Item again |
| The new `ploegd` keeps restarting with `read the forge version` | The new address is wrong, or a network policy blocks it | Correct step 3, or restore the old address |
| Links to older pull requests are dead | The old host name no longer redirects | Step 1 |
| Merged pull requests settle only after ten minutes | The forge's webhook does not reach Ploeg | Look at the deliveries of the webhook in the forge |
