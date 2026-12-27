#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
fail() { echo "release publish: $*" >&2; exit 1; }
tag=v0.2.0-rc.99999
real_go=$(command -v go) || fail "needs go"
real_helm=$(command -v helm) || fail "needs helm"
mkdir "$fixture/bin"
stub() { { printf '#!/usr/bin/env bash\nset -euo pipefail\necho "%s $*" >> "$FAKE_LOG"\n' "$1"; cat; } > "$fixture/bin/$1"; chmod +x "$fixture/bin/$1"; }
stub curl <<'STUB'
while (($#)); do case "$1" in --output) echo '{}' > "$2"; shift ;; esac; shift; done
printf 404
STUB
stub gh <<'STUB'
case "$1 $2" in
  "api repos/ploeg-hq/ploeg/releases?per_page=100") echo 7 ;;
  "api repos/ploeg-hq/ploeg/releases/7") echo '## Generated notes' ;;
  "release upload") shift 3; while [[ "$1" != --repo ]]; do cp "$1" "$FAKE_UPLOADS/"; shift; done ;;
  "release edit") while (($#)); do [[ "$1" != --notes-file ]] || cp "$2" "$FAKE_UPLOADS.notes"; shift; done ;;
  *) echo "unexpected gh $*" >&2; exit 2 ;;
esac
STUB
stub docker <<'STUB'
case "$1 ${2:-}" in
  "login ghcr.io") cat > /dev/null ;;
  "manifest inspect") echo 'manifest unknown' >&2; exit 1 ;;
  "buildx inspect")
    [[ "$*" == "buildx inspect --bootstrap ploeg-release" ]] || { echo "unexpected docker $*" >&2; exit 2; }
    (($(grep -c '^docker buildx inspect' "$FAKE_LOG") > ${FAKE_REGISTRY_OUTAGES:-0})) || { echo 'ERROR: received unexpected HTTP status: 502 Bad Gateway' >&2; exit 1; } ;;
  "buildx build")
    printf 'started\n' >> "$FAKE_LOG.builds"
    if [[ "$*" == *name=ghcr.io/ploeg-hq/claude-runner,* ]] && (($(grep -c '^docker buildx build .*name=ghcr.io/ploeg-hq/claude-runner,' "$FAKE_LOG") <= ${FAKE_BAD_DOWNLOADS:-0})); then
      echo 'ERROR: failed to solve: digest mismatch' >&2; exit 1
    fi
    for ((look = 0; $(wc -l < "$FAKE_LOG.builds") < 3; look++)); do ((look < 100)) || { echo 'built alone' >&2; exit 1; }; sleep 0.1; done
    while (($#)); do
      [[ "$1" != --metadata-file ]] || printf '{"containerimage.digest": "sha256:%s"}\n' "$(printf '%s' "$2" | sha256sum | cut -d' ' -f1)" > "$2"
      shift
    done ;;
esac
STUB
stub cosign <<'STUB'
trusted_keys=${TUF_ROOT:-$FAKE_LOG.sigstore}
mkdir -p "$trusted_keys"
mkdir "$trusted_keys/in-use" 2>/dev/null || { echo 'creating cached local store: resource temporarily unavailable' >&2; exit 1; }
trap 'rmdir "$trusted_keys/in-use"' EXIT
sleep 0.2
case "$1" in
  sign-blob) while (($#)); do [[ "$1" != --bundle ]] || echo '{"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json"}' > "$2"; shift; done ;;
  verify-blob) exit "${FAKE_BLOB_REFUSED:-0}" ;;
esac
STUB
stub oras < /dev/null
stub grype <<'STUB'
exit "${FAKE_DATABASE_MISSING:-0}"
STUB
stub helm <<STUB
case "\$1" in
  registry) cat > /dev/null ;;
  package) "$real_helm" "\$@" ;;
  push) echo "Digest: sha256:\$(sha256sum "\$2" | cut -d' ' -f1)" ;;
esac
STUB
cat > "$fixture/cve-gate" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  images) for name in ploegd claude-runner ploeg-worker; do echo "$name ghcr.io/ploeg-hq/$name Dockerfile false linux/amd64"; done ;;
  gate)
    echo "cve-gate gate $IMAGE_NAME" >> "$FAKE_LOG"
    [[ "$IMAGE_NAME" != "${FAKE_OVER_BUDGET:-}" ]] || exit 1
    mkdir -p "$OUT_DIR"; printf '{"image": "%s", "verdict": "pass", "mode": "enforce"}\n' "$IMAGE_REF" > "$OUT_DIR/cve-budget.json" ;;
  release-vex) echo '{}' ;;
esac
STUB
chmod +x "$fixture/cve-gate"
cat > "$fixture/bin/go" <<STUB
#!/usr/bin/env bash
set -euo pipefail
if [[ "\$*" == *internal/cvegate/cmd/cve-gate ]]; then cp "$fixture/cve-gate" "\$3"; exit; fi
exec "$real_go" "\$@"
STUB
chmod +x "$fixture/bin/go"

