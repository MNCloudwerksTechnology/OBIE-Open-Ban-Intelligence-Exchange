#!/bin/sh
# Signs a release outside CI and publishes it (ADR 0052). The release
# workflow leaves a draft; the maintainer then runs three steps:
#
#   sign-release.sh prepare <version> [<dir>]   online, in a clean checkout of
#       the tag. Builds the release again and compares it with the draft and
#       with the image, checks on the network that it understands another
#       implementation (interop-release.sh, with its INTEROP_* variables), and
#       writes what is to be signed into <dir> (default dist/sign/<version>),
#       with a copy of this script.
#   sign-release.sh sign <dir> <private key>    on the machine that holds the
#       key; needs no network, only openssl. Writes a .sig next to each file.
#   sign-release.sh attach <version> [<dir>]    online. Checks the signatures
#       with the public key of the tag, attaches them to the image and the
#       release, publishes the release and, if it is the highest final
#       version, moves the image's tag latest.
#
# The private key is an EC key on P-256 in PEM format, best protected with a
# passphrase. It never belongs into CI: "sign" refuses to run there. Nothing
# is sent to a public transparency log.
#
# Environment of prepare and attach: TOKEN (may write releases), SERVER_URL,
# REPO, IMAGE (defaults: the project on GitHub), on Gitea GITEA_ACTIONS=true;
# CRANE and COSIGN (set by `make sign-prepare` and `make sign-attach`). Log in
# to the registry before attach: docker login <registry>.
set -eu

die() {
	echo "sign-release: $*" >&2
	exit 1
}

usage() {
	die "usage: sign-release.sh prepare <version> [<dir>] | sign <dir> <private key> | attach <version> [<dir>]"
}

# verified <public key> <file> tells whether <file>.sig is its signature.
verified() {
	openssl dgst -sha256 -verify "$1" -signature "$2.sig" "$2" >/dev/null 2>&1
}

sign() {
	dir=$1
	private=$2
	[ -z "${GITHUB_ACTIONS:-}${GITEA_ACTIONS:-}${CI:-}" ] ||
		die "this looks like CI; the signing key must never be there"
	[ -f "$dir/SHA256SUMS" ] && [ -f "$dir/image-index.json" ] || die "$dir is not what \"prepare\" writes"
	# Read once, so that the passphrase is asked for once. It stays in this
	# shell: printf is a builtin, and nothing is written to a disk.
	pem=$(openssl pkey -in "$private") || die "cannot read the private key $private"
	public=$(printf '%s\n' "$pem" | openssl pkey -pubout)
	[ "$public" = "$(openssl pkey -pubin -in "$dir/release-key.pub")" ] ||
		die "$private does not belong to the release key of this version ($dir/release-key.pub)"
	echo "sign-release: signing"
	cat "$dir/SHA256SUMS"
	for file in "$dir/SHA256SUMS" "$dir"/image-*.json; do
		case "$file" in *.json) printf '%s\n' "$(cat "$file")" ;; esac
		printf '%s\n' "$pem" | openssl dgst -sha256 -sign /dev/stdin -out "$file.sig" "$file"
		verified "$dir/release-key.pub" "$file" || die "the signature of $file does not verify"
	done
	echo "sign-release: signed; take $dir back and run: make sign-attach"
}

# online sets up what prepare and attach share.
online() {
	version=$1
	echo "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$' || die "no version like 1.2.3 or 1.2.3-rc.1: $version"
	TAG="v$version"
	here=$(cd "$(dirname "$0")" && pwd)
	root=$(cd "$here/.." && pwd)
	dir=${2:-$root/dist/sign/$version}
	SERVER_URL=${SERVER_URL:-https://github.com}
	REPO=${REPO:-MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange}
	image=${IMAGE:-ghcr.io/mncloudwerkstechnology/obie}
	: "${TOKEN:?TOKEN must be a token that may write releases}" "${CRANE:?run this through make}" "${COSIGN:?run this through make}"
	# shellcheck source=packaging/forge.sh
	. "$here/forge.sh"
	work=$(mktemp -d)
	trap 'rm -rf "$work"' EXIT
	git -C "$root" show "$TAG:security/release-key.pub" >"$work/release-key.pub" 2>/dev/null ||
		die "$TAG has no security/release-key.pub: its release is not signed"
	release=$(find_release)
	[ -n "$release" ] || die "there is no release of $TAG yet"
	is_draft=$(printf '%s\n' "$release" | jq -r .draft)
}

# payloads <dir> writes what the image's signatures cover: the digest of the
# image and that of each platform, each with the version, so that an old
# image cannot pass for a new one.
payloads() {
	digest=$("$CRANE" digest "$image:$version")
	"$CRANE" manifest "$image@$digest" >"$work/index.json"
	payload "$digest" >"$1/image-index.json"
	for arch in amd64 arm64; do
		platform_digest=$(jq -r --arg arch "$arch" \
			'[.manifests[]? | select(.platform.os == "linux" and .platform.architecture == $arch) | .digest] | first // empty' "$work/index.json")
		[ -n "$platform_digest" ] || die "$image:$version has no image for linux/$arch"
		payload "$platform_digest" >"$1/image-$arch.json"
	done
	# The signature covers everything the index lists, so it must list nothing
	# that is not compared: these two, and what describes them (unknown).
	platforms=$(jq -r '[.manifests[].platform | "\(.os)/\(.architecture)" | select(. != "unknown/unknown")] | sort | join(" ")' "$work/index.json")
	[ "$platforms" = "linux/amd64 linux/arm64" ] || die "$image:$version has other images than one for each platform: $platforms"
}

# only_listed <SHA256SUMS> stops if the release has a file that the checksums,
# and so the signature, do not cover.
only_listed() {
	for name in $(printf '%s\n' "$release" | jq -r '.assets[].name'); do
		case "$name" in SHA256SUMS | SHA256SUMS.sig) continue ;; esac
		awk -v name="$name" '$2 == name { found = 1 } END { exit !found }' "$1" ||
			die "the release has a file that SHA256SUMS does not list: $name"
	done
}

