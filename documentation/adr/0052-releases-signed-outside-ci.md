# ADR 0052: Releases are signed outside CI, by one key that openssl can check

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4035](https://openproject.niew.dev/work_packages/4035)
- **Builds on:** [ADR 0017](0017-packaging-and-state-format.md) (reproducible
  releases, published by a workflow on tags)

## Context

`SHA256SUMS` lies next to the files it covers. It shows that a download is
complete, not who made it: whoever can replace an archive, in the repository
or with a token of the workflow, can replace the sums too. The same holds for
the image and its tag `latest`, which the release workflow moved in the same
run that built everything.

A signing key in the workflow would only move the problem, because whoever
controls the workflow could then sign.

## Decision

- **The maintainer signs, outside CI.** The private key is never in GitHub or
  Gitea Actions; `sign-release.sh sign` refuses to run there, and a test
  checks that no workflow uses another secret than the forge's token.
- **The public key in the repository is the switch.** Without
  `security/release-key.pub` in the tagged commit, a release is published as
  before, and its text says that it is not signed. With it, the workflow
  leaves a draft and does not move `latest`; only `sign-release.sh attach`,
  which first checks every signature, publishes and moves it, and never back
  to an older version.
- **Three steps, and only the middle one needs the key.** `prepare` (online)
  builds the release again from the tag and compares: the archives and SBOMs
  byte for byte through `SHA256SUMS`, the programs in the image byte for byte,
  the rest of the image with the pinned base image and the files the
  Dockerfile adds. A platform or a file that is not compared stops it. So the signature says that the files are what the tag
  builds, not only that CI made them. `sign` needs a few small files and
  openssl, and works on a machine without a network. `attach` (online) checks
  that nothing changed since.
- **ECDSA on P-256 with SHA-256.** openssl can check it, and is on nearly
  every server, so an operator needs no new tool for the archives. cosign uses
  the same signature for images, so one key covers both.
- **Images are signed by digest in cosign's format**, the image as a whole and
  each platform, since a mirror may hold one platform only. The signature is
  stored in the registry, and `cosign copy` takes it along. It names the
  version, so that `cosign verify -a version=…` refuses an old signed image
  under a new tag.
- **No public transparency log.** An entry cannot be deleted, and checking one
  makes every check depend on another service. The price: a stolen key that
  signs in secret leaves no public trace. Users say
  `--insecure-ignore-tlog=true` to cosign.
- **The component list is part of the image.** BuildKit writes an SBOM of the
  final image, base included, as an attestation in the image index, which the
  signature covers. The release fails if it lacks the modules or the base's
  packages.
- **What is signed is built from pinned parts.** Base images are pinned by
  digest, the actions of the release workflow by commit. The base image no
  longer moves by itself; the scan of
  [ADR 0053](0053-vulnerability-watch-of-released-versions.md) says when it
  must.

## Alternatives

- **Keyless signing with the workflow's identity.** It proves which workflow
  signed, not that the maintainer agreed, and needs the public log.
- **Signing with cosign on the machine with the key.** It wants the registry
  while it signs; the key's machine would have to be online.
- **GPG or minisign for the archives.** A second key and a second tool to
  explain, for the same statement.
- **A workflow that moves `latest` once it sees the signatures.** It would keep
  that right in CI for no gain: the maintainer is at the registry anyway.

## Consequences

- A release takes the maintainer's hands after the workflow. Until then the
  image exists under its version, unsigned; only `latest` waits.
- Pressing "Publish" on the draft in the browser would publish an unsigned
  release. The forge cannot prevent that; the procedure says not to.
- A signed release never changes. The workflow refuses to run again for it.
- The project must publish its key, and its SHA-256 in a second place, before
  any of this protects a user. That is the maintainer's step
  ([procedure](../../security/README.md#the-release-key)).
- `make signing-check` takes a release through all of it with a throw-away key
  on registries of its own, in CI too.
