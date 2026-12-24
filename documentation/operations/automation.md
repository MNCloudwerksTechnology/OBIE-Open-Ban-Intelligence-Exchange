# Automation

Programs manage and watch a [node](../glossary.md#node) through its admin API:
HTTP with JSON on the Unix socket `/run/obie/obie.sock` (`admin.socket`). Its
calls are a stable interface. `obiectl` uses the same ones, and most of its
commands print the answer with `--json`.

```sh
sudo curl --unix-socket /run/obie/obie.sock http://obied/v1/status
```

The host in the address is ignored. Errors come as an HTTP status with the
reason as text, except where this page says otherwise.

## Change the configuration and check the result

1. Write the file, and any [roster](configuration.md#roster) or
   [allow-list](../glossary.md#allow-list) file it names. Write to a new file
   and rename it, so that the node never reads half of it.
2. Reload, and look at the exit status and the answer:

   ```sh
   sudo obiectl reload --json
   ```

   ```json
   {
     "applied": [
       "decision.quorum"
     ],
     "restart_required": [
       "log.level"
     ],
     "digest": "sha256:0f1c0f6c3d1b7f0b1a6f3f8f2c55a4f1d6c0a3b5e8d94c7b2f60d1e7a9c84b35",
     "loaded_at": "2026-12-24T10:00:00Z"
   }
   ```

   The command returns once the new settings apply, also in the firewall. If
   `restart_required` is not empty, those keys keep their old value until
   `sudo systemctl restart obied`. `firewall_error` appears if the settings
   apply but the firewall does not match them yet; the exit status is then 1.
3. Keep the `digest`. As long as `configuration.digest` in the status is the
   same, the node runs with this configuration. A restart keeps it, unless
   `restart_required` named keys: they apply then, so read the new digest
   from the status after the restart.

If the node rejects the configuration, it changes nothing. The exit status
is 1, and the answer (status 422 of the call `POST /v1/reload`) lists every
problem:

```json
{
  "error": "invalid configuration:\n  decision.quorum (line 12): must be at least 1, got 0\n  /etc/obie/partners.txt: line 3: invalid address \"nope\": want an IP address or CIDR range",
  "problems": [
    {
      "key": "decision.quorum",
      "line": 12,
      "message": "must be at least 1, got 0"
    },
    {
      "file": "/etc/obie/partners.txt",
      "line": 3,
      "message": "invalid address \"nope\": want an IP address or CIDR range"
    }
  ]
}
```

A problem without `file` is in the configuration file itself. Of a roster or
allow-list file with many mistakes, the first 20 and the number of the others
are listed.

`sudo systemctl reload obied` does the same without the answer. SIGHUP
reloads as well and tells only the log and the status.

## See which configuration runs

`GET /v1/status`, or `obiectl status --json`, has the object `configuration`:

| Field | Meaning |
|-------|---------|
| `digest` | Identifies the running configuration: the value of every setting in effect, the entries of the roster files and the content of the allow-list files. Comments and layout of the YAML files do not count, defaults do. |
| `loaded_at` | When it was loaded: at start, or by the last accepted reload |
| `restart_required` | Keys that differ in the file, as of the last accepted reload, and wait for a restart |
| `last_reload` | The last reload: `at` and `success`; missing before the first |
| `last_rejected_reload` | The last rejected reload since the start: `at`, `error` and `problems`. It stays after a later reload succeeds, so ask `last_reload.success` whether there is something to fix. |

Compare digests only between answers of the same version of OBIE; another
version knows other settings. The digest does not see a file that changed but
was not reloaded. Nor does it see what the names in `allowlist.hosts` resolve
to or what the files in `allowlist.sets` hold: the node looks at them again by
itself, and never rejects a reload because of them. Their state is in the
metrics `obie_allowlist_hosts` and `obie_allowlist_sets`.

For an alert, use the [metrics](monitoring.md#metrics)
`obie_config_last_reload_success` and
`obie_config_last_reload_timestamp_seconds`.

## Read-only access

A program that only looks should not be able to block anyone. Give it a group
of its own:

```sh
sudo groupadd --system obie-read
sudo usermod -aG obie-read monitoring
```

```yaml
admin:
  read_only_group: obie-read
```

Restart the node (`sudo systemctl restart obied`). The user `monitoring` can
now make the calls of the class *read* below, also through `obiectl`. Every
other call answers 403, changes nothing and is logged. Members see all the
node knows, which includes blocked addresses, peers and your notes, but not
the token of the [web console](console.md).

Root and the members of `admin.socket_group` keep all rights. If a user is in
both groups, the rights of `admin.socket_group` count.

The user must be a member in the user database (`/etc/group`), or the program
must run with `obie-read` as its primary group (`Group=` in a systemd unit).
`SupplementaryGroups=` alone is not enough: the node does not see it.

`obied` opens its socket to the group with an access control list, so the
socket has to be on a file system that supports them, such as `/run`. If the
group is missing or cannot be let in, the log says so and `obied` starts
anyway.

## The calls

| Call | Class | Command |
|------|-------|---------|
| `GET /v1/status` | read | `obiectl status`; the node blocks if `mode` is `enforce` and `enforce_backend` is not `dryrun` |
| `GET /v1/identity` | read | `obiectl identity` |
| `GET /v1/peers` | read | `obiectl peers`; `external` is true for a peer of the [external group](federation.md#exchange-with-other-operators); `refused` counts the connections refused within ten minutes before the node knew whose they were |
| `GET /v1/outgoing` | read | This node's events that [wait to be sent](monitoring.md#events-waiting-to-be-sent), withdrawals first; `obiectl status` has their number |
| `GET /v1/decisions` | read | `obiectl decisions` |
| `GET /v1/decisions/{indicator}` | read | `obiectl explain` |
| `GET /v1/overrides` | read | `obiectl overrides` |
| `POST /v1/overrides` | change | `obiectl allow`, `obiectl block` |
| `DELETE /v1/overrides/{indicator}` | change | `obiectl unoverride` |
| `GET /v1/blocking` | read | `obiectl status` |
| `POST /v1/blocking/stop` | change | `obiectl stop-blocking` |
| `POST /v1/blocking/release` | change | `obiectl release-blocking` |
| `POST /v1/blocking/trial` | change | `obiectl try-blocking` |
| `POST /v1/blocking/confirm` | change | `obiectl confirm-blocking` |
| `GET /v1/enforced` | read | `obiectl enforced`; with the `backend` `dryrun` the entries are only listed, not blocked |
| `GET /v1/summary` | read | `obiectl summary` |
| `POST /v1/reports` | change | `obiectl report` |
| `POST /v1/revocations` | change | `obiectl revoke`; with `"all": true` it withdraws up to 100 verdicts, so repeat it until it withdraws none, then watch `GET /v1/outgoing?withdrawals=true` |
| `POST /v1/erasures` | change | `obiectl erase`; may take minutes with large audit logs |
| `GET /v1/indicators` | read | `obiectl indicators` |
| `GET /v1/indicators/{indicator}` | read | `obiectl show` |
| `POST /v1/reload` | change | `obiectl reload` |
| `GET /v1/console` | console token | `obiectl console` |
| `POST /v1/console/token` | console token | `obiectl console --rotate` |

All but the two of the class *console token* are stable. The description for
machines, with every parameter and field, is
[`admin-api-1.openapi.json`](../spec/admin-api-1.openapi.json) (OpenAPI 3.1).
The signed events inside an answer follow the
[protocol's schema](../spec/obie-0.1.schema.json).

## What stable means

- A stable call, its parameters and its fields keep their name, type and
  meaning. CI checks the code and a running node against the description.
- New calls, optional parameters and fields can come with any release. Ignore
  fields and values you do not know.
- Texts for people can change: error texts, `reason` of a decision, `detail`
  of a subsystem. Decide by the HTTP status and the other fields.
- Before a call goes away, a release marks it `deprecated` in the description
  and the [changelog](../../CHANGELOG.md) names what replaces it. It then
  works for at least two more minor releases and at least six months.

The rules in full are in
[ADR 0048](../adr/0048-stable-admin-api-and-read-only-access.md).
