# Credentials

Every secret that Ploeg's GitHub Actions workflows read has one section here. It says what stops without the secret, who can replace it, when it ends and how to replace it. No value is ever in this repository. The credentials that a running installation uses are described in [credential flow of a Run](../security/credential-flow.md) instead.

Two checks keep the page true. `scripts/check-credentials.sh listed`, part of `mise run verify`, fails when a workflow reads a secret that has no section, when a section names a secret that no workflow reads, or when a section misses a line. The weekly [credentials workflow](../../.github/workflows/credentials.yml) opens the issue "Credentials need attention" from 30 days before an end date, and while an end date is `unknown`. `never` means the provider gives the value no end date, and `not set` means nobody has set this optional secret.

Before you add a secret, use the first of these that works:

1. **No secret.** The workflow proves who it is through GitHub's OIDC, as [signing](ci-and-infra.md#credentials-and-signing) already does.
2. **A GitHub App of the organisation**, whose installation token lives one hour.
3. **A stored secret**, with the narrowest permissions and an end date.

Never use a token that belongs to a person's own account. `RELEASE_CONSUMER_TOKEN_FORGEJO` does not meet this yet.

What the project holds besides these secrets is in [GOVERNANCE.md](../../GOVERNANCE.md#what-the-project-holds).

## Replace a secret

1. Make the new value at the provider the section names, with the permissions it names. Give it an end date of at most one year from today when the provider allows one.
2. Set it with the section's `gh secret set` command. The command asks for the value, so the value never reaches your shell history.
3. Run the section's check, and wait until it is green.
4. Revoke the old value at the provider.
5. Change the section's **Ends** line in a pull request: the new date, or `never` when the provider gives none.

After a leak, revoke the old value first, and accept that its job fails until step 3.

## The secrets

### `RENOVATE_APP_ID`

- **For:** naming the GitHub App `ploeg-hq-renovate`, which `renovate.yml` and `agent-image-pins.yml` sign in as. It is an identifier and gives no access.
- **Without it:** no dependency update and no new OpenHands or goose release is proposed, and both workflows open an issue.
- **Issued by:** GitHub, on the App's settings page in the `ploeg-hq` organisation.
- **Who can replace it:** an owner of `ploeg-hq`. One person today.
- **Ends:** never
- **Set it:** `gh secret set RENOVATE_APP_ID --repo ploeg-hq/ploeg`
- **Check it:** `gh workflow run renovate.yml --repo ploeg-hq/ploeg --ref development`

### `RENOVATE_APP_PRIVATE_KEY`

- **For:** signing in as that App. The workflows trade it for a token that reaches this repository only and lives one hour.
- **Without it:** the same updates stop as without `RENOVATE_APP_ID`.
- **Issued by:** GitHub, under Private keys on the App's settings page. GitHub gives an App key no end date, so replace it every January with the yearly check in GOVERNANCE.md.
- **Who can replace it:** an owner of `ploeg-hq`. One person today.
- **Ends:** never
- **Set it:** `gh secret set RENOVATE_APP_PRIVATE_KEY --repo ploeg-hq/ploeg < key.pem`, with the file GitHub downloaded. Delete the file afterwards.
- **Check it:** `gh workflow run renovate.yml --repo ploeg-hq/ploeg --ref development`

### `RELEASE_CONSUMER_GITHUB_APP_ID`

- **For:** naming the GitHub App that opens the update pull request at a [consumer on GitHub](release-versioning.md#consumer-pull-requests). It is an identifier and gives no access.
- **Without it:** no consumer on GitHub gets a pull request for a new candidate. Releases are unaffected.
- **Issued by:** GitHub, on the App's settings page in the consumer's organisation.
- **Who can replace it:** an owner of `ploeg-hq`, with the ID from an owner of the consumer's organisation.
- **Ends:** never
- **Set it:** `gh secret set RELEASE_CONSUMER_GITHUB_APP_ID --repo ploeg-hq/ploeg`
- **Check it:** `gh workflow run release-consumers.yml --repo ploeg-hq/ploeg --ref development -f tag=<newest release tag>`

### `RELEASE_CONSUMER_GITHUB_APP_PRIVATE_KEY`

- **For:** signing in as that App. Each job trades it for a token that reaches one consumer repository and lives one hour.
- **Without it:** the same pull requests stop as without `RELEASE_CONSUMER_GITHUB_APP_ID`.
- **Issued by:** GitHub, under Private keys on the App's settings page. The consumer owns the App, so only the consumer can make or revoke a key.
- **Who can replace it:** an owner of `ploeg-hq`, with a key from an owner of the consumer's organisation.
- **Ends:** never
- **Set it:** `gh secret set RELEASE_CONSUMER_GITHUB_APP_PRIVATE_KEY --repo ploeg-hq/ploeg < key.pem`, with the file GitHub downloaded. Delete the file afterwards.
- **Check it:** `gh workflow run release-consumers.yml --repo ploeg-hq/ploeg --ref development -f tag=<newest release tag>`

### `RELEASE_CONSUMER_TOKEN_FORGEJO`

- **For:** opening the update pull request at a [consumer on Forgejo](release-versioning.md#consumer-pull-requests).
- **Without it:** no consumer on Forgejo gets a pull request for a new candidate. Releases are unaffected.
- **Issued by:** the consumer's Forgejo, as an access token with the scopes `write:repository`, `write:issue` and `read:user`. Make it for a bot user that can write to the consumer repositories only, never for a person.
- **Who can replace it:** an owner of `ploeg-hq`, with a token from an administrator of that Forgejo.
- **Ends:** unknown
- **Set it:** `gh secret set RELEASE_CONSUMER_TOKEN_FORGEJO --repo ploeg-hq/ploeg`
- **Check it:** `gh workflow run release-consumers.yml --repo ploeg-hq/ploeg --ref development -f tag=<newest release tag>`