git clone --quiet --shared --no-tags "$root" "$fixture/checkout"
cd "$fixture/checkout"
git -C "$root" ls-files -z --cached --others --exclude-standard | tar -C "$root" --null --files-from=- --ignore-failed-read -cf - | tar -xf -
git -c user.name=test -c user.email=test@example.invalid tag "$tag"
git update-ref refs/remotes/origin/development HEAD
publish() {
  rm -rf dist "$fixture/uploads" "$fixture/uploads.notes"
  mkdir "$fixture/uploads"
  : > "$fixture/log"
  : > "$fixture/log.builds"
  PATH="$fixture/bin:$PATH" FAKE_LOG="$fixture/log" FAKE_UPLOADS="$fixture/uploads" FAKE_BLOB_REFUSED=$1 FAKE_OVER_BUDGET=${2:-} FAKE_DATABASE_MISSING=${3:-0} FAKE_REGISTRY_OUTAGES=${4:-0} FAKE_BAD_DOWNLOADS=${5:-0} ATTEMPT_WAIT_SECONDS=0 \
    GITHUB_REPOSITORY=ploeg-hq/ploeg GITHUB_ACTOR=test GH_TOKEN=not-a-token GITHUB_REF=refs/heads/development \
    bash scripts/release.sh publish "$tag" > "$fixture/output" 2>&1
}
boots() { grep -c '^docker buildx inspect' "$fixture/log" || true; }
builds_of() { grep -c "^docker buildx build .*name=ghcr.io/ploeg-hq/$1," "$fixture/log" || true; }
line_of() { grep -nm1 -- "$1" "$fixture/log" | cut -d: -f1; }
last_line_of() { grep -n -- "$1" "$fixture/log" | tail -n 1 | cut -d: -f1; }
published() { grep -q '^oras tag\|^cosign sign \|^helm push\|^gh release' "$fixture/log"; }

publish 0 || { cat "$fixture/output" >&2; fail 'a release whose every step succeeds was not published'; }
binaries="ploeg_${tag#v}_linux_amd64.tar.gz"
chart="ploeg-${tag#v}.tgz"
(cd "$fixture/uploads" && sha256sum --check --strict --quiet SHA256SUMS) || fail 'an asset does not match SHA256SUMS'
uploaded=$(cd "$fixture/uploads" && printf '%s\n' * | sort)
covered=$({ awk '{ print $2 }' "$fixture/uploads/SHA256SUMS"; printf 'SHA256SUMS\nSHA256SUMS.sigstore.json\n'; } | sort)
[[ "$uploaded" == "$covered" ]] || fail "SHA256SUMS and its signature do not cover exactly the uploaded assets: $(diff <(echo "$covered") <(echo "$uploaded") || true)"
for signed in "$binaries" SHA256SUMS; do
  [[ -s "$fixture/uploads/$signed.sigstore.json" ]] || fail "$signed is published without a signature"
  grep -Eq "^cosign verify-blob .*dist/$signed\$" "$fixture/log" || fail "the signature of $signed was not verified before publication"
done
(($(line_of 'cosign sign-blob') < $(line_of 'docker buildx build'))) || fail 'signing is first tried after an image was pushed'
(($(last_line_of '^cve-gate gate') < $(line_of '^oras tag') && $(last_line_of '^oras tag') < $(line_of '^cosign sign '))) || fail 'an image was tagged before every image passed its budget, or signed before it was tagged'
(($(last_line_of '^cosign attest .*@sha256') < $(line_of '^helm push'))) || fail 'the chart was published before every image was attested'
for described in "$binaries" "$chart"; do
  sum=$(sha256sum "$fixture/uploads/$described" | cut -d' ' -f1)
  jq -e --arg sum "$sum" '.spdxVersion == "SPDX-2.3" and .packages[0].checksums[0].checksumValue == $sum and (.packages | length) > 3' "$fixture/uploads/$described.spdx.json" > /dev/null \
    || fail "$described has no SPDX SBOM that describes it"
done
grep -qF -- "--certificate-identity https://github.com/ploeg-hq/ploeg/.github/workflows/release.yml@refs/heads/development. " "$fixture/uploads.notes" \
  || fail 'the release notes do not name the exact identity that signed the release'

if publish 1; then fail 'published a release whose binaries carry a signature of someone else'; fi
grep -q '^docker buildx build\|^oras tag\|^gh release' "$fixture/log" && fail 'a refused signature did not stop the release before the images'
if publish 0 claude-runner; then fail 'published a release with an image over its CVE budget'; fi
if published; then fail 'an image over its CVE budget did not stop the tags and the signatures of the others'; fi
[[ $(grep -c '^cve-gate gate' "$fixture/log") == 3 ]] || fail 'an image over its CVE budget hid the verdict of another'
grep -q 'gate_image failed for: claude-runner$' "$fixture/output" || fail 'the release does not name the image that stopped it'

if publish 0 '' 1; then fail 'published a release without a vulnerability database'; fi
if published || grep -q '^cve-gate gate' "$fixture/log"; then fail 'a missing vulnerability database did not stop the release before the gate'; fi

publish 0 '' 0 4 || { cat "$fixture/output" >&2; fail 'a registry that was away for a moment stopped the release'; }
(($(boots) == 5 && $(last_line_of '^docker buildx inspect') < $(line_of '^docker buildx build'))) || fail "an image build began before BuildKit ran, after $(boots) attempts"
if publish 0 '' 0 99; then fail 'published a release without BuildKit'; fi
[[ $(boots) == 5 ]] || fail "starting BuildKit was not bounded: $(boots) attempts"
if published || grep -q '^docker buildx build' "$fixture/log"; then fail 'a BuildKit that never started did not stop the release before the images'; fi

publish 0 '' 0 0 2 || { cat "$fixture/output" >&2; fail 'a bad download during an image build stopped the release'; }
[[ "$(builds_of claude-runner) $(builds_of ploegd) $(builds_of ploeg-worker)" == '3 1 1' ]] || fail 'an image that was built was built again, or a failed one was not'
if publish 0 '' 0 0 99; then fail 'published a release without one of its images'; fi
[[ $(builds_of claude-runner) == 3 ]] || fail "building an image was not bounded: $(builds_of claude-runner) attempts"
if published || grep -q '^cve-gate gate' "$fixture/log"; then fail 'an image that was never built did not stop the release before the gate'; fi
grep -q 'build_image failed for: claude-runner$' "$fixture/output" || fail 'the release does not name the image that was not built'
echo 'Release publication signs and lists every asset'
