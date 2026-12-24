#!/bin/sh
# Publishes the artefacts of `make release` as the release of a tag on the
# forge the release workflow runs on: Gitea (GITEA_ACTIONS=true) or GitHub.
#
# While the repository holds no public release key (security/release-key.pub),
# the release is published at once and its text says that it is not signed.
# With a key, the release stays a draft: the maintainer signs it outside CI
# and publishes it with packaging/sign-release.sh (ADR 0052).
#
# Re-running it for the same tag reuses the release, uploads only the files
# it does not have yet and names the image's current digest. It refuses a
# release that carries a signature.
#
# Usage: publish-release.sh <dir>
#        publish-release.sh --check   refuse a signed release, change nothing;
#                                     run before the image is pushed
# Environment: TOKEN, SERVER_URL, REPO (owner/name), TAG (vX.Y.Z[-pre]);
# on GitHub also GITHUB_API_URL. IMAGE (registry/owner/name) and
# IMAGE_DIGEST (sha256:...), the image pushed for TAG, except with --check.
# RELEASE_KEY replaces the key's path, for tests. Needs curl, jq and, with a
# key, openssl.
set -eu

dir=${1:?usage: publish-release.sh <dir> | --check}
: "${TOKEN:?}" "${SERVER_URL:?}" "${REPO:?}" "${TAG:?}"
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=packaging/forge.sh
. "$here/forge.sh"
key=${RELEASE_KEY:-$here/../security/release-key.pub}

release=$(find_release)
if [ -n "$release" ] && has_asset "$release" SHA256SUMS.sig; then
	echo "publish-release: the release of $TAG is signed and never changes; release a new version instead" >&2
	exit 1
fi
[ "$dir" != --check ] || exit 0

: "${IMAGE:?}" "${IMAGE_DIGEST:?}"
case "$IMAGE_DIGEST" in
sha256:*) ;;
*)
	echo "publish-release: IMAGE_DIGEST is no digest: $IMAGE_DIGEST" >&2
	exit 1
	;;
esac

prerelease=false
case "$TAG" in *-*) prerelease=true ;; esac
docs="$SERVER_URL/$REPO/blob/$TAG/documentation/operations"
if [ "${GITEA_ACTIONS:-}" = true ]; then docs="$SERVER_URL/$REPO/src/tag/$TAG/documentation/operations"; fi
if [ -f "$key" ]; then
	draft=true
	fingerprint=$(openssl pkey -pubin -in "$key" -outform DER | sha256sum | cut -d ' ' -f 1)
	origin="**This release is signed.** First check the signature of \`SHA256SUMS\` (\`SHA256SUMS.sig\`), then the downloads with \`sha256sum -c --ignore-missing SHA256SUMS\`, and the image before you run it: [how to check]($docs/verify.md). SHA-256 of the release key: \`$fingerprint\`."
else
	draft=false
	origin="**This release is not signed.** \`sha256sum -c --ignore-missing SHA256SUMS\` shows that a download is complete, not where it comes from."
fi
# The one version the node speaks (documentation/spec/obie-0.1.md, section 12).
protocol=$(sed -n 's/^const Spec = "\(.*\)"$/\1/p' "$here/../pkg/obieproto/event.go")
[ -n "$protocol" ] || {
	echo "publish-release: pkg/obieproto does not say which protocol version it speaks" >&2
	exit 1
}
text=$(jq -n -r --arg protocol "$protocol" --arg image "$IMAGE" --arg version "${TAG#v}" --arg digest "$IMAGE_DIGEST" --arg origin "$origin" --arg docs "$docs" \
	'"Static linux/amd64 and linux/arm64 builds of obied and obiectl with install.sh, the systemd units, the example configuration and the Fail2Ban action, filters and jails; a CycloneDX SBOM per binary.

Container image for linux/amd64 and linux/arm64, with a list of its components that includes the base image:

```text
\($image):\($version)
\($image)@\($digest)
```

\($origin)

**Protocol:** this release sends `\($protocol)` and accepts `\($protocol)`, no other version. No end is planned for `\($protocol)`: before a release stops accepting a version, the notes of an earlier release say so and name it.

[Install and upgrade](\($docs)/install.md)."')

if [ -z "$release" ]; then
	release=$(request POST "$api/repos/$REPO/releases" -H "Content-Type: application/json" -d "$(
		jq -n --arg tag "$TAG" --argjson pre "$prerelease" --argjson draft "$draft" --arg body "$text" \
			'{tag_name: $tag, name: ("OBIE " + $tag), prerelease: $pre, draft: $draft, body: $body}'
	)")
	echo "publish-release: created release $TAG"
elif [ "$(printf '%s\n' "$release" | jq -r '.body // ""')" != "$text" ]; then
	# The image was built again: the text must name the new digest.
	request PATCH "$api/repos/$REPO/releases/$(printf '%s\n' "$release" | jq -r .id)" \
		-H "Content-Type: application/json" -d "$(jq -n --arg body "$text" '{body: $body}')" >/dev/null
	echo "publish-release: updated the text of release $TAG"
fi

for file in "$dir"/*.tar.gz "$dir"/*.cdx.json "$dir"/SHA256SUMS; do
	name=$(basename "$file")
	if has_asset "$release" "$name"; then
		echo "publish-release: $name already attached"
		continue
	fi
	upload_asset "$release" "$file"
	echo "publish-release: attached $name"
done

if [ "$draft" = true ]; then
	echo "publish-release: $TAG is a draft until the maintainer signs it: packaging/sign-release.sh"
else
	echo "publish-release: $TAG is published WITHOUT a signature: the repository holds no release key"
fi
