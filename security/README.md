# Release key, assessments and advisories

What this directory holds, and how the maintainers keep it. To report a
vulnerability, see [SECURITY.md](../SECURITY.md#reporting-a-vulnerability). To
check a download, see
[Check where a release comes from](../documentation/operations/verify.md).

| File | What it is |
|---|---|
| `release-key.pub` | the public key releases are signed with; missing until the maintainer publishes it |
| `retired-keys/` | public keys that were replaced, for the releases signed with them; missing until then |
| `assessments.openvex.json` | what each vulnerability found in a released version means, in the [OpenVEX](https://openvex.dev) format; missing until the first one |
| `advisories/` | published advisories in the [OSV](https://ossf.github.io/osv-schema/) format; missing until the first one |

## The release key

**No release is signed yet:** there is no release key. The release workflow
publishes a release at once and says in its text that it is not signed. As soon
as a tagged commit contains `security/release-key.pub`, the workflow leaves a
draft instead, and the maintainer signs and publishes it
([ADR 0052](../documentation/adr/0052-releases-signed-outside-ci.md),
[how to release](../CONTRIBUTING.md#releasing)).

Second place the key is published in: none yet.

### Create the key

On a machine of the maintainer that no build system can reach, best one that
stays offline:

```sh
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -aes-256-cbc -out obie-release-key.pem
openssl pkey -in obie-release-key.pem -pubout -out release-key.pub
```

The first command asks for a passphrase. Keep the private key and a copy of it
in two places offline. It never goes into a repository, a secret of GitHub or
Gitea, a chat or a ticket. If it is lost, follow
[Replace the key](#replace-the-key).

### Publish the key

1. Publish the key's SHA-256 in a place that whoever takes over the repository
   does not control, such as the operator's own website:

   ```sh
   openssl pkey -pubin -in release-key.pub -outform DER | sha256sum
   ```

2. In one pull request, add `security/release-key.pub`, name the second place
   above, and correct the pages that say no release is signed. `make test`
   names each of them (`TestGuidesSayWhetherReleasesAreSigned`).
3. Cut a release candidate first. It must stay a draft until it is signed.

### Replace the key

Planned, while the old key is still safe:

1. Create the new key. Sign the new public key with the old one, so that
   whoever trusts the old key can check the new one:

   ```sh
   openssl dgst -sha256 -sign obie-release-key.pem -out release-key.pub.sig release-key.pub
   ```

2. Move the old public key to `retired-keys/<last version signed with it>.pub`,
   and add the new one with `release-key.pub.sig` in the same pull request.
   Publish the new SHA-256 in the second place.
3. Name the change in the changelog and in the text of the next release.

After a loss or theft, the old key can vouch for nothing:

1. Publish at once, in the second place and as an advisory, from which moment
   on the old key must not be trusted, and which releases are genuine, with
   the SHA-256 of their `SHA256SUMS` and the digests of their images.
2. Remove the old key from the repository instead of moving it to
   `retired-keys/`, and add the new one without a `release-key.pub.sig`.
3. Release a new version of every supported line, signed with the new key. A
   signed release never changes, so older ones are not signed again.

Users check a new key as they checked the first one, against the second place,
and with `release-key.pub.sig` and their old key if the change was planned.

## Vulnerabilities in released versions

Twice a day, `vulnerability-watch.yml` scans the archives and the image of every
supported version with the current vulnerability databases
([ADR 0053](../documentation/adr/0053-vulnerability-watch-of-released-versions.md)).
For a finding without an assessment it opens an issue, assigned to the
repository's owner, and fails until the assessment is on `develop`. Run it
yourself with `make vuln-watch`.

Issues are public. They repeat only what the public databases say about public
files. Work out how a node can be attacked in a
[private advisory](https://github.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange/security/advisories/new).

### Assess a finding

Read what the vulnerability needs, and look whether a released version gives it
that. Then record the result, and open a pull request to `develop`:

```sh
# The versions have the component, but the vulnerability cannot be used.
go run ./packaging/vulnwatch assess -id GO-2099-0001 -versions 0.1.0,0.1.1 -status not_affected \
  -justification vulnerable_code_not_in_execute_path -reason "OBIE never calls the function."
# The versions are affected.
go run ./packaging/vulnwatch assess -id GO-2099-0002 -versions 0.1.0 -status affected -action "Upgrade to 0.1.1."
# The version has the fix.
go run ./packaging/vulnwatch assess -id GO-2099-0002 -versions 0.1.1 -status fixed
```

An advisory of a Linux distribution can stand for several CVEs. Then name each
of them with `-aliases`, as the command in the issue does; a CVE that no
assessment names is reported again.

A later assessment of the same versions replaces the earlier one. The scan
keeps reporting a finding in a version recorded as fixed, because it just found
it there. Each new version is assessed on its own.

### Publish an advisory

When a released version is affected and the fixed version is out:

1. Publish the private advisory on GitHub, with the affected and the patched
   versions in their fields.
2. Add it as `security/advisories/<GHSA ID>.json` in the OSV format, with the
   first affected version (`introduced`) and the version with the fix
   (`fixed`) of each range.
   [This example](../packaging/vulnwatch/testdata/GHSA-xxxx-xxxx-xxxx.json)
   shows every field that is needed. `make test` refuses one without them.
3. Name it in the changelog.

### If the scan stops

A forge runs a schedule only from the default branch, `main`: the scan starts
with the first release that brings the workflow there. GitHub switches
schedules off in a repository without activity. `make vuln-watch-status` fails
if the last scheduled scan on GitHub is older than 36 hours, and says how to
switch it on again. It runs after every push to `develop` and `main`, and twice
a day on the project's Gitea instance where Actions are enabled there, because
in a quiet repository nothing on GitHub would notice.
