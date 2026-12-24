#!/bin/sh
# Starts obied for the network check (README.md). It is also an example of
# what a command for another implementation does with the environment.
# OBIED names the program to check; by default it is built from this tree.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${INTEROP_DIR:?run this through test/interop}" "${INTEROP_LISTEN:?}"
if [ -z "${OBIED:-}" ]; then
	OBIED=$INTEROP_DIR/obied
	(cd "$root" && CGO_ENABLED=0 "${GO:-go}" build -o "$OBIED" ./cmd/obied)
fi

{
	cat <<YAML
node: {state_dir: $INTEROP_DIR/state}
admin: {socket: $INTEROP_DIR/obie.sock, socket_group: obie-interop-no-such-group}
metrics: {listen: "127.0.0.2:${INTEROP_LISTEN##*/}"}
mesh:
  listen: [$INTEROP_LISTEN]
  bootstrap:
YAML
	for address in ${INTEROP_DIAL:-}; do echo "    - $address"; done
} >"$INTEROP_DIR/obie.yaml"
mkdir -m 0700 "$INTEROP_DIR/state"
exec "$OBIED" --config "$INTEROP_DIR/obie.yaml"
