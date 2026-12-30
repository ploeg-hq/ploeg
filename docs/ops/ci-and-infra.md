# CI and infrastructure

[GitHub Actions](../../.github/workflows/ci.yml) runs the standalone Go, PostgreSQL-backed tests, Helm positive and negative fixtures, golden renders, license, brand, OpenSpec and documentation checks on public Ubuntu runners. Pull-request jobs have read-only repository permission and need no private estate credentials. `development` takes changes only through a merge queue that runs CI, image security, CodeQL and both drills again on the pull request combined with the trunk; `ci-gate` and `image-security-gate` sum up their workflows for the ruleset, and `verify` runs [check-migration-order.sh](../../scripts/check-migration-order.sh) against the base ([ADR 0202](../adrs/0202-development-merges-through-a-merge-queue-that-requires-gate-checks-with-no-bypass.md)).

The PostgreSQL-backed tests start a server through [embedded-postgres](https://github.com/fergusstrange/embedded-postgres), which downloads its PostgreSQL binaries from Maven Central when `~/.embedded-postgres-go` lacks them. The library reports any response other than 200 as `no version found matching <version>`, even for a version that exists, so one failed download used to fail a run and could block a release. Every job that starts it (CI `verify`, the release workflow's gates, the restore drill and the upgrade drill) first runs the [embedded PostgreSQL action](../../.github/actions/embedded-postgres/action.yml). It reads the library version from `go.sum` and the library's default PostgreSQL version from its source, and restores the binaries from the GitHub Actions cache under both. On a miss it downloads them with `curl --retry`, checks Maven Central's SHA-256 and places them where the library looks, so the tests never download them themselves. Only a run on `development` saves the cache, which since CI no longer runs on a push to `development` means the release gates of a candidate. Pull requests, tags and other branches can read `development`'s cache, the default branch, but `development` cannot read theirs. A Renovate bump of the library therefore downloads once on its pull request and caches on its merge. If the library changes how it declares its default version, the action fails and names itself.

The [release workflow](../../.github/workflows/release.yml) alone publishes independent Ploeg artifacts using its repository-scoped token; the [release candidate workflow](../../.github/workflows/release-candidate.yml) cuts each candidate and calls it. [Release instructions](release-versioning.md) describe gates, version policy and recovery. Forgejo is a pull mirror, with no Ploeg release authority. Optional estate integration checks belong to a consumer or the deployment repository.

A passing standalone job does not qualify real gateways, model spend or production clusters. Cross-service tests belong to each consumer, against the Ploeg release it pins; live Kubernetes and inference qualification remain explicit opt-in work.

## Forgejo pull mirror

1. Sign in to Forgejo and choose **New Migration**, then the Git source migration form.
2. Source: `https://github.com/ploeg-hq/ploeg.git`.
3. Choose the intended Forgejo owner and an unused destination name. If `webgrip/ploeg` exists, preserve/archive it under a historical name before reusing that location. Do not overwrite an uninspected repository.
4. Enable **This repository will be a mirror** and choose a periodic sync interval. Public source reads need no GitHub write token.
5. Start migration and compare the `main` and release-tag SHAs on both forges. Repeat after the next upstream change.
6. Point contributor links to GitHub. Do not accept development pushes or run another publisher on the mirror.

A pull mirror copies Git refs and objects, not the complete issues, reviews, release assets or package registry. Back those up separately. [Forgejo mirror documentation](https://forgejo.org/docs/latest/user/repo-mirror/) explains the migration-only setup.

## Deployment infrastructure

Existing WebGrip desired state remains in [homelab-cluster](https://forgejo.webgrip.dev/webgrip/homelab-cluster). This repository cut does not change production pins, network policies or secrets.

## Vulnerability and static analysis gates

- [image-security.yml](../../.github/workflows/image-security.yml) builds every image listed in [images.yaml](../../ops/security/images.yaml) and runs the [CVE gate](../../ops/vex/README.md) on it. It also runs the gate's self-test and `govulncheck ./...`. It runs on pull requests, on pushes and daily, and fails on any Critical or High finding that no reviewed OpenVEX statement covers, and on any reachable Go vulnerability. Its `arm64-build` job builds each image that lists `linux/arm64` on GitHub's arm64 runner, so an arm64 build failure shows before a release.
- [codeql.yml](../../.github/workflows/codeql.yml) runs CodeQL for Go with `security-extended` and fails on a result of security severity 7.0 or more that [codeql-accepted.yaml](../../ops/security/codeql-accepted.yaml) does not accept with a written reason. Pull requests are judged on changed lines, pushes on the whole tree. [codeql-config.yml](../../.github/codeql/codeql-config.yml) leaves out `go/log-injection`, because every logger is an escaping `log/slog` handler, which a test in `internal/codeqlgate` enforces.
- [scorecard.yml](../../.github/workflows/scorecard.yml) publishes the OpenSSF Scorecard of `development`.
- The release runs the same CVE gate against each pushed digest before tagging or signing it ([ADR 0145](../adrs/0145-a-release-publishes-no-image-over-its-cve-budget-and-attaches-signed-openvex-to-every-digest.md)).

Grype and govulncheck are pinned in `mise.toml`. Grype's database is downloaded fresh on each run, verified by hash, and must be under 120 hours old. When the update check fails, the gate gives no verdict and the job fails.

## Pinned tools

mise installs a tool only as [`mise.lock`](../../mise.lock) records it (`tool_config.locked` in `mise.toml`), so after a version change in `mise.toml` run `mise lock <tool>` and commit the lock, and for an npm tool the graph under `.mise/locks`. The images the release pulls by itself (BuildKit, its SBOM scanner and the QEMU installer) are pinned by digest in [`scripts/release.sh`](../../scripts/release.sh) and [`release.yml`](../../.github/workflows/release.yml). A new `embedded-postgres` version needs the checksum of its binaries in [`binaries.sha256`](../../.github/actions/embedded-postgres/binaries.sha256); CI names the missing file. [`scripts/check-release-tooling.py`](../../scripts/check-release-tooling.py), run by `mise run verify`, fails on a tool, image or package without a recorded checksum.

## Dependency updates

Renovate proposes updates from [`renovate.json5`](../../renovate.json5). It runs in this repository's own GitHub Actions: [renovate.yml](../../.github/workflows/renovate.yml) runs the digest-pinned `ghcr.io/renovatebot/renovate` full image every 30 minutes through `renovatebot/github-action`, with an installation token that reaches this repository only, minted from the Renovate GitHub App (`ploeg-hq-renovate`, repository secrets `RENOVATE_APP_ID` and `RENOVATE_APP_PRIVATE_KEY`), separate from the App that manages rulesets and settings. The runner's own settings, including the commands `postUpgradeTasks` may run (`allowedCommands`), are in [.github/renovate-runner.json](../../.github/renovate-runner.json). A scheduled run that fails opens the issue "Renovate failed on the schedule" once, so a missing or revoked App key is seen instead of leaving updates silently stopped. The file holds the whole policy and extends only Renovate's built-in presets:

- A pull request opens as soon as Renovate pushes its branch (`prCreation: immediate`). CI runs on pull requests, in the merge queue and on pushes to `main`, never on a `renovate/*` branch, so waiting for branch checks would leave an update as a bare branch.
- Security fixes, from OSV and from GitHub's Dependabot alerts when they are on, open at once and merge themselves when `verify` is green.
- Minor, patch, digest and pin updates share the branch `renovate/all-non-major` and merge themselves when `verify` is green, after a soak of three days for a minor and one day for a patch. Indirect Go modules are included.
- What the agent images carry besides the agents (`ops/docker/agent-runner/**`, `ops/claude-runner/**`) shares the branch `renovate/agent-image` under the same soak and merges itself. It is apart from the rest because one dependency that fails to update holds its whole branch back: up to 2026-12-30 `renovate/all-non-major` never became a pull request, and 21 libraries under OpenHands had fallen behind.
- Updates of the release toolchain in [`scripts/release-config`](../../scripts/release-config/package.json) share one pull request, which a person merges.
- Majors, Go toolchain minors and the DinD image in `values.yaml` wait for a tick on the Dependency Dashboard issue. A `values.yaml` image changes the golden renders, so run `scripts/helm-golden.sh update` on its branch.
- `@opencode/cli`, `@qwen-code/qwen-code`, Pi, pi-acp, codex-acp and Hermes in the agent image each get their own pull request that waits for a person, because a new agent version changes what runs inside every Run on that harness. A security fix for one still merges itself once the required checks, which run that version ([attack drill](attack-drill.md)), are green.
- The release [the quickstart](../quickstart.md) pins gets a pull request for every published candidate, on the branch `renovate/quickstart-release`, which also moves the support matrix row that names it. Renovate puts it in the merge queue itself once every check on it is green, the Quickstart workflow included. GitHub auto-merge would not wait for that workflow, because it is not a required check, so `platformAutomerge` is off for this pull request. When the quickstart fails on a new release the pin stays where it is and the pull request stays open. Its commits are `docs(...)`, which cut no candidate; a releasable type would make every pin publish the next release to pin. Move the pin by hand when Renovate does not run: change it on the page and in [support-matrix.yaml](../reference/support-matrix.yaml), then run `mise run support-matrix`.
- Ploeg's own images and the chart version belong to the release train and are never proposed. Paired pins (`CLAUDE_CODE_VERSION`, `GOOSE_VERSION` with their checksums, and the agent image's `OPENHANDS_VERSION` with its constraints file) are not managed by Renovate, which cannot update the checksum or the constraints with them. For the agent image, the [Agent image pins workflow](../../.github/workflows/agent-image-pins.yml) raises `OPENHANDS_VERSION` and `GOOSE_VERSION` instead and opens a pull request through the Renovate GitHub App (`RENOVATE_APP_ID`, `RENOVATE_APP_PRIVATE_KEY`), with a token for this repository only. Without those secrets the workflow fails instead of passing with nothing done, and a scheduled failure opens or comments on the issue "Agent image pins failed on the schedule". It is not the release consumer App: that App belongs to a consumer and is installed on the consumer's repositories, not on this one, so a token for `ploeg-hq/ploeg` from it is refused. Renovate does update every line of the agent image's `openhands-overrides.txt`. A Dockerfile `ARG` with a `# renovate:` line above it, such as the agent image's `PYYAML_VERSION`, is.

The `toolchain` line in `go.mod` decides which Go builds every shipped binary. The official `golang` images set `GOTOOLCHAIN=local`, which ignores that line, so on 2026-10-24 `ploegd:0.2.0-rc.50` shipped go1.27.1 while `go.mod` named go1.27.3, with three Critical and 24 High standard-library findings. The image builders now set `GOTOOLCHAIN=auto`: a builder older than `go.mod` downloads the named toolchain, checksum-verified against the Go checksum database. CI runs [`check-go-toolchain.sh`](../../scripts/check-go-toolchain.sh) on each built image, and it fails when any Go binary in it is older than `go.mod`'s toolchain. Bump `go.mod`'s toolchain, the builder tag and `mise.toml` together.

Dependency bumps are releasable commits and cut a candidate. Actions and the release configuration land as `ci(...)`, which do not. Setup and the App's permissions: homelab-cluster `docs/techdocs/docs/runbooks/github-app-ploeg-hq.md`.

## Forge webhooks

`POST /webhooks/forge/forgejo` and `POST /webhooks/forge/gitlab` act only when two things are in place:

1. **A webhook secret.** Set `executor.forgejo.webhookSecret` (`PLOEG_FORGEJO_SECRET`) or `executor.gitlab.webhookSecret` (`PLOEG_GITLAB_SECRET`) and give the forge's webhook the same value. Without it ploegd rejects every delivery and logs a warning at start ([configuration](../reference/configuration.md)).
2. **A network path from the forge to ploegd on port 8080.** Both the forge's egress policy and ploegd's ingress policy must allow it.

Until both hold, merges still reach Ploeg through the periodic pull request reconcile, but a person's review and a failed check do not.

On 2026-09-27, homelab-cluster's `kubernetes/apps/forgejo/networkpolicy.yaml` allowed Forgejo egress to the `ploeg` namespace on 8080, but `kubernetes/apps/ploeg/ploeg/app/networkpolicy.yaml` admitted no traffic from the `forgejo` namespace, and the Ploeg HelmRelease set no webhook secret. Forgejo webhooks therefore did not reach Ploeg in that deployment. Wiring them is a change to homelab-cluster: an ingress rule, a secret and the webhook registration.

## Credentials and signing

GitHub publication uses the workflow's short-lived repository token. The long-lived credentials are the ones that open consumer pull requests after a candidate ([releases](release-versioning.md#consumer-pull-requests)): `RELEASE_CONSUMER_TOKEN_FORGEJO` for a Forgejo consumer, and the GitHub App ID and private key `RELEASE_CONSUMER_GITHUB_APP_ID` and `RELEASE_CONSUMER_GITHUB_APP_PRIVATE_KEY`, from which each job mints a one-repository installation token, for a GitHub consumer. Pull requests receive no publishing secrets. [Credentials](credentials.md) lists every secret, who can replace it and when it ends.

Every release signs the `ploegd`, `claude-runner`, `ploeg-worker` and `agent-runner` images and the OCI chart by digest with keyless cosign: the release job requests a GitHub Actions OIDC token (`id-token: write`), Fulcio issues a short-lived certificate for the workflow identity, and the signature is recorded in the public Rekor log. No signing key exists to store or rotate. `scripts/release.sh` verifies each signature before it publishes the release and lists the signed digests in `signed-artifacts.txt`. It signs the binary tarball and `SHA256SUMS`, which lists every other asset, the same way and attaches each signature as `<file>.sigstore.json` ([sign-release-file.sh](../../scripts/sign-release-file.sh)). The tarball is signed before the first image is pushed, so a signing service that is down stops the release while nothing has been published. Verify a release with:

```sh
cosign verify ghcr.io/ploeg-hq/ploegd:<version> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/ploeg-hq/ploeg/\.github/workflows/release\.yml@refs/(heads/development|heads/main|tags/v0\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?)$'
```

The certificate names `release.yml` at the ref that started the run: `refs/heads/development` for a candidate cut by the release-candidate workflow, `refs/tags/v0.x.y` for a stable tag push, and the dispatching branch for a manual re-publication. [internal/releasesbom](../../internal/releasesbom/sbom.go) writes an SPDX SBOM for the tarball, from the build information inside the binaries, and one for the chart archive, from the images its values pin. BuildKit SBOM and provenance attestations remain unsigned in-index attestations; the cosign signature is the project signature. [Verify a release](verify-a-release.md) runs every check an outsider can make, including the OpenVEX and CVE budget attestations.

Historical WebGrip releases used estate OpenBao credentials and signing infrastructure. Their runbooks remain relevant to those deployments, not authority for the new independent publisher. A local check cannot prove live registry visibility or cluster signature enforcement.

## Historical incidents

The [July infrastructure notes](https://forgejo.webgrip.dev/webgrip/ploeg/src/commit/94c7c8e2dc07037ee2fd38a69343426e40bd680d/docs/ops/ci-and-infra.md) preserve the DNS/TLS investigation, package-linking observations and signing rollout context. They contain deployment-specific values and superseded credential advice.

A resolved incident is a diagnostic lead. Its prior cause is neither confirmed nor ruled out when the same symptom returns; verify the current runner, DNS path, action version and relevant service response.
