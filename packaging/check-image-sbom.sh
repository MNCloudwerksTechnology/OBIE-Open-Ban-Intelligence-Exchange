#!/bin/sh
# Checks that a pushed image carries, for each platform, a component list
# (SBOM attestation) that names OBIE's own modules and the packages of the
# base image. Reads the registry only.
#
# Usage: check-image-sbom.sh <image>[:<tag>|@<digest>]
# Environment: PLATFORMS (default "linux/amd64 linux/arm64"). Needs docker
# with buildx, and jq.
set -eu

image=${1:?usage: check-image-sbom.sh <image>}
for platform in ${PLATFORMS:-linux/amd64 linux/arm64}; do
	sbom=$(docker buildx imagetools inspect "$image" --format "{{json (index .SBOM \"$platform\")}}") || exit 1
	count() {
		printf '%s\n' "$sbom" | jq --arg purl "$1" \
			'[.SPDX.packages[]? | select(any(.externalRefs[]?; .referenceLocator | startswith($purl)))] | length'
	}
	modules=$(count pkg:golang/)
	base=$(count pkg:deb/)
	if [ "$modules" -eq 0 ] || [ "$base" -eq 0 ]; then
		echo "check-image-sbom: $image for $platform lists $modules Go modules and $base packages of the base image; both must be there" >&2
		exit 1
	fi
	echo "check-image-sbom: $platform: $modules Go modules, $base packages of the base image"
done
