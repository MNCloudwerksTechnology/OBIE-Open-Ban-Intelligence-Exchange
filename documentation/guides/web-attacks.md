# Detecting attacks on WordPress behind Caddy

OBIE comes with three [Fail2Ban](../glossary.md#fail2ban) jails for a
WordPress website behind the web server Caddy, on the server itself or in
Docker. They recognize password guessing and scans for holes, and report
the attacker as a [verdict](../glossary.md#verdict) of your
[node](../glossary.md#node). All three are switched off until you switch
them on.

| Jail | Recognizes | Bans after | Reason and MITRE ID of the verdict |
|---|---|---|---|
| `obie-caddy-login` | failed logins on `wp-login.php` | 10 in 10 minutes | `password_bruteforce`, `T1110.001` |
| `obie-caddy-xmlrpc` | calls of `xmlrpc.php` | 20 in 10 minutes | `password_bruteforce`, `T1110.001` |
| `obie-caddy-scan` | requests for secrets, web shells, backups and known holes | 5 in 10 minutes | `web_scan`, `T1595.002` |

What they leave alone:

- A **page that is missing** does not count. Visitors, search engines and
  old links ask for many. The scan jail counts only what no page links to,
  such as `/.env`, `/wp-config.php.bak` or PHP files among the uploads.
- A **successful login** does not count, nor do nine wrong passwords.
- Requests from **private addresses** never count.

Keep `obie-caddy-xmlrpc` off if you use the WordPress app, Jetpack or
another service that works through `xmlrpc.php`. The log does not tell their
calls from guesses, so the jail would report the service.

## Requirements

- Fail2Ban 0.11 or newer and a running node on the same host, as for
  [every jail that reports](fail2ban.md#requirements).
- Caddy 2.8 or newer if a proxy or a content delivery network is in front
  of it. Without one, Caddy 2.6 will do.
- The files of the release. `install.sh` puts them into
  `/etc/fail2ban/filter.d` and `/etc/fail2ban/jail.d/obie-web.conf` if
  Fail2Ban is installed. If you installed Fail2Ban later, run `install.sh`
  again.

## Let Caddy write an access log

Add `log` to the site in the Caddyfile. Leave the format as it is: the jails
read Caddy's own JSON, with the request headers in it.

```caddyfile
www.example.org {
	log {
		output file /var/log/caddy/access.log
	}
	reverse_proxy 127.0.0.1:8080
}
```

If Caddy runs in Docker, let it write the same file into a directory of the
server, next to its other volumes:

```yaml
services:
  caddy:
    image: caddy:2
    ports: ["80:80", "443:443"]
    volumes:
      - ./Caddyfile:/etc/caddy/Caddyfile:ro
      - /var/log/caddy:/var/log/caddy
```

Restart Caddy, open the website once, and check that the log names your
address as `client_ip`:

```sh
sudo tail -n 1 /var/log/caddy/access.log
```

If it names a private address such as `172.18.0.1` instead, something in
between hides the visitors. With Docker that is often its helper
`docker-proxy`, or rootless Docker. The jails detect nothing then.

## Say what is in front of Caddy

The jails must not mistake a proxy for the attacker: a block of a content
delivery network would lock out many of your visitors. Only you know what is
in front of Caddy, so tell the jails with the filter's parameter `proxy`:

| `proxy` | Use it when | Effect |
|---|---|---|
| `none` | visitors connect to Caddy directly | Every request counts for the address it came from. A header that names another client is a forgery and is not believed. |
| not set | one proxy or content delivery network is in front, [set up as below](#behind-a-proxy) | The client that Caddy names counts. A request does not count if the proxy may not be trusted yet, or if the client may have chosen the address itself. |
| `chain` | several proxies in a row are in front, all in `trusted_proxies` with `trusted_proxies_strict` | As above, but the client may be further back in the chain. |

With any other value, the jail finds nothing, and the self-check says so.

Without the parameter, an attacker who connects to Caddy directly can avoid
the jails by adding such a header. So set `none` if nothing is in front, and
otherwise let the server accept web traffic only from the proxy.

## Switch the jails on

In `/etc/fail2ban/jail.local`:

```ini
[obie-caddy-login]
enabled = true

[obie-caddy-scan]
enabled = true
```

Set `logpath` in each jail if your log is elsewhere. Then check and restart
Fail2Ban:

```sh
sudo fail2ban-client -t
sudo systemctl restart fail2ban
sudo obied self-check
```

The self-check reads the last requests in the log. It says if the jails
cannot read it, and if a proxy hides your visitors.

If nothing is in front of Caddy, and only then, say so in each jail and
restart Fail2Ban again. Behind a proxy that Caddy does not know, this
setting would have the proxy reported:

```ini
[obie-caddy-login]
enabled = true
filter  = obie-caddy-login[proxy=none]

[obie-caddy-scan]
enabled = true
filter  = obie-caddy-scan[proxy=none]
```

The jail for `xmlrpc.php` takes both parameters:
`obie-caddy-login[page=xmlrpc, proxy=none]`.

The verdict lasts as long as the ban, 10 minutes by default. Raise `bantime`
in the jail if you want attackers to stay blocked longer.

To see what a filter finds in your log without banning anyone, use
Fail2Ban's own test:

```sh
sudo fail2ban-regex /var/log/caddy/access.log obie-caddy-scan
```

**In Docker**, Fail2Ban's own ban does not stop traffic to a published port.
Let OBIE block it, or send the ban to Docker's chain
([Containers](fail2ban.md#containers)).

## Behind a proxy

Caddy must know which addresses are your proxies. Only then does it take the
visitor's address from the header the proxy adds. In the global options at
the top of the Caddyfile:

```caddyfile
{
	servers {
		trusted_proxies static 198.51.100.10/32
		trusted_proxies_strict
	}
}
```

- **Name only the proxy.** Whoever connects from a trusted address can name
  any client.
- **Do not leave out `trusted_proxies_strict`.** Without it, Caddy believes
  the first address in `X-Forwarded-For`, which the visitor can write there.
  An attacker could then have someone else reported.
- **Put the proxy on the [allow-list](../glossary.md#allow-list)** as well,
  in `allowlist.cidrs`, or for a content delivery network as a
  [provider set](../operations/configuration.md#allowlist) in
  `allowlist.sets`. Your node then never reports or blocks it, even if Caddy
  forgets it. This is the only
  protection for a public proxy that adds no header at all: nothing in the
  log tells it from a visitor.
  Fail2Ban has a list of its own: add the proxy to `ignoreip` in
  `/etc/fail2ban/jail.local`, so that Fail2Ban does not ban it either.

If the proxy is missing in `trusted_proxies`, its requests carry a header
that Caddy does not follow. The jails skip them, nothing is reported, and
`sudo obied self-check` names the proxy. The warning ends an hour after the
last such request.

## What an address block cannot do behind a content delivery network

With a content delivery network (CDN) in front, every connection to your
server comes from the CDN. The attacker's address is only in a header inside
the request, which a firewall does not see. So:

- **The verdict is right, but your own block does nothing.** Neither OBIE nor
  Fail2Ban can stop that attacker on this server: no packet carries the
  address. The attacker goes on through the CDN.
- **Never block the CDN instead.** That would lock out your visitors.
- **The verdict still helps others.** A server that the attacker reaches
  directly can block the address, and so can this one when the attacker
  comes to another port, such as SSH.
- **To stop the attacker here, block at the CDN.** Use its firewall rules or
  its rate limits. OBIE does not do that for you.
- **Let only the CDN reach your web ports.** Otherwise attackers go around it.

The same holds for every proxy on another machine. A proxy on the same
server is different: visitors connect to that server, so the block works.

## What the jails do not see

- Guesses on other login forms, such as the customer login of a shop.
- Attacks spread over many addresses, each below the limit.
- Attacks that look like normal requests. A filter of the log is no
  replacement for updates.
- Web servers other than Caddy. Fail2Ban brings filters for nginx and
  Apache, such as `nginx-botsearch`
  ([jail parameters](fail2ban.md#jail-parameters)). They do not check for
  proxies.

One [verdict](fail2ban.md) per address is kept. If someone scans and guesses
passwords within the same minute, the verdict names what was found first.
