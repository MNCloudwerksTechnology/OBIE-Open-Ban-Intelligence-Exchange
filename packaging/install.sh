#!/bin/sh
# Installs OBIE from an extracted release tarball:
#
#   tar -xzf obie-<version>-linux-<arch>.tar.gz
#   cd obie-<version>-linux-<arch>
#   sudo ./install.sh
#
# It creates the system user and group obie, installs obied and obiectl
# into $PREFIX/bin, their manual pages and bash, zsh and fish completions
# below $PREFIX/share, the example configuration as /etc/obie/obie.yaml
# (only if there is none; the current example always goes to
# /etc/obie/obie.yaml.example), the systemd units obied.service and
# obied-restore.service and, if Fail2Ban is installed, its action obie.conf and
# its filters and jails for websites, which are switched off.
# Running it again upgrades the binaries, the manual pages, the completions,
# the units and the Fail2Ban files, enables obied-restore.service if that is
# new and obied is enabled,
# and changes nothing else, so it is also the upgrade path. It never starts
# or restarts obied. A power loss meanwhile leaves the old or the new version of
# each file; when it exits with 0, the new ones are on disk.
#
# Environment:
#   PREFIX   installation prefix of the binaries, manual pages and
#            completions (default /usr/local)
#   DESTDIR  stage everything below this directory instead of /, e.g. for
#            packaging; user and group, ownership and systemctl are skipped
set -eu

PREFIX=${PREFIX:-/usr/local}
DESTDIR=${DESTDIR:-}
src=$(cd "$(dirname "$0")" && pwd)

bindir="$DESTDIR$PREFIX/bin"
sharedir="$DESTDIR$PREFIX/share"
confdir="$DESTDIR/etc/obie"
unitdir="$DESTDIR/etc/systemd/system"
f2bdir="$DESTDIR/etc/fail2ban"

log() { echo "install.sh: $*"; }
die() {
	echo "install.sh: $*" >&2
	exit 1
}

# A power loss must not leave a file half written: put MODE SOURCE TARGET
# [OWNER] installs it as $tmp, and place TARGET brings that onto the disk
# before it replaces the target.
tmp=
trap '[ -z "$tmp" ] || rm -f "$tmp"' EXIT
place() {
	sync "$tmp" || die "cannot write $tmp to disk; $1 is unchanged"
	mv -f "$tmp" "$1"
	tmp=
}
put() {
	tmp="$3.tmp"
	install -m "$1" "$2" "$tmp"
	[ -z "${4:-}" ] || chown "$4" "$tmp"
	place "$3"
}

case "${1:-}" in
"") ;;
-h | --help)
	sed -n '2,/^set -eu/p' "$0" | sed '$d; s/^# \{0,1\}//'
	exit 0
	;;
*) die "unexpected argument $1; see --help" ;;
esac