# newest prints the highest published final version, this one included.
newest() {
	request GET "$api/repos/$REPO/releases?per_page=100&limit=50" >"$work/releases.json"
	jq -r '.[] | select(.draft == false) | .tag_name | select(test("^v[0-9]+\\.[0-9]+\\.[0-9]+$")) | .[1:]' "$work/releases.json" >"$work/versions"
	echo "$version" >>"$work/versions"
	sort -V "$work/versions" | tail -n 1
}

payload() {
	jq -n -c -j --arg image "$image" --arg digest "$1" --arg version "$version" '{
		critical: {
			identity: {"docker-reference": $image},
			image: {"docker-manifest-digest": $digest},
			type: "cosign container image signature"
		},
		optional: {version: $version}
	}'
}

# check_image checks the image for one platform against this checkout: its
# programs are the ones built here, everything else is the pinned base image
# and the files the Dockerfile adds, and it starts what it should.
check_image() {
	arch=$1
	mkdir "$work/image-$arch" "$work/base-$arch"
	base=$(sed -n 's/^FROM \(gcr\.io[^ ]*@sha256:[0-9a-f]*\)$/\1/p' "$root/Dockerfile")
	[ -n "$base" ] || die "the Dockerfile pins no base image"
	"$CRANE" export --platform "linux/$arch" "$image@$digest" "$work/image.tar"
	"$CRANE" export --platform "linux/$arch" "$base" "$work/base.tar"
	tar -xf "$work/image.tar" -C "$work/image-$arch" --no-same-permissions
	tar -xf "$work/base.tar" -C "$work/base-$arch" --no-same-permissions
	for cmd in obied obiectl; do
		(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -buildvcs=false \
			-ldflags "-s -w -buildid= -X github.com/MNCloudwerksTechnology/obie/internal/version.Version=$version" \
			-o "$work/$cmd" "./cmd/$cmd")
		cmp "$work/$cmd" "$work/image-$arch/usr/local/bin/$cmd" ||
			die "$cmd in the image for linux/$arch is not the one built from $TAG"
		rm "$work/image-$arch/usr/local/bin/$cmd"
	done
	cmp "$root/packaging/docker/obie.yaml" "$work/image-$arch/etc/obie/obie.yaml" ||
		die "the configuration in the image for linux/$arch is not that of $TAG"
	rm "$work/image-$arch/etc/obie/obie.yaml"
	# The directories the Dockerfile adds are empty by now.
	find "$work/base-$arch" "$work/image-$arch" -mindepth 1 -depth -type d -empty -delete
	diff -r --no-dereference "$work/base-$arch" "$work/image-$arch" ||
		die "the image for linux/$arch differs from its base image in more than OBIE's files"
	start=$("$CRANE" config --platform "linux/$arch" "$image@$digest" | jq -c '.config | [.Entrypoint, .Cmd, .User, .Healthcheck.Test]')
	[ "$start" = '[["/usr/local/bin/obied"],["--config","/etc/obie/obie.yaml"],"65532:65532",["CMD","/usr/local/bin/obiectl","--timeout","4s","status"]]' ] ||
		die "the image for linux/$arch starts something else: $start"
	environment=$("$CRANE" config --platform "linux/$arch" "$image@$digest" | jq -c '.config.Env')
	[ "$environment" = "$("$CRANE" config --platform "linux/$arch" "$base" | jq -c '.config.Env')" ] ||
		die "the image for linux/$arch sets other environment variables than its base image: $environment"
}

