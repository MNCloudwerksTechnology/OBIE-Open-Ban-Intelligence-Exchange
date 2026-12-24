# ADR 0048: The admin API is a stable interface with read-only access

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4032](https://openproject.niew.dev/work_packages/4032)
- **Amends:** [ADR 0003](0003-daemon-lifecycle-and-admin-api.md) (the types
  of the API were internal), [ADR 0012](0012-local-verdict-reporting.md) (who
  may use the socket),
  [ADR 0045](0045-service-readiness-and-reload-result.md) (the answer of the
  reload call)

## Context

A program that manages nodes has to change the configuration, see whether the
node took it, and later prove that it still runs. The admin API was declared
internal: it could change with every release. A rejected reload answered with
text. The status did not say which configuration runs, whether the last reload
failed or what waits for a restart; only the web console did. And everyone who
may read the status may also block and unblock, so a monitoring agent had to
be trusted with everything.

## Decision

### Stable calls

- **What is stable.** Every call of the admin API but the two of the web
  console (`GET /v1/console`, `POST /v1/console/token`), which serve
  `obiectl console` only. The fields of a call are stable with it. The texts
  for people are not: messages, reasons, `detail`.
- **A description for machines.**
  [`admin-api-1.openapi.json`](../spec/admin-api-1.openapi.json) (OpenAPI
  3.1) lists the stable calls with their class, parameters, bodies and
  answers. It is generated from the declaration of the calls in
  `internal/admin/calls.go` and from the Go types that the API encodes. The
  router serves no call that is not declared there.
- **Checked in CI** by `make test`: the committed file is what the code
  generates; the code breaks nothing the committed file promises; and a
  running node's answers to every call have the form described. The generator
  refuses to overwrite the file with one that breaks it.
- **What may change at any time.** New calls, new optional parameters and
  request fields, new fields in answers, a field that was sometimes missing
  and now always comes, and new values in open lists such as subsystems,
  `origin` and `action`. A client ignores what it does not know.
- **How a call or field is retired.** A release marks it `deprecated` in the
  description and names the replacement in the changelog. It keeps working
  for at least two further minor releases and at least six months. Then a
  minor release may remove it. A call is marked through `Deprecated` in its
  declaration, and the check lets only marked calls go. To remove a field or
  change its meaning, a new call takes the place of the old one, which is
  retired. A change to most calls at once gets a new prefix, `/v2/`, next to
  `/v1/` for the same time.
- **Exception.** A call that endangers nodes may be changed at once; the
  release notes then say so first.

### Reload and status

- The answer to `POST /v1/reload` also has the `digest` and the load time of
  the configuration that now runs. A rejection is JSON: `error` is the text
  with every problem, `problems` lists them with file, key and line. The
  problems of the configuration file, its roster files and its allow-list
  files come together, not only those of the first bad file. Of each roster
  and allow-list file they are the first 20 and the number of the rest.
  `obiectl reload --json` prints either; `obied --check-config` names the
  same problems.
- `GET /v1/status` has `configuration`: digest, load time, the last reload,
  the last rejected one with its problems, and the keys that wait for a
  restart. The rejected one stays after a later reload succeeds;
  `last_reload.success` says how things stand. The metrics
  `obie_config_last_reload_success` and
  `obie_config_last_reload_timestamp_seconds` show the last reload.
- **The digest** is a SHA-256 of the values of all settings that are in
  effect, the roster entries and the content of the allow-list files. How the
  YAML is written does not count. Of `allowlist.hosts` and `allowlist.sets`
  ([ADR 0046](0046-hosts-and-provider-sets-in-the-allow-list.md)) only the
  names and paths count: the node looks up their content by itself, so it
  changes without a new configuration. For the same reason a bad provider set
  is no problem of a reload. The digest is for comparing with an earlier answer
  of the same node, or with another node of the same version: a new version
  knows other settings, so its digest differs. It has no key and is no proof
  of origin.

### Access classes

- Every call has one class. **read** changes nothing and hands out no
  credential. **change** changes what the node does or publishes, which
  includes reloading. **console token** hands out the token of the web
  console, whose holder may change everything.
- Root, `obied`'s own user and the members of `admin.socket_group` may make
  every call, as before. The members of the new, optional
  `admin.read_only_group` may make those of the class read; the others answer
  403. Whoever is in both groups keeps all rights.
- The console's calls stay closed to readers as a whole. What else they say,
  whether and where the console serves, is in the status.
- **The socket stays closed to everyone else.** At start `obied` gives the
  read-only group an entry in the POSIX access control list of the socket
  and, if needed, the right to pass its directory. The mode stays 0660. Then
  every request is checked against the peer's credentials, as before.
- A missing group, or a file system without access control lists, is logged
  and keeps the readers out; the node starts.

## Alternatives

- *A second socket for reading.* Needs no access control list, but the unit's
  sandbox does not let `obied` give a file to another group, and every client
  would have to know two paths.
- *A socket open to everyone, with only the credential check.* One mistake in
  one check would then hand the node to every local user.
- *Tokens with rights.* A secret to store and rotate, where the kernel
  already says who connects.
- *The hash of the configuration file as digest.* Easy to compute elsewhere,
  but it says what is in the file, not what runs: settings that wait for a
  restart and the roster and allow-list files are missing.
- *A description written by hand.* It drifts from the code, and its promises
  are only as good as the last review.

## Consequences

- A change of a type in `internal/admin`, or of `blocking.Status`, is a change
  of a public interface. The check says so.
- Membership in the read-only group is looked up like that in the admin
  group: the primary group of the process, or the user database. A group that
  only a service manager adds to a process is not seen.
- Read-only access needs Linux. Elsewhere the kernel does not tell who
  connects, so the socket is not opened to a second group.
- Readers see everything an operator sees: peers, blocked addresses, notes on
  overrides.
