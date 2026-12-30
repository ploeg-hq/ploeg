# OpenVEX statements

Each image Ploeg publishes has a budget of zero Critical and zero High findings in `enforce` mode ([cve-budgets.yaml](../security/cve-budgets.yaml)). The image appears in [images.yaml](../security/images.yaml) and has its own OpenVEX document here, `statements/<image>.openvex.json`. A finding the CVE gate should not count needs a reviewed statement in that document. Nothing else suppresses a finding: the Harbor allowlist stays empty and there is no ignore file. The decision is [ADR 0145](../../docs/adrs/0145-a-release-publishes-no-image-over-its-cve-budget-and-attaches-signed-openvex-to-every-digest.md).

## The gate

`go run ./internal/cvegate/cmd/cve-gate` has the same contract as the estate's `cve-gate`, which the homelab's daily re-scan runs against these files.

| Variable | Default | Meaning |
| --- | --- | --- |
| `IMAGE_REF` | required | A registry reference pinned by digest (`ghcr.io/ploeg-hq/ploegd@sha256:…`), or a local `docker:`, `docker-archive:`, `oci-archive:` or `oci-dir:` source |
| `IMAGE_NAME` | required | The image's name in `images.yaml` |
| `BUDGETS` | `ops/security/cve-budgets.yaml` | Budgets per image, with `defaults` |
| `VEX_DIR` | `ops/vex/statements` | Directory of `<image>.openvex.json` |
| `OUT_DIR` | `.` | Where `grype.json` and `cve-gate.md` are written |
| `IMAGES` | `ops/security/images.yaml` | The image catalogue |
| `GRYPE` | `grype` | The scanner (pinned in `mise.toml`) |

It exits 0 when the image is within budget (or over budget in `warn` mode), 1 when it is over an enforced budget, and 2 when there is no verdict. No verdict covers a scan that failed, a vulnerability database that is unreachable or more than 120 hours old, a missing or invalid VEX document, an unpinned registry reference, and an image that is not catalogued. Grype runs with `GRYPE_DB_AUTO_UPDATE`, `GRYPE_DB_VALIDATE_BY_HASH_ON_START`, `GRYPE_DB_VALIDATE_AGE`, `GRYPE_DB_MAX_ALLOWED_BUILT_AGE=120h` and `GRYPE_DB_REQUIRE_UPDATE_CHECK` set by the gate itself.

To run it on a local build:

```sh
docker build --file ops/docker/ploegd/Dockerfile --tag ghcr.io/ploeg-hq/ploegd:local .
IMAGE_REF=docker:ghcr.io/ploeg-hq/ploegd:local IMAGE_NAME=ploegd mise exec -- go run ./internal/cvegate/cmd/cve-gate
```

Tag the local build under the image's real repository. Grype matches a statement's product to the image's tags.

The gate runs on every pull request and push, and daily, in [image-security.yml](../../.github/workflows/image-security.yml). During a release, [release.sh](../../scripts/release.sh) runs it against each image's pushed digest before anything is tagged or signed.

## Writing a statement

Add a statement only when a rebuild on a patched base cannot remove the finding, and you can say why the vulnerable code cannot be reached or exploited in this image. Every statement names this image as the product and the affected package as a subcomponent. The gate refuses a statement without both, so nothing can suppress a finding image-wide or across images.

```json
{
  "vulnerability": { "name": "CVE-2024-45492" },
  "timestamp": "2026-12-24T00:00:00Z",
  "products": [
    {
      "@id": "pkg:oci/ploeg-worker?repository_url=ghcr.io%2Fploeg-hq%2Fploeg-worker",
      "subcomponents": [ { "@id": "pkg:apk/wolfi/expat@2.6.2-r0" } ]
    }
  ],
  "status": "not_affected",
  "justification": "vulnerable_code_not_in_execute_path",
  "impact_statement": "git never parses XML input in ploeg-worker; the library is linked for an unused WebDAV transport."
}
```

* `timestamp` is the day a reviewer last checked the statement. The gate refuses a statement without one, or with one later than the document's.
* `status` is `not_affected`, `affected`, `fixed` or `under_investigation`. Only `not_affected` and `fixed` remove a finding.
* `not_affected` requires a `justification` from the OpenVEX vocabulary (`component_not_present`, `vulnerable_code_not_present`, `vulnerable_code_not_in_execute_path`, `vulnerable_code_cannot_be_controlled_by_adversary`, `inline_mitigations_already_exist`) and an `impact_statement`.
* `affected` requires an `action_statement`.
* Take the subcomponent purl from the finding in `grype.json` (`.matches[].artifact.purl`). Qualifiers can be dropped, because a statement without them matches every architecture and distribution qualifier.
* Name every package the finding is reported against, not only the one named after the source. A Wolfi source package ships several apk packages (glibc-2.44 also ships ld-linux-2.44, libcrypt1-2.44 and glibc-2.44-locale-posix, whose purls carry `upstream=glibc-2.44`). Grype reports the finding once per package and matches a statement by package URL only. List them with `jq -r --arg v <CVE> '(.matches[], .ignoredMatches[]?) | select(.vulnerability.id == $v) | .artifact.purl' grype.json | sort -u`. On 2026-11-14 a statement for CVE-2026-84243 that named only glibc-2.44 left the other three counted, and claude-runner failed its budget.
* List the other ids of the same vulnerability in `vulnerability.aliases`. Grype can start reporting a finding under another id when a second database picks it up, and it matches a statement by name or alias only. On 2026-12-24 it reported three `orjson` CVEs by their GHSA ids, and agent-runner failed its budget although each had a statement. Check that the ids are the same vulnerability in the package's advisory (`https://pypi.org/pypi/<package>/<version>/json` lists them under `vulnerabilities[].aliases`).
* Raise `version` and `timestamp` with each change, and list every statement in the pull request for review.

