# ADR 0049: Web jails count a client address only if nobody could have invented it

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4039](https://openproject.niew.dev/work_packages/4039)
- **Builds on:** [ADR 0012](0012-local-verdict-reporting.md) (the Fail2Ban
  action), [ADR 0027](0027-setup-assistant-and-self-check.md) (the
  self-check), [ADR 0041](0041-reports-follow-the-allow-list.md) (the
  allow-list refuses reports)

## Context

OBIE shipped an action for Fail2Ban, but no rules that detect anything. An
operator who wants to report attacks on a website writes them alone, and two
mistakes are easy. A rule that does not match detects nothing, silently. A
rule that reads the wrong address reports the proxy or content delivery
network in front, and every node that trusts the report locks out that
network's visitors.

The log cannot settle who is a proxy. A request with a forwarding header from
an address the web server does not trust is either a visitor who came through
a proxy missing in the configuration, or an attacker who added the header.

## Decision

- **Filters for Caddy's JSON access log**, and jails that use them, switched
  off. JSON escapes quotes, and Caddy writes its fields in a fixed order, so
  an expression anchored at the start of the line cannot be misled by a path,
  a host or a header. Common log formats carry no forwarding header; a wrong
  proxy would go unnoticed there, so there is no filter for them.
- **Two behaviors, two reasons.** Password guessing is reported as
  `password_bruteforce` with `T1110.001`, scans as `web_scan` with
  `T1595.002`. `xmlrpc.php` has a jail of its own, because services use it
  legitimately and its answers do not tell them from guesses.
- **Scans are known by what is asked for**, not by the number of missing
  pages: search engines and visitors of a site with broken links cause those.
- **A doubtful address does not count.** By default, the filters leave out
  requests with a forwarding header that Caddy did not follow, and requests
  whose client is not the last address of `X-Forwarded-For`, which Caddy
  without `trusted_proxies_strict` takes from the client. Private addresses
  never count.
- **The operator resolves the doubt.** `proxy=none` says that nothing is in
  front, so that a forged header protects nobody; `proxy=chain` says that
  several trusted proxies are.
- **The self-check reads the last hour of the log** that a web jail uses, by
  the same rules, and names the proxy, a missing `trusted_proxies_strict`, a
  log in another form and a ban of an address on the allow-list. Except for
  a log that cannot be read, these are warnings: a client can forge what
  they rest on, and must not decide the exit status.

## Alternatives

- **Report the address of the connection and rely on the allow-list.** A
  proxy that is not listed would be reported to every peer.
- **Count a request with a forwarding header against its sender by
  default.** Attackers could not hide behind the header, but one forgotten
  proxy would be published. Missing an attack harms one server; a wrong
  verdict harms the visitors of many.
- **A list of known content delivery networks in OBIE.** It ages with every
  release and does not know private proxies. An operator lists such a network
  as a provider set ([ADR 0046](0046-hosts-and-provider-sets-in-the-allow-list.md)).

## Consequences

- Until an operator sets `proxy=none`, an attacker can stay undetected with a
  forged header. The self-check says that such requests are left out, and the
  guide sets the parameter as its own step.
- An operator who sets `proxy=none` although a proxy is in front, and does
  not list it, has it reported. The self-check warns once most requests
  carry a forwarding header.
- A public proxy that adds no header and is not on the allow-list looks like
  a visitor and would be reported, even if Caddy trusts it. The guide asks to
  put every proxy on the allow-list.
- With an unknown value of `proxy`, such as a typing error, a filter matches
  nothing, and the self-check reports a problem: Fail2Ban itself would accept
  the value and drop the rules that protect proxies.
- Behind a content delivery network the verdict is right, but no packet
  carries the address: only the network itself can block it there.
- A web page can make its visitors' browsers send requests to another site.
  The thresholds and the peers' quorum limit what such requests can cause.
