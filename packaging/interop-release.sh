#!/bin/sh
# Checks before a release that obied and another implementation of obie/0.1
# still understand each other on the network: each alone, then both in a row
# (test/interop/README.md). It stops with an error if one check fails or if
# it is not told what to check against.
#
# Usage: interop-release.sh [<obied>]   the program to release; default: built
#                                       from this tree
# Environment:
#   INTEROP_NAME    name and version of the other implementation, "x 1.2.3".
#                   It is only printed here. Nothing about it is published.
#   INTEROP_TARGET  command that starts it, or
#   INTEROP_NODE    address of a node that runs it: /ip4/.../tcp/.../p2p/...
#   INTEROP_KEYS    file with the keys of the probes, for a node that admits
#                   listed peers only
#   INTEROP_CHECK   true: only see whether the environment is complete
set -eu

die() {
	echo "interop-release: $*" >&2
	exit 1
}

[ -n "${INTEROP_NAME:-}" ] || die "INTEROP_NAME must be the name and version of the other implementation"
case "$INTEROP_NAME" in *[0-9]*) ;; *) die "INTEROP_NAME names no version: $INTEROP_NAME" ;; esac
[ -n "${INTEROP_TARGET:-}${INTEROP_NODE:-}" ] || die "set INTEROP_TARGET to the command that starts $INTEROP_NAME, or INTEROP_NODE to its address"
[ -z "${INTEROP_TARGET:-}" ] || [ -z "${INTEROP_NODE:-}" ] || die "set only one of INTEROP_TARGET and INTEROP_NODE"
[ "${INTEROP_CHECK:-}" != true ] || exit 0

root=$(cd "$(dirname "$0")/.." && pwd)
if [ $# -gt 0 ]; then
	OBIED=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
	export OBIED
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
(cd "$root" && "${GO:-go}" build -o "$work/interop" ./test/interop) || die "the network check does not build"
set -- -target "'$root/test/interop/obied.sh'"
if [ -n "${INTEROP_TARGET:-}" ]; then
	"$work/interop" "$@" -target "$INTEROP_TARGET" || die "obied and $INTEROP_NAME do not understand each other; do not release"
else
	"$work/interop" "$@" || die "obied fails the network check; do not release"
	set -- -node "$INTEROP_NODE"
	[ -z "${INTEROP_KEYS:-}" ] || set -- "$@" -keys "$INTEROP_KEYS"
	"$work/interop" "$@" || die "$INTEROP_NAME fails the network check; do not release"
fi
echo "interop-release: passed with $INTEROP_NAME"