case "$PREFIX" in
/*) ;;
*) die "PREFIX must be an absolute path, got '$PREFIX'" ;;
esac
case "$PREFIX" in
*[\#\&\ ]* | /home/* | /root/*)
	die "PREFIX must not contain spaces, # or & nor lie below /home or /root (the unit sets ProtectHome), got '$PREFIX'"
	;;
esac

# The manual pages and completion scripts, below share/ in the tarball and
# below $PREFIX/share once installed, where man and the shells look for them.
docs="man/man1/obied.1 man/man1/obiectl.1
bash-completion/completions/obied bash-completion/completions/obiectl
zsh/site-functions/_obied zsh/site-functions/_obiectl
fish/vendor_completions.d/obied.fish fish/vendor_completions.d/obiectl.fish"

# OBIE's action, and its filters and jails for websites, below fail2ban/ in
# the tarball and below /etc/fail2ban once installed.
f2bfiles="action.d/obie.conf filter.d/obie-caddy-common.conf filter.d/obie-caddy-login.conf
filter.d/obie-caddy-scan.conf jail.d/obie-web.conf"

for f in bin/obied bin/obiectl etc/obie.yaml systemd/obied.service systemd/obied-restore.service; do
	[ -f "$src/$f" ] || die "$src/$f is missing; run install.sh from an extracted release tarball"
done
for f in $f2bfiles; do
	[ -f "$src/fail2ban/$f" ] || die "$src/fail2ban/$f is missing; run install.sh from an extracted release tarball"
done
for f in $docs; do
	[ -f "$src/share/$f" ] || die "$src/share/$f is missing; run install.sh from an extracted release tarball"
done
if [ -z "$DESTDIR" ] && [ "$(id -u)" -ne 0 ]; then
	die "must run as root (or with DESTDIR set)"
fi

# The system user and group that run obied; members of the group may use
# obiectl.
if [ -z "$DESTDIR" ]; then
	if ! getent group obie >/dev/null; then
		groupadd --system obie
		log "created group obie"
	fi
	if ! getent passwd obie >/dev/null; then
		nologin=$(command -v nologin || echo /usr/sbin/nologin)
		useradd --system --gid obie --home-dir /var/lib/obie --no-create-home \
			--shell "$nologin" --comment "OBIE node daemon" obie
		log "created user obie"
	fi
fi

install -d -m 0755 "$bindir"
for b in obied obiectl; do
	put 0755 "$src/bin/$b" "$bindir/$b"
done
log "installed obied and obiectl into $bindir"

for f in $docs; do
	install -d -m 0755 "$sharedir/${f%/*}"
	put 0644 "$src/share/$f" "$sharedir/$f"
done
log "installed the manual pages and bash, zsh and fish completions below $sharedir"

# obie.yaml is readable by root and the obie group only: it may name
# internal networks. An existing obie.yaml is never touched.
install -d -m 0755 "$confdir"
put 0644 "$src/etc/obie.yaml" "$confdir/obie.yaml.example"
if [ -e "$confdir/obie.yaml" ]; then
	log "kept $confdir/obie.yaml; the current example is $confdir/obie.yaml.example"
else
	owner=root:obie
	[ -z "$DESTDIR" ] || owner=
	put 0640 "$src/etc/obie.yaml" "$confdir/obie.yaml" "$owner"
	log "installed $confdir/obie.yaml"
fi

install -d -m 0755 "$unitdir"
# Whether this release brings the boot step: it is enabled then, but not
# again on later upgrades, so that an operator can switch it off.
new_restore=1
[ ! -e "$unitdir/obied-restore.service" ] || new_restore=
for unit in obied-restore.service obied.service; do
	tmp="$unitdir/$unit.tmp"
	sed "s#/usr/local/bin/#$PREFIX/bin/#g" "$src/systemd/$unit" >"$tmp"
	chmod 0644 "$tmp"
	place "$unitdir/$unit"
	log "installed $unitdir/$unit"
done

if [ -d "$f2bdir/action.d" ]; then
	for f in $f2bfiles; do
		install -d -m 0755 "$f2bdir/${f%/*}"
		put 0644 "$src/fail2ban/$f" "$f2bdir/$f"
	done
	log "installed the Fail2Ban action $f2bdir/action.d/obie.conf (override it in obie.local)"
	log "installed Fail2Ban jails for websites, switched off: $f2bdir/jail.d/obie-web.conf"
else
	log "Fail2Ban not found; its action, filters and jails are in $src/fail2ban"
fi

# The renames, too, must survive a power loss from here on.
sync_all() { sync || die "cannot write everything to disk; run install.sh again"; }

# Only where systemd runs: in an image build or a container without it,
# daemon-reload would fail after everything is installed.
if [ -z "$DESTDIR" ] && [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	# A node enabled before obied-restore.service existed.
	if [ -n "$new_restore" ] && systemctl is-enabled --quiet obied; then
		systemctl enable --quiet obied-restore
		log "enabled obied-restore.service: it restores the stored blocks at boot, before the network starts"
	fi
	if systemctl is-active --quiet obied; then
		sync_all
		log "obied is running; restart it to use the new version: systemctl restart obied"
		exit 0
	fi
fi

sync_all
cat <<EOF
install.sh: done. Next steps:
  1. Answer a few questions to write /etc/obie/obie.yaml:
       $PREFIX/bin/obied setup
     (or review the file yourself and check it:
       $PREFIX/bin/obied --config /etc/obie/obie.yaml --check-config)
  2. Start the node:  systemctl enable --now obied
  3. Let it check itself; every problem comes with the next step:
       $PREFIX/bin/obied self-check
  4. Use obiectl as root or as a member of the group obie:
     usermod -aG obie <user>; obiectl status
  Every command explains itself: obiectl --help, man obiectl
EOF
