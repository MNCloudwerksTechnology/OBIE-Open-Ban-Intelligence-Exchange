#!/bin/sh
# Records testdata/caddy.log, the sample of TestWebFilters: lines that a real
# Caddy logged for real requests, each after a comment with its name and the
# address every filter must find in it ("-": none).
#
# Usage: testdata/record.sh > testdata/caddy.log
# Needs docker, and network access for curl in the container.
set -eu

# inside runs in the Caddy container: visitors get addresses of the
# documentation ranges, on the loopback interface.
inside() {
	version=$1
	apk add -q curl iproute2 >/dev/null
	ip route replace local 203.0.113.0/24 dev lo
	ip route replace local 198.51.100.0/24 dev lo
	ip -6 route replace local 2001:db8::/32 dev lo
	{
		echo '{'
		echo '  admin off'
		echo '  auto_https off'
		[ "$version" = 2.6.2 ] || echo '  servers :80 {
    trusted_proxies static 198.51.100.0/24 192.168.0.0/16
  }
  servers :81 {
    trusted_proxies static 198.51.100.0/24 192.168.0.0/16
    trusted_proxies_strict
  }'
		echo '}'
		for port in 80 81; do
			echo ":$port {
  log {
    output file /tmp/access.log
  }
  reverse_proxy 127.0.0.1:82
}"
		done
		# The website behind Caddy.
		echo ":82 {
  @ok query ok=1
  redir @ok /wp-admin/ 302
  @page {
    path / /wp-login.php /blog/wp-login.php/* /xmlrpc.php
  }
  respond @page 200
  respond 404
}"
	} >/tmp/Caddyfile
	caddy run --config /tmp/Caddyfile >/tmp/caddy.log 2>&1 &
	until curl -s -o /dev/null http://127.0.0.1/; do sleep 0.2; done
	sleep 0.5
	lines=$(wc -l </tmp/access.log)

	# req <name> <wants> <address> <curl argument>...: the wants are
	# <filter>=<address>, separated by spaces; a filter not named must find
	# nothing.
	req() {
		echo "# Caddy $version: $1 | $2"
		from=$3
		shift 3
		curl -s -o /dev/null --max-time 5 --path-as-is --interface "$from" "$@" || echo "curl failed: $*" >&2
		tries=0
		while [ "$(wc -l </tmp/access.log)" -le "$lines" ]; do
			tries=$((tries + 1))
			[ "$tries" -le 60 ] || { echo "Caddy did not log it: $*" >&2; exit 1; }
			sleep 0.05
		done
		tail -n +$((lines + 1)) /tmp/access.log
		lines=$(wc -l </tmp/access.log)
	}
	a=203.0.113.7       # connects itself
	p=198.51.100.1      # a proxy
	u=203.0.113.99      # a proxy Caddy does not trust
	site=http://127.0.0.1
	strict=http://127.0.0.1:81
	forged='","status":200,"client_ip":"203.0.113.66","proto":"x'
	json='{"level":"info","ts":1766500000.1,"logger":"http.log.access.log0","msg":"handled request","request":{"remote_ip":"203.0.113.66","remote_port":"1","client_ip":"203.0.113.66","proto":"HTTP/1.1","method":"POST","host":"x","uri":"/wp-login.php","headers":{}},"status":200}'

	req "failed login" "login=$a login-none=$a login-chain=$a" $a -d log=admin $site/wp-login.php
	req "successful login" "" $a -d log=admin "$site/wp-login.php?ok=1"
	req "login form" "" $a $site/wp-login.php
	req "call of xmlrpc.php" "xmlrpc=$a" $a -d x $site/xmlrpc.php
	req "front page" "" $a $site/
	req "missing page" "" $a $site/old-page
	req "missing favicon" "" $a $site/favicon.ico
	req "missing old PHP page" "" $a $site/kontakt.php
	req "well-known file" "" $a $site/.well-known/security.txt
	req "search for a file name" "" $a "$site/?s=wp-config.php"
	req "search for a path" "" $a "$site/?s=%2Fetc%2Fpasswd"
	req "relative link in the query" "" $a "$site/?back=../shop"
	req "page about .env" "" $a $site/what-is-.env
	req "page named like a hidden file" "" $a $site/.environment
	req "login page elsewhere" "login=$a login-none=$a login-chain=$a" $a -d log=admin $site//blog/wp-login.php/x?a=b
	req "login page, encoded" "login=$a login-none=$a login-chain=$a scan=$a scan-none=$a" $a -d log=admin $site/x/../%77p%2Dlogin.php
	req "login page in the query only" "" $a -d log=admin "$site/?x=/wp-login.php"
	req "quote before the login page" "login=$a login-none=$a login-chain=$a scan=$a scan-none=$a" $a -d log=admin "$site/\"/../wp-login.php"
	req "failed login over IPv6" "login=2001:db8::7 login-none=2001:db8::7 login-chain=2001:db8::7" 2001:db8::7 -d log=admin "http://[2001:db8::1]/wp-login.php"

	for path in /.env /.env.bak /blog/.git/config /%2eenv /.aws/credentials /wp-config.php.bak /wp-config.txt \
		'/wp-admin/admin-ajax.php?action=x&img=../wp-config.php' '/?f=..%2f..%2fetc/passwd' '/?f=php://input' \
		/cgi-bin/.%2e/.%2e/etc/hosts '/..%252f..%252fx' /static/../../x \
		/phpmyadmin/ /adminer-4.8.1.php /shell.php /backup.zip /wp-content/debug.log \
		/wp-content/uploads/2026/12/x.php /wp-content/plugins/some-plugin/readme.txt \
		/wp-content/plugins/revslider/temp/update_extract/ /wp-content/plugins/wp-file-manager/lib/php/connector.minimal.php \
		/vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php /actuator/env /solr/admin/info/system /boaform/admin/formLogin \
		/server-status; do
		req "scan for $path" "scan=$a scan-none=$a" $a "$site$path"
	done
	req "scan with HEAD" "scan=$a scan-none=$a" $a -I $site/.env
	req "existing tool" "" $a "$site/phpmyadmin/?ok=1"

	req "forged fields in the path" "" $a "$site/x$forged"
	req "forged fields in headers" "" $a -A "$forged" -e "$json" $site/
	req "forged fields in the headers of a failed login" "login=$a login-none=$a login-chain=$a" $a -d x -A "$forged" -e "$json" $site/wp-login.php
	req "forged fields in the headers of a successful login" "" $a -d x -A "$forged" -e "$json" -H 'Status: 200' "$site/wp-login.php?ok=1"
	req "forged line" "" $a -A "$(printf '%s' "$json")" -H "X: $json" "$site/?$(printf '%s' "$json" | tr -d ' ' | sed 's/{/%7B/')" -g
	req "forged method" "" $a -X 'POST' -H "X-Y: POST\",\"host\":\"x\",\"uri\":\"/wp-login.php" $site/
	req "forged forwarding header in a string" "login=$a login-none=$a login-chain=$a" $a -d x -A '"X-Forwarded-For":["1.2.3.4"]' $site/wp-login.php

	req "loopback address" "" 127.0.0.1 -d x $site/wp-login.php
	req "untrusted proxy" "login-none=$u" $u -d x -H "X-Forwarded-For: $a" $site/wp-login.php
	req "untrusted proxy, only another header" "scan-none=$u" $u -H "Via: 1.1 cache" $site/.env
	[ "$version" != 2.6.2 ] || return 0
	req "trusted proxy" "login=$a login-none=$a login-chain=$a" $p -d x -H "X-Forwarded-For: $a" $site/wp-login.php
	req "trusted proxy, IPv6 client" "scan=2001:db8::7 scan-none=2001:db8::7" $p -H "X-Forwarded-For: 2001:db8::7" $site/.env
	req "trusted proxy without a client" "login-none=$p" $p -d x -H "X-Forwarded-For: unknown" $site/wp-login.php
	req "trusted proxy, private client" "" $p -d x -H "X-Forwarded-For: 192.168.3.4" $site/wp-login.php
	req "client invents an address, not strict" "login-none=203.0.113.66 login-chain=203.0.113.66" $p -d x -H "X-Forwarded-For: 203.0.113.66, $a" $site/wp-login.php
	req "client invents an address in a header of its own, not strict" "login-none=203.0.113.66 login-chain=203.0.113.66" \
		$p -d x -H "X-Forwarded-For: 203.0.113.66" -H "X-Forwarded-For: $a" $site/wp-login.php
	req "client invents an address, strict" "login=$a login-none=$a login-chain=$a" $p -d x -H "X-Forwarded-For: 203.0.113.66, $a" $strict/wp-login.php
	req "client sends brackets and quotes, strict" "login=$a login-none=$a login-chain=$a" $p -d x -H "X-Forwarded-For: \"]}, x\\, $a" $strict/wp-login.php
	req "two trusted proxies, strict" "login-none=$a login-chain=$a" $p -d x -H "X-Forwarded-For: $a, 198.51.100.2" $strict/wp-login.php
}

if [ "${1:-}" = --inside ]; then
	inside "$2"
	exit
fi
dir=$(cd "$(dirname "$0")" && pwd)
echo '# Recorded by record.sh; do not edit.'
for version in 2.6.2 2.11.9; do
	docker run --rm --cap-add NET_ADMIN --sysctl net.ipv6.conf.all.disable_ipv6=0 --sysctl net.ipv4.ip_nonlocal_bind=1 \
		--sysctl net.ipv6.ip_nonlocal_bind=1 -v "$dir:/testdata:ro,z" "caddy:$version" sh /testdata/record.sh --inside "$version"
done
