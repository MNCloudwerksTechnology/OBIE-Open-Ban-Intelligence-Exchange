# Monitoring an OBIE node

`obied` exposes Prometheus metrics for Prometheus/Grafana and can write a
decision audit log for Loki, Elasticsearch, Splunk or any other tool that
reads JSON lines. Both are described here; the design is recorded in
[ADR 0015](../adr/0015-metrics-and-audit-log.md).

## Metrics

`obied` serves `/metrics`, `/healthz` and `/readyz` on `metrics.listen`
(default `127.0.0.1:9464`). Scrape it like any other target:

```yaml
scrape_configs:
  - job_name: obie
    static_configs:
      - targets: ["127.0.0.1:9464"]
```

No label ever carries an IP address or a [peer ID](../glossary.md#peer-id).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `obie_build_info` | gauge | `version` | Always 1; the build version. |
| `obie_node_mode` | gauge | `mode` (`observe`, `enforce`) | 1 for the mode in effect: `node.mode`, or the one an emergency stop or a trial replaces it with. |
| `obie_config_last_reload_success` | gauge | | 1 if the last reload of the configuration was accepted, 0 if it was rejected; 1 before the first. |
| `obie_config_last_reload_timestamp_seconds` | gauge | | When that reload was; before the first, the time of the start. `obiectl status --json` has [the details](automation.md#see-which-configuration-runs). |
| `obie_blocking_state` | gauge | `state` (`normal`, `stopped`, `trial`) | 1 for whether `node.mode` decides, blocking is stopped or it is [on trial](stop-blocking.md). |
| `obie_blocking_last_change_timestamp_seconds` | gauge | `action` (the audit action, e.g. `blocking-stopped`), `origin` (`admin-api`, `stop-file`, `time-limit`, `trial`, `restart`, `reload`, `state-file`) | When a stop, release, trial or confirmation last happened this way; no series before the first. The note is in `obiectl status` and the audit log. |
| `obie_peers_connected` | gauge | | Connected mesh peers. |
| `obie_peers_configured` | gauge | | Peers this [node](../glossary.md#node) dials: those in `mesh.bootstrap` and those with an address in a [roster file](configuration.md#roster). |
| `obie_peers_refused_total` | counter | `direction` (`inbound`, `outbound`), `reason` (`not_listed`, `connection_limit`, `address_limit`, `address_rate`, `peer_limit`, `kept_for_listed`, `handshake_slow`, `other_limit`) | Connections refused; `not_listed`: the mesh is [closed](federation.md#run-a-closed-mesh) and the peer is not listed, or it may not connect (`external: true`, `external.peers`); `connection_limit`: `mesh.connections.max_inbound` is reached, or libp2p's limit for dials, half-open connections or open files; `address_limit`, `address_rate`: too many connections, or too many new ones, from one address (`mesh.connections.per_address`); `peer_limit`: more than 8 connections of one peer; `kept_for_listed`: a stranger, while the remaining connections are kept for the peers you list; `handshake_slow`: a handshake took over two seconds while others waited. See [Size a hub](federation.md#size-a-hub). |
| `obie_external_peers_connected`, `obie_external_peers_configured` | gauge | | Connected [external peers](federation.md#exchange-with-other-operators), and those this node dials. The gauges `obie_peers_*` count the mesh only; the counters of connections and received events and the `obie_gossip_*` metrics cover both. |
| `obie_external_events_total` | counter | `way` (`out`, `in`), `outcome` (`passed`, `withheld`, `expired`, `full`, `failed`) | Events that were to pass between the mesh and the external peers. `withheld`: the publisher's consent or your setting ended while the event waited; `expired`: it ended or was erased meanwhile; `full`: 100,000 events wait already; `failed`: it could not be recorded, so it was not sent. |
| `obie_external_waiting` | gauge | `way` (`out`, `in`) | Events that wait to pass, for a peer or for their turn. |
| `obie_peers_trimmed_total` | counter | `reason` (`above_high`) | Connections of peers without an entry in the configuration that the node closed to make room; `above_high`: `mesh.connections.high` was reached. |
| `obie_events_received_total` | counter | `outcome` (`accepted`, `duplicate`, `rate_limited`, `expired`, `invalid_signature`, `invalid_schema`, `too_large`, `unlisted_publisher`) | Events received from peers, by validation outcome; `unlisted_publisher`: valid, but a [closed mesh](federation.md#run-a-closed-mesh) does not list who signed it. |
| `obie_events_published_total` | counter | `type` (`verdict`, `revoke`) | Events this [node](../glossary.md#node) sent to the mesh; one published while no peer was on the topic counts when it is sent, once a peer joins. |
| `obie_store_active_indicators` | gauge | | [Indicators](../glossary.md#indicator) with at least one active [verdict](../glossary.md#verdict). |
| `obie_store_active_verdicts` | gauge | | Active verdicts (one per publisher and indicator). |
| `obie_decisions` | gauge | `state` (`block`, `none`, `allowed`) | Decisions the engine keeps, by state. |
| `obie_enforcer_entries` | gauge | `family` (`ipv4`, `ipv6`) | Entries the enforcement backend applies (0 in [observe mode](../glossary.md#observe-mode)). |
| `obie_enforcer_apply_total` | counter | `result` (`success`, `error`) | Reconciliation passes. |
| `obie_enforcer_apply_duration_seconds` | histogram | | Duration of the backend calls that apply a change. |
| `obie_enforcer_dropped_packets_total` | counter | `family` (`ipv4`, `ipv6`) | Packets the firewall dropped because their source is blocked. Kept across restarts; 0 unless `enforce.backend` is `nftables`. |
| `obie_enforcer_dropped_bytes_total` | counter | `family` | Bytes of those packets. |
| `obie_enforcer_count_gaps_total` | counter | | Times dropped packets may be missing from the counts, e.g. because something deleted the firewall table. |
| `obie_enforcer_skipped_total` | counter | `reason` (`allowlist`, `max_entries`) | Decided blocks newly left out of the backend. |
| `obie_propagation_delay_seconds` | histogram | | Receipt time minus the creation time of accepted events: to the millisecond from the event's ID (a UUIDv7) when that lies within the second of its `issued_at`, which the protocol gives in whole seconds; else from `issued_at`. The clocks of both nodes count in. |
| `obie_admin_requests_total` | counter | `endpoint`, `code` | Admin API requests by endpoint pattern (e.g. `POST /v1/reports`; `unmatched` for none) and HTTP status. |
| `obie_allowlist_hosts` | gauge | `state` (`ok`, `unresolved`) | Host names in `allowlist.hosts`; the last known addresses of an unresolved one stay protected. |
| `obie_allowlist_sets` | gauge | `state` (`ok`, `stale`, `unreadable`) | [Provider sets](configuration.md#provider-sets) in `allowlist.sets`; the networks last read stay protected in every state. |
| `obie_store_events_total` | counter | `result` | Events passed to the store, by outcome; `full` counts verdicts refused because the store was full of verdicts that matter more, `refused` events refused because the disk was full or read-only, `revoke_full` [revocations](../glossary.md#revocation) of verdicts the node had not seen, not kept because it holds the most of them (`obie_store_early_revocations`). |
| `obie_store_verdict_records` | gauge | | Verdicts the store holds (active, revoked or expired but not yet swept), bounded by `store.max_indicators`; only this node's own can exceed it. |
| `obie_store_evictions_total` | counter | | Stored verdicts evicted, the one that matters least each, to keep the store within `store.max_indicators`. |
| `obie_store_trusted_losses_total` | counter | `how` (`evicted`, `refused`) | Verdicts of trusted publishers that were removed or not taken because the store is full: some addresses may not be blocked. Addresses that enough of them agree on stay blocked. |
| `obie_store_early_revocations` | gauge | | Revocations the store keeps of verdicts it had not seen, in case these still arrive: at most a tenth of `store.max_indicators` (at least 1,000) of all untrusted publishers together, and of each trusted one. |
| `obie_store_waiting_events` | gauge | `type` (`verdict`, `revoke`) | Events of this node that [wait to be sent](#events-waiting-to-be-sent) to its peers. |
| `obie_store_writable` | gauge | | 1 while the store takes new events, 0 while its disk is full or read-only. |
| `obie_store_disk_free_bytes` / `obie_store_disk_reserve_bytes` | gauge | | Free space of the file system the store is on, and how much of it the store leaves free; below that it takes no new events. |
| `obie_audit_failing` | gauge | | 1 while the last audit record could not be written, else 0. |
| `obie_audit_records_lost_total` | counter | | Audit records that could not be written to `audit.path`. |
| `obie_gossip_deliveries_total` | counter | | Events from peers that GossipSub accepted and delivered: the first valid copy of each. |
| `obie_gossip_duplicates_total` | counter | | Copies of an event the node had already seen, dropped by GossipSub before the validator runs; `obie_events_received_total{outcome="duplicate"}` counts only those the store recognises. |
| `obie_gossip_rejects_total` | counter | `reason` (`validation_failed`, `queue_full`, `throttled`, `signature`, `author`, `blacklisted`, `self_origin`, `other`) | Messages from peers that GossipSub dropped: `validation_failed` are those the validator rejected (`obie_events_received_total` says why), `queue_full` and `throttled` those validation had no room for. |
| `obie_gossip_ignores_total` | counter | | Messages from peers the validator ignored: duplicates the store recognises, rate-limited, slightly expired and future-dated events (issued further ahead than the clock skew allows), and those of publishers a closed mesh does not list. |
| `obie_gossip_grafts_total` / `obie_gossip_prunes_total` | counter | | Peers added to and removed (by a PRUNE) from the node's mesh of the topic; a disconnect removes a peer without one. |
| `obie_gossip_ihave_total` / `obie_gossip_iwant_total` | counter | `direction` (`sent`, `received`) | Event IDs announced in IHAVE gossip and requested in IWANT. |
| `obie_gossip_unsent_total` | counter | | Copies of events not sent because too many messages were already waiting for that peer. It gets the event only from another peer, if at all: the node or the line to that peer is too slow. See [Size a hub](federation.md#size-a-hub). |
| `obie_gossip_mesh_peers` | gauge | | Peers in the node's mesh of the topic, to which it relays every event in full. |
| `obie_gossip_peer_score` | histogram | | GossipSub peer scores, one observation per scored peer every 10 seconds (buckets at -200, -100, -50, -10, -1, 0, 1, 5, 10). |
| `obie_gossip_peers_below_threshold` | gauge | `threshold` (`gossip`, `publish`, `graylist`) | Peers whose score was below -50 (no gossip with them), -100 (none of this node's events) or -200 (their messages ignored) at the last reading. |
| `obie_gossip_scored_peers` | gauge | | Peers with a score at the last reading: the connected ones and those that left within the hour. |
| `obie_store_ended_verdicts` | gauge | `state` (`revoked`, `expired`) | Verdicts the store keeps for `store.ended_retention` (30 days by default) after they ended, for the console's [verdicts view](console.md#the-verdicts-view) and to trace blocks back to them; of other publishers at most a tenth of `store.max_indicators` in each state. |

Useful queries:

```promql
obie_peers_connected == 0                                    # isolated node
obie_config_last_reload_success == 0                         # the changed configuration is not in effect
rate(obie_events_received_total{outcome=~"invalid_.*"}[5m])  # peers sending garbage
rate(obie_enforcer_apply_total{result="error"}[5m]) > 0      # enforcement failing
histogram_quantile(0.95, sum by (le) (rate(obie_propagation_delay_seconds_bucket[15m])))
rate(obie_store_evictions_total[15m]) > 0                    # store full: a flood, or max_indicators too low
increase(obie_store_trusted_losses_total[15m]) > 0           # store full, and trusted verdicts are lost
obie_store_writable == 0                                     # disk full or read-only: no new verdicts
obie_allowlist_sets{state!="ok"} > 0 or obie_allowlist_hosts{state="unresolved"} > 0  # look at the allow-list
obie_store_disk_free_bytes < 2 * obie_store_disk_reserve_bytes  # soon
increase(obie_audit_records_lost_total[15m]) > 0             # audit records are missing
# copies received per event: gossip's duplicate factor
(rate(obie_gossip_deliveries_total[15m]) + rate(obie_gossip_duplicates_total[15m])) / rate(obie_gossip_deliveries_total[15m])
rate(obie_gossip_grafts_total[15m]) + rate(obie_gossip_prunes_total[15m])  # mesh churn
obie_gossip_peers_below_threshold{threshold="graylist"} / obie_gossip_scored_peers  # share of peers ignored
```

Each peer's own score, the score limits it is below (`below`) and the
score's components are in `obiectl peers --json` (`gossip_score`), the admin API's
`GET /v1/peers`, and the web console's
[peers view](console.md#the-peers-view).

### Grafana dashboard

[`grafana-dashboard.json`](grafana-dashboard.json) is a minimal dashboard
with the mode, peers, events by outcome, active blocks, enforcer apply
latency, propagation delay, the gossip mesh and its churn, the copies
received, the duplicate factor and the peer scores. Import it
(Dashboards → New → Import) and pick your Prometheus data source; the
`instance` variable selects nodes.

## Events waiting to be sent

A peer accepts 10 events a second from one node by
default, 50 at once, and ignores the rest for good. A node therefore sends its
own reports and withdrawals no faster than 8 a second, 16 at once
([`mesh.send_limit`](configuration.md#mesh)). What comes faster, and what is
issued while no peer is connected, waits on the node's disk, also across a
restart. Withdrawals are sent first. A verdict you withdraw before any peer
got it is not sent at all.

`obiectl status` shows what waits:

```text
Waiting:  484 withdrawals and 12 reports to the peers, sent within about 1m2s
```

`sudo curl --unix-socket /run/obie/obie.sock http://obied/v1/outgoing` lists
the events, and `obie_store_waiting_events` counts them. This expression
finds a node that has had withdrawals waiting for an hour, usually because it
has no peer:

```promql
min_over_time(obie_store_waiting_events{type="revoke"}[1h]) > 0
```

If reports wait for hours although peers are connected, the node detects more
than it may send. Raise `mesh.rate_limit.publisher` on every peer first, then
`mesh.send_limit` on this node. Sent means handed to the peers connected at
that moment; a peer that was offline then does not get the event later.

## What the blocks did

With `enforce.backend: nftables`, the node counts the packets each block
drops, and remembers who reported the address first. `sudo obiectl enforced`
lists that per block, `sudo obiectl explain <address>` shows it for one, and
so does the [web console](console.md#the-firewall-view). For a period of whole
days (UTC), sum it up:

```sh
sudo obiectl summary --from 2026-11-01 --to 2026-11-30
```

```text
Period:                          2026-11-01 to 2026-11-30 (UTC)
Addresses and ranges blocked:    412
Tried to connect while blocked:  97
First reported by another node:  371 (90 %)
First reported by this node:     39
Blocked by the operator:         2
Packets dropped:                 18231 IPv4, 12 IPv6
  of no counted address:         3
```

The summary names no address, peer or group, so you can pass it on. `--json`
prints it for a script; the admin API has it at `GET /v1/summary?from=…&to=…`.

- **Blocked** counts each address or range once, however often it was
  blocked. A range is one, and an address inside a blocked range is not
  counted apart.
- **Tried to connect** are those of which the firewall dropped at least one
  packet in the period.
- **First reported** goes by the time in the first report that counted, which
  is the clock of the node that sent it. A repeated report does not change it.
- **Of no counted address:** the last packets of a block that expired before
  the node read its counter again (`enforce.reconcile_interval`, 10 seconds by
  default), and those that came in the moment between reading the counter of a
  block and extending it.

The node reads the counters at every pass and adds them up in its event store,
so a replaced block, a reload and a restart lose nothing from the totals. Where packets may be
missing, because the firewall table was deleted, the server was restarted or an
emergency stop did not wait for tens of thousands of counters,
the summary lists the time from the last reading on, and
`obie_enforcer_count_gaps_total` goes up. The blocks themselves are restored
as always.

Ended blocks are forgotten after `store.ended_retention`, 30 days by default;
set it to `62d` to sum up any whole month. [`node.retention`](privacy.md#limit-how-long)
forgets them earlier if it is shorter, so it has to be `none` or at least `62d`
then, too. The summary says when its counts
begin if that is later than the period. On kernels before Linux 5.8 the
packets of single addresses may be unknown; the totals are right.
[ADR 0044](../adr/0044-counting-what-blocks-drop.md) has the details.

## Audit log

Set `audit.path` to an absolute file path, e.g.
`/var/log/obie/audit.jsonl`; the directory must exist and be writable by
the user `obied` runs as. `obied` then appends one JSON object per line
for every decision change, and for the node's peers, reloads and mode
changes:

| `event.action` | When |
|---|---|
| `block-added` | An indicator became blocked (consensus, local autoblock or force-block). |
| `block-updated` | A block's expiry, score, publishers or rule changed. |
| `block-removed` | An indicator is no longer blocked. |
| `allowed-by-allowlist` | The [allow-list](../glossary.md#allow-list) or a force-allow keeps an indicator with verdicts from being blocked. |
| `group-limited` | An indicator is not blocked only because the publishers of a [group](federation.md#count-customers-not-servers) count once. Written when that starts, not for every further report. |
| `override-set` / `override-removed` | The operator set or deleted an [override](../glossary.md#override) (`obiectl allow`, `block`, `unoverride`, or the web console). |
| `local-report` | This node issued a verdict (`obiectl report`, Fail2Ban, or the web console). |
| `revocation` | This node revoked one of its verdicts (`obiectl revoke`, or the web console). |
| `address-erased` | The operator [erased](privacy.md#erase-an-address) an address (`obiectl erase`). The record does not name it; `obie.erased` counts what was removed, by kind. |
| `peer-connected` / `peer-disconnected` | The mesh connected to a peer, or lost its last connection to it. |
| `config-reloaded` | A reload (SIGHUP, also logrotate's) took effect; a rejected reload is not recorded. |
| `mode-changed` | A reload switched `node.mode`. |
| `blocking-stopped` / `blocking-released` | An [emergency stop](stop-blocking.md) began or ended. |
| `blocking-trial-started` / `blocking-trial-confirmed` / `blocking-trial-ended` | A [trial](stop-blocking.md#blocking-on-trial) began, was confirmed, or ended without a confirmation. |

Records follow the Elastic Common Schema (nested objects):

```json
{"@timestamp":"2026-09-28T12:00:00.123Z","event":{"kind":"event","module":"obie","dataset":"obie.audit","action":"block-added","outcome":"success","reason":"consensus: score 1.8 >= threshold 1.8, 2 >= quorum 2"},"source":{"ip":"203.0.113.7"},"rule":{"name":"consensus"},"obie":{"indicator":"ipv4:203.0.113.7","mode":"enforce","state":"block","score":1.8,"threshold":1.8,"publishers":2,"contributors":[{"peer_id":"12D3KooWPeerA","weight":1,"confidence":0.9,"verdict_id":"0199a1b2-c3d4-7e5f-8a6b-00000000000a"},{"peer_id":"12D3KooWPeerB","weight":0.9,"confidence":1,"verdict_id":"0199a1b2-c3d4-7e5f-8a6b-00000000000b"}],"cause":"verdict","expires_at":"2026-09-29T12:00:00.123Z"}}
```

- `source.ip` is set for single addresses; ranges are only in
  `obie.indicator` (e.g. `cidr:203.0.113.0/24`). Records about no address
  (peers, reloads, mode changes, stops, trials and erasures) have neither, and no `rule.name`.
- `rule.name` is `consensus`, `local_autoblock`, `allowlist`,
  `force_allow`, `force_block`, `group`, `local_report` or `revocation`.
- `obie.score`, `obie.threshold` and `obie.publishers` (contributing
  publishers, a group once) are set for decisions; `obie.mode` is the mode in effect at the
  time; `obie.cause` says what triggered a decision change (`verdict`,
  `revoke`, `expiry`, `evict`, `override`, `refresh`, `reload`, `allowlist`
  for a [host name or provider set](configuration.md#allowlist) that covers
  other addresses than before).
- `obie.contributors` names the verdicts that count in a block, on every
  `block-added`, `block-updated`, `block-removed` and `group-limited` record: each
  publisher's `peer_id`, the trust `weight` and `confidence` it counted
  with, the `verdict_id` and its `group`, if any. `obie.groups` then sums up
  each group: its `publishers` that count and the `score` it adds. A removal names the verdicts of the block
  that ended; a force-block without verdicts has `[]`. Each contributor
  adds about 150 bytes to the record. The store keeps a verdict for
  `store.ended_retention` (30 days by default) after it ended, so
  `obiectl` and the console's [verdicts view](console.md#the-verdicts-view)
  still show it that long — another publisher's only while the cap on
  ended verdicts (a tenth of `store.max_indicators` per state) has room:
  once it is full, newer ones are not kept until older ones are forgotten.
  The audit record names them either way. A new verdict of a contributing
  publisher is a `block-updated` even if score and expiry stay the same.
- `obie.peer_id` and `obie.peer_name` (its `trust.publishers` name, if
  any) name the peer of `peer-connected` and `peer-disconnected`;
  `obie.settings` lists the settings a reload changed and applied,
  `obie.restart_settings` those that wait for a restart; `obie.mode` of
  `mode-changed` is the new mode, `obie.previous_mode` the one before.
- `obie.origin` says through which door an operator action came —
  `admin-api` (`obiectl`, Fail2Ban and every other client of the admin
  socket) or `console` (the [web console](console.md#act-from-the-console))
  — and `user.id` and `user.name` name the local user who carried it out:
  the UID from the socket's peer credentials, and its name if the host
  knows it. Only `override-set`, `override-removed`, `local-report`,
  `revocation`, `address-erased` and the `blocking-…` actions have them; those of a stop or
  trial that no operator changed name the cause as `obie.origin`, e.g.
  `stop-file` or `time-limit`, and no user:

  ```json
  {"@timestamp":"2026-09-28T12:00:00.123Z","event":{"kind":"event","module":"obie","dataset":"obie.audit","action":"override-set","outcome":"success","reason":"operator force_block override set"},"source":{"ip":"192.0.2.99"},"rule":{"name":"force_block"},"user":{"id":"1000","name":"alice"},"obie":{"indicator":"ipv4:192.0.2.99","mode":"enforce","expires_at":"2026-09-28T13:00:00.123Z","note":"scanner","origin":"console"}}
  ```

- Blocks that exist when `obied` starts are not recorded again; use
  `obiectl decisions` for the current state.
- The [web console's activity timeline](console.md#the-activity-timeline)
  reads this file back, so it shows the same records as your SIEM. `obied`
  opens the file for reading too; if it may only write it, or it is no
  regular file, the timeline shows the last records it keeps in memory
  instead.

The full set of fields per action is in
[the golden test file](../../internal/audit/testdata/audit.golden.jsonl).

### Lost records

When a record cannot be written, e.g. on a full disk, it is lost: the node
goes on, but `obiectl status`, `/readyz` and the self-check report `audit` as
not ready with the number of records lost, until one is written again. The
number and `obie_audit_records_lost_total` remain. Each record is on a line
of its own also after a failure; only a crash or a power loss can leave one
incomplete line.

### Rotation

**With [`node.retention`](privacy.md#limit-how-long)** the node rotates the
audit log itself, and you need nothing else. Each time the file has been
written to for an eighth of the limit, it is renamed to
`audit.jsonl.<time>`, such as `audit.jsonl.20260928T120000Z`, and a new one
begins. A file goes before its first record reaches the limit, so a record is
kept for about seven eighths of the limit at least, and never past it. The node also
removes older records from files that logrotate made next to it (`audit.jsonl.1`,
`audit.jsonl.2.gz`, `audit.jsonl-20260928`): it reads and rewrites plain and
gzip files, and deletes those of other compressions by their date. You may
keep logrotate running, or remove its file.

**Without a limit** nothing removes audit records: rotate the file yourself.

`obied` reopens the audit log on SIGHUP. SIGHUP also reloads the
configuration and the allow-list files: a rotation applies any edit already
saved to them, so finish and check edits (`obied --check-config`) before
the nightly rotation. With logrotate:

```text
/var/log/obie/audit.jsonl {
    daily
    rotate 30
    compress
    delaycompress
    missingok
    notifempty
    create 0640 obie obie
    postrotate
        systemctl kill --signal=HUP obied.service >/dev/null 2>&1 || pkill -HUP -x obied || true
    endscript
}
```

### Grafana Alloy / Promtail (Loki)

Grafana Alloy:

```alloy
local.file_match "obie_audit" {
  path_targets = [{"__path__" = "/var/log/obie/audit.jsonl", "job" = "obie-audit"}]
}

loki.source.file "obie_audit" {
  targets    = local.file_match.obie_audit.targets
  forward_to = [loki.process.obie_audit.receiver]
}

loki.process "obie_audit" {
  stage.json {
    expressions = {timestamp = "\"@timestamp\"", action = "event.action"}
  }
  stage.timestamp {
    source = "timestamp"
    format = "RFC3339Nano"
  }
  // event.action has a handful of values; never make source.ip a label.
  stage.labels {
    values = {action = ""}
  }
  forward_to = [loki.write.default.receiver]
}
```

Promtail (deprecated in favour of Alloy):

```yaml
scrape_configs:
  - job_name: obie-audit
    static_configs:
      - targets: [localhost]
        labels:
          job: obie-audit
          __path__: /var/log/obie/audit.jsonl
    pipeline_stages:
      - json:
          expressions:
            timestamp: '"@timestamp"'
            action: event.action
      - timestamp:
          source: timestamp
          format: RFC3339Nano
      - labels:
          action:
```

Query in Grafana with LogQL, e.g. every block of one address:

```logql
{job="obie-audit", action="block-added"} | json | source_ip="203.0.113.7"
```

### Filebeat (Elasticsearch)

```yaml
filebeat.inputs:
  - type: filestream
    id: obie-audit
    paths:
      - /var/log/obie/audit.jsonl
    parsers:
      - ndjson:
          target: ""
          overwrite_keys: true
          add_error_key: true
```

The records already carry ECS names, so they land in `event.*`,
`source.ip` and `rule.name`; the node-specific fields are under `obie.*`.
Filebeat follows the file across logrotate's rename by itself.

## Per-event trace

For simulations and short diagnostics, set `mesh.trace_path` to an
absolute file path in an existing directory and restart `obied`. The node
then appends one JSON line for every copy of an event it receives and for
every event it publishes:

```json
{"node":"12D3KooWNodeC","event":"0199a1b2-c3d4-7e5f-8a6b-00000000000a","from":"12D3KooWNodeB","at":"2026-09-30T12:00:00.123456789Z","outcome":"accepted"}
```

`node` is the node's own peer ID, `event` the event ID, `from` the peer
that forwarded the copy (the node itself for `published`), `at` when, and
`outcome` what became of it: `published`, an outcome of
`obie_events_received_total` (`accepted`, `duplicate`, `rate_limited`, …),
`duplicate` for a copy GossipSub dropped because the node had seen it, or
a reason of `obie_gossip_rejects_total` for one it dropped before
validation. The trace files of several nodes, joined, show for every
event which peer each node first accepted it from, and so the hops and
the path it took from its publisher; `internal/eventtrace` joins them.
A copy takes about 230 bytes; the node never rotates or reads the file,
so empty `mesh.trace_path` again when you are done. Lines reach the file,
whole, every second and when `obied` stops; a line a crash cut short is
skipped when the files are read. An event the node published while
no peer was on the topic is traced when it was published, not when it
was sent, so its delays include the wait. The file names peers,
not addresses. The design is in
[ADR 0032](../adr/0032-gossip-instrumentation-and-attribution.md).