prepare() {
	online "$@"
	[ "$is_draft" = true ] || die "the release of $TAG is already published"
	[ "$(git -C "$root" rev-parse HEAD)" = "$(git -C "$root" rev-parse "$TAG^{commit}")" ] || die "check out $TAG first"
	[ -z "$(git -C "$root" status --porcelain)" ] || die "the checkout has local changes"
	INTEROP_CHECK=true "$here/interop-release.sh" || die "a release needs the cross-test with another implementation"

	mkdir "$work/draft"
	for name in $(printf '%s\n' "$release" | jq -r '.assets[].name'); do
		case "$name" in */* | .*) die "the draft has a file with the name $name" ;; esac
		download_asset "$release" "$name" "$work/draft/$name"
	done
	(cd "$work/draft" && sha256sum --quiet -c SHA256SUMS) || die "the files of the draft do not match its SHA256SUMS"
	only_listed "$work/draft/SHA256SUMS"

	# The Go version of go.mod, as in CI: another one builds other files.
	GOTOOLCHAIN=$(sed -n 's/^toolchain //p' "$root/go.mod")
	export GOTOOLCHAIN
	echo "sign-release: building $TAG again"
	make -C "$root" release VERSION="$version" >"$work/release.log" 2>&1 || {
		tail -n 20 "$work/release.log" >&2
		die "make release failed"
	}
	diff "$root/dist/release/SHA256SUMS" "$work/draft/SHA256SUMS" ||
		die "the draft is not what $TAG builds; do not sign it"

	rm -rf "$dir"
	mkdir -p "$dir"
	payloads "$dir"
	printf '%s\n' "$release" | jq -r .body | grep -qF "$image@$digest" ||
		die "the text of the release does not name the image $image@$digest"
	check_image amd64
	check_image arm64

	# Last, but before "sign" finds SHA256SUMS in <dir>.
	mkdir "$work/release"
	tar -xzf "$root/dist/release/obie-$version-linux-$(go env GOHOSTARCH).tar.gz" -C "$work/release"
	"$here/interop-release.sh" "$(find "$work/release" -name obied -type f -perm -u+x)" || die "the cross-test failed; do not sign $TAG"

	cp "$work/draft/SHA256SUMS" "$work/release-key.pub" "$here/sign-release.sh" "$dir/"
	echo "sign-release: the draft and the image $image@$digest are what $TAG builds."
	echo "sign-release: take $dir to the machine with the key and run there: ./sign-release.sh sign . <private key>"
}

attach() {
	online "$@"
	[ -f "$dir/image-index.json" ] || die "$dir holds nothing to attach; run prepare and sign first"
	for file in "$dir/SHA256SUMS" "$dir"/image-*.json; do
		[ -f "$file.sig" ] || die "$file is not signed yet; the release stays a draft"
		verified "$work/release-key.pub" "$file" || die "the signature of $file does not verify with the release key of $TAG"
	done
	# What was signed must still be what is there.
	download_asset "$release" SHA256SUMS "$work/SHA256SUMS"
	cmp "$dir/SHA256SUMS" "$work/SHA256SUMS" || die "the SHA256SUMS of the release changed since it was signed"
	only_listed "$dir/SHA256SUMS"
	mkdir "$work/now"
	payloads "$work/now"
	for file in image-index.json image-amd64.json image-arm64.json; do
		cmp "$dir/$file" "$work/now/$file" || die "the image $image:$version changed since it was signed"
		at="$image@$(jq -r '.critical.image."docker-manifest-digest"' "$dir/$file")"
		if ! verify_image "$at"; then
			openssl base64 -A -in "$dir/$file.sig" -out "$work/signature"
			"$COSIGN" attach signature --payload "$dir/$file" --signature "$work/signature" "$at"
			verify_image "$at" || die "the signature of $at does not verify in the registry"
		fi
		echo "sign-release: signed $at"
	done

	if ! has_asset "$release" SHA256SUMS.sig; then
		upload_asset "$release" "$dir/SHA256SUMS.sig"
	fi
	release=$(find_release)
	download_asset "$release" SHA256SUMS.sig "$work/SHA256SUMS.sig"
	verified "$work/release-key.pub" "$work/SHA256SUMS" || die "the SHA256SUMS.sig of the release does not verify"
	if [ "$is_draft" = true ]; then
		request PATCH "$api/repos/$REPO/releases/$(printf '%s\n' "$release" | jq -r .id)" \
			-H "Content-Type: application/json" -d '{"draft": false}' >/dev/null
		echo "sign-release: published $TAG"
	fi
	case "$version" in
	*-*) ;;
	*)
		# Not back to an older version, when this is a patch for an older line
		# or a second run.
		newest=$(newest)
		if [ "$newest" = "$version" ]; then
			"$CRANE" tag "$image@$digest" latest
			echo "sign-release: $image:latest is $version"
		else
			echo "sign-release: $image:latest stays where it is: $newest is published"
		fi
		;;
	esac
}

# verify_image <image@digest> tells whether the registry holds a signature of
# the image by the release key, for this version.
verify_image() {
	"$COSIGN" verify --key "$work/release-key.pub" --rekor-threshold=0 -a "version=$version" "$1" >/dev/null 2>&1
}

step=${1:-}
[ $# -eq 0 ] || shift
case "$step" in
prepare | attach) [ $# -eq 1 ] || [ $# -eq 2 ] || usage ;;
sign) [ $# -eq 2 ] || usage ;;
*) usage ;;
esac
"$step" "$@"
