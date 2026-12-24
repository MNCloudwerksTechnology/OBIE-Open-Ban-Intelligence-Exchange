#!/bin/sh
# Checks the units in packaging/systemd with systemd-analyze: `verify` must
# pass without a single warning, and the offline `security` exposure score
# of each must not exceed MAX_EXPOSURE (default 3.0).
#
# Usage: check-unit.sh <bin-dir>
#
# <bin-dir> holds a built obied: verify requires the unit's executables to
# exist, so the check runs on copies of the units whose /usr/local/bin paths
# point there.
set -eu

bin_dir=${1:?usage: check-unit.sh <bin-dir>}
max_exposure=${MAX_EXPOSURE:-3.0}
dir=$(dirname "$0")
units="obied.service obied-restore.service"

if ! command -v systemd-analyze >/dev/null 2>&1; then
	echo "check-unit: systemd-analyze not found; it ships with systemd" >&2
	exit 1
fi
if [ ! -x "$bin_dir/obied" ]; then
	echo "check-unit: $bin_dir/obied not found; run make build first" >&2
	exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
bin_abs=$(cd "$bin_dir" && pwd)
paths=
for unit in $units; do
	sed "s#/usr/local/bin/#$bin_abs/#g" "$dir/$unit" >"$tmp/$unit"
	paths="$paths $tmp/$unit"
done

# verify reports unknown or invalid settings as warnings with exit code 0,
# so any output is a failure. verify also loads units of the host that ours
# refers to; a warning that names a line in one of those files is about the
# host and only shown.
# shellcheck disable=SC2086 # one word per unit
out=$(systemd-analyze verify $paths 2>&1) || {
	echo "$out" >&2
	echo "check-unit: systemd-analyze verify failed" >&2
	exit 1
}
host='^/(usr/lib|lib|etc|run)/systemd/[^:]+:[0-9]+: '
echo "$out" | grep -E "$host" | sed 's/^/check-unit: about the host: /' || true
out=$(echo "$out" | grep -vE "$host" || true)
if [ -n "$out" ]; then
	echo "$out" >&2
	echo "check-unit: systemd-analyze verify reported problems" >&2
	exit 1
fi
echo "check-unit: systemd-analyze verify passed"

# --threshold is the exposure times 10.
threshold=$(echo "$max_exposure" | awk '{ printf "%d", $1 * 10 }')
for unit in $units; do
	out=$(systemd-analyze security --offline=yes --threshold="$threshold" "$tmp/$unit" 2>&1) || {
		echo "$out" >&2
		echo "check-unit: exposure of $unit above $max_exposure" >&2
		exit 1
	}
	echo "$out" | grep 'Overall exposure level'
done