## Reviewing a statement again

A statement is due for review 90 days after its `timestamp`. The weekly [OpenVEX review](../../.github/workflows/vex-review.yml) opens the issue "OpenVEX statements are due for review" 14 days before that and closes it when none is due. `go run ./internal/cvegate/cmd/cve-gate statements-due <YYYY-MM-DD>` lists what is due on a day. An overdue statement fails no pull request and no release, because its age says nothing about the image.

For each statement that is due:

1. Look for a fixed release of the package. If there is one, update the image and remove the statement.
2. Check that the reason still holds for the image as it is built now. If not, remove the statement.
3. Otherwise set its `timestamp` to today, correct the versions and dates in its text, and raise the document's `timestamp` and `version`.

The gate also warns, in the log and the summary of each scan, about a statement that suppresses nothing in the image. That happens when a rebuild picked up the fix. Remove such a statement in the next change: one that names a package without a version would hide the finding again if it came back.

## What a release publishes

Every release renders each image's document with the product narrowed to the published digest. It attaches the result to that digest as a keyless cosign attestation of type `openvex`, signed by the release workflow, and uploads it as the `<image>.openvex.json` release asset, listed in `SHA256SUMS`. A document with no statements is published too: the attestation's subject is the image digest, and the empty list says that no finding was suppressed.

### Verify and apply it

```sh
image=ghcr.io/ploeg-hq/ploegd@sha256:<digest>
cosign verify-attestation --type openvex \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/ploeg-hq/ploeg/\.github/workflows/release\.yml@refs/(heads/development|heads/main|tags/v0\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?)$' \
  "$image" | jq -r '.payload' | base64 -d | jq '.predicate' > ploegd.openvex.json

grype "$image" --vex ploegd.openvex.json
trivy image --vex ploegd.openvex.json "$image"
```

The release asset is the same document; check it against the signed `SHA256SUMS` before use. Dependency-Track imports CycloneDX VEX only, and the release ships SPDX SBOMs, so these documents do not load there yet ([ADR 0145](../../docs/adrs/0145-a-release-publishes-no-image-over-its-cve-budget-and-attaches-signed-openvex-to-every-digest.md), point 8).

### The gate's verdict, for admission control

The gate also writes `cve-budget.json`: the image reference, `verdict` (`pass` or `fail`), `mode`, the budget, the Critical and High counts left after OpenVEX, how many findings OpenVEX suppressed, and the scanner. A release attaches it to each digest as a keyless cosign attestation of predicate type `https://github.com/ploeg-hq/ploeg/attestations/cve-budget/v1` and uploads it as the `<image>.cve-budget.json` release asset. The release refuses to attest a verdict that is not `pass` under `enforce` for that exact digest.

An admission controller can require it instead of re-deriving the budget. A Kyverno `verifyImages` rule matches `ghcr.io/ploeg-hq/*`, uses a keyless attestor with the issuer and identity above, sets `predicateType` to the URI above, and checks `{{ verdict }}` equals `pass` and `{{ mode }}` equals `enforce`. An image with no such attestation, which includes every release before this attestation existed, does not satisfy that rule.

```sh
cosign verify-attestation --type https://github.com/ploeg-hq/ploeg/attestations/cve-budget/v1 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/ploeg-hq/ploeg/\.github/workflows/release\.yml@refs/(heads/development|heads/main|tags/v0\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?)$' \
  "$image" | jq -r '.payload' | base64 -d | jq '.predicate'
```

## Current statements

On 2026-10-24 each image built from `development` scanned at zero findings of any severity with Grype 0.121.0 ([evidence](../../docs/research/2026-10-24-hardened-image-bases.md)). Since then these findings have no fixed release, and each statement says why it does not cross a boundary in that image:

| Finding | Package | Images | Justification | Drop when |
| --- | --- | --- | --- | --- |
| CVE-2026-120506 (GHSA-x24x-6cph-g679), CVE-2026-111182 (GHSA-8w9h-qcf8-jg86), CVE-2026-111186 (GHSA-gxwc-9pfr-x84p) | `orjson` 3.13.0 in the OpenHands environment | agent-runner | `inline_mitigations_already_exist`: the worst case is a crashed Run or code the agent can already run, in one Run's own container | orjson publishes a fixed release |
| CVE-2026-154740, CVE-2026-154739 | `sqlite-libs` | claude-runner, ploeg-worker | `vulnerable_code_not_in_execute_path`: only the Kerberos library under git uses it, and that has no full-text index | Wolfi publishes a fixed sqlite build |
| CVE-2026-154740, CVE-2026-154739 | `sqlite-libs` | agent-runner | `inline_mitigations_already_exist`: Python can reach the flaw, but the worst case is a crashed Run or code the agent can already run, in one Run's own container | Wolfi publishes a fixed sqlite build |
| CVE-2026-157324 | `busybox` | agent-runner, claude-runner | `vulnerable_code_not_present`: the flaw is in BusyBox's web server httpd, which Wolfi does not build in | Wolfi publishes a fixed busybox build |

The sqlite and busybox statements name the package without a version, because Wolfi rebuilds them often and the reasoning does not depend on the build. For busybox both Dockerfiles check it: their build fails when `busybox --list` names httpd.
