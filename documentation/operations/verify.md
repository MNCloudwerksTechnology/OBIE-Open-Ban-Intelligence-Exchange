# Check where a release comes from

A checksum shows that a download is complete. It does not show who made it:
whoever can replace the archive can replace the checksum next to it. A
signature does. It is made with a key that never leaves the maintainer and is
in no build system, and you check it with the public half of that key.

**No release is signed yet:** the project has not published its release key.
Until then, the text of each release says that it is not signed, there is no
file `SHA256SUMS.sig`, and the checksums are all you can check. This page is
how you check a signed release.

## Get the public key

The key is `security/release-key.pub` in the repository:

```sh
curl -fsSLo obie-release-key.pub https://raw.githubusercontent.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange/main/security/release-key.pub
```

Compare it once with the second place it is published in, which
[the key's page](../../security/README.md#the-release-key) names; both must
show the same SHA-256:

```sh
openssl pkey -pubin -in obie-release-key.pub -outform DER | sha256sum
```

Keep the file. A later release that verifies with the key you already have
comes from the same maintainer, whatever happened to the repository or the
website since. If the key was replaced, the same page says why and how to
check the new one.

## Check the archive

With the archive, `SHA256SUMS` and `SHA256SUMS.sig` of the release in one
directory, first check the signature of the checksums, then the archive:

```sh
openssl dgst -sha256 -verify obie-release-key.pub -signature SHA256SUMS.sig SHA256SUMS
```

```text
Verified OK
```

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

At `Verification failure` or `FAILED`, do not unpack the archive. Download the
files again; if it fails again, please [report it](../../SECURITY.md#reporting-a-vulnerability).

## Check the container image

You need [cosign](https://github.com/sigstore/cosign/releases) 2 or 3. Check
the image before you run it:

```sh
cosign verify --key obie-release-key.pub --insecure-ignore-tlog=true -a version=0.1.0 ghcr.io/mncloudwerkstechnology/obie:0.1.0
```

It ends with the digest that is signed. An image without a signature gives
`no signatures found`, one signed with another key or for another version
`no matching signatures`; in both cases, do not run it.

- `--insecure-ignore-tlog=true` tells cosign that the signature is in no public
  transparency log. OBIE's are not, on purpose
  ([ADR 0052](../adr/0052-releases-signed-outside-ci.md)); the signature itself
  is checked all the same.
- `-a version=0.1.0` makes sure that you do not get an older signed image under
  a newer name.
- A tag can move. Run the image by the digest cosign printed, which is also in
  the text of the release: `ghcr.io/mncloudwerkstechnology/obie@sha256:…`.

### In a registry of your own

Copy the image together with its signature:

```sh
cosign copy ghcr.io/mncloudwerkstechnology/obie:0.1.0 registry.example/obie:0.1.0
```

`cosign verify` then works on `registry.example/obie:0.1.0` as above, without
access to the original registry. `docker pull` and `docker push` copy the image
but leave the signature behind.

### What is in the image

The image carries a list of its components in SPDX format, the packages of its
base image included. It is part of the image, so the signature covers it:

```sh
docker buildx imagetools inspect ghcr.io/mncloudwerkstechnology/obie:0.1.0 --format '{{json (index .SBOM "linux/amd64")}}'
```
