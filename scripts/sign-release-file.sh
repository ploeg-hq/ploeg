#!/usr/bin/env bash
set -euo pipefail
file=${1:?expected the file to sign}
signer_identity=${2:?expected the certificate identity pattern the signature must carry}
[[ -s "$file" ]] || { echo "$file is missing or empty; refusing to sign it" >&2; exit 1; }
bundle="$file.sigstore.json"
rm -f "$bundle"
cosign sign-blob --yes --new-bundle-format --bundle "$bundle" "$file" > /dev/null
cosign verify-blob --bundle "$bundle" --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp "$signer_identity" "$file" > /dev/null \
  || { echo "The signature of $file does not verify as this repository's release workflow; refusing to publish it" >&2; exit 1; }
