#!/bin/sh
# Checks the Fail2Ban action action.d/obie.conf, the filters and the web
# jails against the Fail2Ban of real distributions (make fail2ban-versions).
# For each image, it starts a container, installs the distribution's
# Fail2Ban, and runs the tests of server_test.go, web_test.go and
# TestFail2BanAcceptsAction (action_test.go) in it: a real fail2ban-server
# bans, unbans and restarts with the action and a fake obiectl, and
# fail2ban-regex tests the filters with recorded lines.
# It prints one line per image and fails if any image fails.
#
# Usage: check-versions.sh [image...]   (default: $IMAGES below)
# Needs go, docker and network access to the distributions' package mirrors.
set -eu

IMAGES=${IMAGES:-"debian:12 debian:13 ubuntu:22.04 ubuntu:24.04 ubuntu:26.04 alpine:3.22 rockylinux/rockylinux:9"}

# inside runs in the container: installs Fail2Ban and runs the tests.
inside() {
	if command -v apt-get >/dev/null; then
		apt-get update -qq >/dev/null
		DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends fail2ban bsdutils >/dev/null
	elif command -v apk >/dev/null; then
		apk add -q fail2ban >/dev/null
	elif command -v dnf >/dev/null; then
		dnf install -y -q epel-release >/dev/null
		dnf install -y -q fail2ban-server util-linux >/dev/null
	else
		echo "no known package manager" >&2
		return 1
	fi
	version=$(fail2ban-client --version 2>&1 | sed -n 's/^Fail2Ban v\{0,1\}//p' | head -n 1)
	cd /obie
	OBIE_REQUIRE_FAIL2BAN=1 /check/action.test -test.v -test.run '^(TestActionWithRealFail2Ban|TestFail2BanAcceptsAction|TestWebFilters|TestWebFiltersUnknownValue|TestWebFiltersLongLine|TestWebJails)$'
	echo "Fail2Ban $version: ok"
}

if [ "${1:-}" = --inside ]; then
	inside
	exit
fi

dir=$(cd "$(dirname "$0")" && pwd)
check=$(mktemp -d)
trap 'rm -rf "$check"' EXIT
(cd "$dir" && CGO_ENABLED=0 go test -c -o "$check/action.test" .)
chmod -R a+rX "$check"
[ $# -gt 0 ] || set -- $IMAGES
failed=0
for image in "$@"; do
	if out=$(docker run --rm -v "$dir:/obie:ro,z" -v "$check:/check:ro,z" "$image" sh /obie/check-versions.sh --inside 2>&1); then
		echo "$image: $(printf '%s\n' "$out" | tail -n 1)"
	else
		echo "$image: FAILED" >&2
		printf '%s\n' "$out" | sed 's/^/  /' >&2
		failed=1
	fi
done
exit "$failed"
