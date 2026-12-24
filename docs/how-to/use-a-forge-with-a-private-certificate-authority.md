---
type: how-to
audience: [operator]
owner: ploeg
last_verified: 2026-12-24
verified_by: "Built both images with the Dockerfile on this page from 0.2.0-rc.187 and ran a ticket to an open pull request against Forgejo 15.0 behind a certificate of a private authority, on a kind cluster on 2026-12-24 with an exec Harness; the released images stopped with the error quoted here"
---

# Use a forge with a private certificate authority

**Symptom:** `ploegd` does not start, and its log ends with `read the forge version: … x509: certificate signed by unknown authority`.

**Goal:** `ploegd` and the workers trust the authority that signed your forge's certificate.

The released images trust the public authorities only, and the chart has no setting for another one. Until it has, build your own images of `ploegd` and `ploeg-worker` that also hold your authority's certificate.

## 1. Build the two images

Put your authority's certificate, in PEM form, beside this `Dockerfile` as `company-ca.crt`:

```dockerfile
ARG RELEASED
FROM ${RELEASED} AS released

FROM alpine:3 AS bundle
COPY --from=released /etc/ssl/certs/ca-certificates.crt /released.crt
COPY company-ca.crt /company-ca.crt
RUN cat /released.crt /company-ca.crt > /ca-certificates.crt

FROM released
COPY --from=bundle /ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
```

Build and push both for the version you run:

```sh
VERSION=<the chart's appVersion>
for image in ploegd ploeg-worker; do
  docker build --build-arg RELEASED="ghcr.io/ploeg-hq/$image:$VERSION" -t "registry.example/$image:$VERSION-ca" .
  docker push "registry.example/$image:$VERSION-ca"
done
```

## 2. Point the chart at them

Pin each by the digest `docker push` printed:

```yaml
image:
  repository: registry.example/ploegd
  tag: <version>-ca@sha256:<digest>
worker:
  image:
    repository: registry.example/ploeg-worker
    tag: <version>-ca@sha256:<digest>
```

Then run `helm upgrade --wait`.

## 3. Repeat it at every upgrade

A pinned image does not follow the chart. Build both images from the new version before each upgrade and change both tags with it, or a new chart runs an old `ploegd`.

## Verify

1. The log of `ploegd` says `ploegd ready`.
2. Assign a test ticket. Its Run opens a pull request.

## What this does not cover

- An agent that calls other addresses with a certificate of the same authority uses its Harness image, and that needs the certificate too.
- A certificate that expired is not a trust problem: renew it. Work that stopped on it starts again by itself, up to ten attempts with a growing pause between them.
