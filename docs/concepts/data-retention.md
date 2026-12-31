---
title: Data and retention
description: What oonfeeWRT stores, for how long, and what must be backed up together.
---

# Data and retention

oonfeeWRT v0.2.0 keeps configuration, evidence, and audit history locally. It
does not require a cloud account or external database.

## Storage locations

The data directory is selected by `-data-dir` or `OONFEE_DATA_DIR`. It must be
an absolute path; the container default is `/data`.

Important contents include:

| Path | Contents | Persistence |
|---|---|---|
| `oonfeewrt.db` | SQLite database: accounts, site intent, policy sets, device inventory and management mode, sealed credential records, rollups, events, audit history, operations | Persistent |
| `keyring.json` | Wrapped random data key used to seal credentials | Persistent and inseparable from the database |
| `diagnostics/` | Temporary generated diagnostics ZIPs | Terminal artifact expires after 15 minutes |
| `backups/` | Temporary portable export jobs and downloads | Terminal artifact expires after 15 minutes |
| `restores/` | Uploaded backup and disposable preview state | Expires after 30 minutes |
| `.oonfeewrt-recovery/` | Encrypted pre-restore safety artifacts and restore recovery records | Persistent, bounded after restore acknowledgement |
| controller log files | Bounded structured controller logs used by diagnostics | Persistent within the controller's log policy; not included in `.oowrtbak` |

All controller data is sensitive. Keep the data directory private and do not
serve it as static content.

<span id="v0-1-7-retains-schema-25"></span>

### Schema 44 in v0.2.0

v0.2.0 migrates supported older databases to schema 44 on first start,
including schema 25 → 44 from v0.1.8. Before migration it copies the database
and keyring aside; keep the runtime passphrase and old version to return. A v0.1.8 binary refuses
the migrated database; keep a matching pre-upgrade recovery unit. The following
schema-25 history describes v0.1.8.

### Historical v0.1.8 retains schema 25

v0.1.8 adds no migration over v0.1.6 or v0.1.7. v0.1.5 uses schema 23;
v0.1.6 introduced schema 24 for bounded
alert state and schema 25 for encrypted AdGuard configuration. Alert rules,
incidents, delivery state, and sealed destination details are controller state,
not browser preferences. AdGuard connection credentials are sealed using the
same matching database/keyring recovery boundary. Neither migration enables a
service connection or installs a helper.

Alert incident retention is count-bounded, not an unlimited archive: pruning
targets 500 incidents while retaining those referenced by active rules or
pending delivery. The encoded alert state has a storage bound of 2 MiB plus
64 KiB (schema 31 raised it from 2 MiB so that state stored before alert
categories and urgency still fits once it gains them); ordinary saves keep 8 KiB
of it free for the rewrite a portable restore makes. Export
incident evidence through your approved support process when longer retention
is required; do not infer a fixed number of days from this count limit.

Portable restore pauses alert delivery, cancels the pending outbox, and resets
hold/evaluation continuity while retaining rules, incident history, cooldowns,
and the encrypted destination. An Owner must review the restored environment
and explicitly re-enable future delivery. Restore does not replay the old
queue or treat the loss of evidence as a recovered condition.

Reports reads existing rollups rather than creating a second telemetry store.
An exported CSV is a local downloaded copy outside controller retention and
access controls. Firmware and integration check results shown in a browser
are not a durable firmware history, VPN history, or AdGuard query-log archive.

AdGuard Home aggregate history (schema 37) is off until an Owner turns it on. It keeps one row per completed hour: the
hour's start, its DNS-query count, its count blocked by filtering rules, and
when it was read. Rows older than 90 days are removed by the ordinary pruning
pass, so the table holds at most 2,160 rows. Removing the AdGuard Home
connection, or saving one to a different server origin, deletes the stored
hours. No domain, client or query-log entry is stored. See
[Integrations](../guide/integrations.md#history).

### Appearance state and shared topology

Theme, density and table preferences remain browser-local where storage is
available. Clearing site data removes those local preferences.

From schema 33, the topology arrangement is stored on the controller and
shared by all accounts on the site. Operator and above can arrange or reset
it and edit pins and rack placement. The shared arrangement and pins are
included in [portable backups](../operations/backups.md); rack placement is
included from schema 43. A legacy browser arrangement can be offered for import.

Automatic WireGuard collection reads peer public keys, endpoints, allowed IPs,
handshake times and counters. Current reads are held in controller memory;
peer counter rates are stored as telemetry, keyed by interface and public key,
under the metric retention policy below. Tunnel endpoints and allowed IPs are
current-map evidence held in memory, not historical topology records. No private or preshared key is read. The separate helper check is not
a durable VPN history.

## Compatibility reports are not retained

The v0.1.2+ compatibility report is returned only as an optional field of a
successful read-only Inspect response. It is not written to SQLite, a job
directory, diagnostics, or portable backup. Clicking **Export sanitized
compatibility report** serializes that already-sanitized object in the browser;
there is no second router call, controller-side file, or upload.

Once downloaded, `oonfeewrt-compatibility-report.json` is outside oonfeeWRT's
retention and deletion controls. Protect or delete it using the workstation's
normal file policy. It intentionally excludes timestamps, live telemetry,
network configuration, deployment identity, addresses, clients, credentials,
and secrets, but it still describes the router model, firmware, radios, ports,
and capability states. Do not substitute the full Inspect response when a
report is unavailable: that response is not the share-safe format.

## Metric retention

Raw samples are not inserted into SQLite one at a time. They stay in an
in-memory ring until a complete five-minute window is ready, then the completed
rollups are written in one transaction. A shutdown flushes complete buckets and
discards an incomplete bucket rather than presenting partial data as canonical.

The shipped policy is:

| Data | Retention | Detail |
|---|---:|---|
| Raw telemetry samples | Memory only | Lost on restart before the current window completes |
| Five-minute rollups | 14 days | High-resolution recent metrics |
| Hourly rollups | 396 days | The code's 13-month retention value |

Series queries choose resolution from the requested range. Requests beginning
more than 14 days ago, or spanning more than seven days, use hourly data. This
keeps responses bounded and avoids implying that old five-minute points still
exist.

### How Statistics presents retained metrics

The **Statistics** workspace added in v0.1.6 offers 6-hour,
24-hour, 7-day, and 30-day windows. It uses the resolution returned by the
server: the first three normally use five-minute rollups and the 30-day view
uses hourly rollups. It does not upsample hourly history or read raw in-memory
samples.

Expected-but-unobserved timestamps are drawn as gaps and counted in each
card's coverage state. The line is the stored average; the shaded band is the
stored minimum and maximum inside that bucket. The latest value is therefore a
completed historical bucket, not an instantaneous router reading.

Opening Statistics does not focus a device or increase its polling rate. Some
radio and station evidence is collected only while another live detail context
holds the focused tier, so retained radio history can be sparse even when
baseline system and interface history is present. See
[Statistics and historical telemetry](../guide/statistics.md) for how to
interpret each series and its gaps.

## Client inventory and MAC provenance

The normal client-retention cutoff is 30 days after `last_seen`. Schema 23 also
stores each source-relative observation in `client_observations` as device ID,
MAC, scope, and `last_seen`. Authorization independently rejects evidence older
than that cutoff or more than five minutes in the future. Cleanup prunes rows at
the same cutoff even when desired intent retains the merged global client row.

Expiry does not delete policy-set membership or client block/fixed-address
intent. It removes the evidence needed to enforce that exact MAC safely, so
active MAC intent remains stored but Preview fails closed until the currently
adopted Managed Gateway observes the MAC locally again. A Monitor-only
observation remains useful for inventory but neither satisfies nor contaminates
that proof.

Portable restore keeps the merged client inventory and desired intent but
deliberately clears every source-relative observation from the prepared
destination database. Provenance gathered by the source controller is not
portable authorization. A fresh Managed Gateway poll must re-establish local
evidence before MAC-targeted Preview can pass.

## Event and topology retention

| Data | Shipped bound |
|---|---:|
| OpenWrt `logd` events | 24 hours |
| OpenWrt events per device | Newest 50,000 |
| OpenWrt events across the controller | Newest 100,000 |
| Controller and audit events | Newest 100,000, independent of router-log caps |
| Assistant (MCP) call records (`mcp.call`) | Newest 20,000, separate from the other audit events |
| Encoded event text/detail | 64 KiB per row |
| Closed topology intervals | 31 days |
| Current topology intervals | Kept while active; they have no expiry timestamp |
| Wi-Fi association and roaming transitions | 30 days, and at most 200,000 rows across the controller, oldest first |
| Router-log read coverage (spans read without a break) | Until the span ends more than 30 days ago |

When per-device or global row-count caps truncate router-log evidence, the
controller records a continuity gap rather than making the remaining history
look complete. The ordinary 24-hour age prune does not add that marker.
Since v0.1.1, the exact OpenWrt odhcpd IPv6
router-advertisement/no-default-route warning has been condensed into one
warning condition per router-log producer epoch. Repeats increment its
occurrence count while preserving warning severity and
first/latest source evidence; similar or unrelated warnings remain individual
rows. This bounds controller SQLite rows, not the router's own `logd` output.
Correct the upstream IPv6/prefix-delegation configuration or disable IPv6
service on the affected LAN to stop the message at its source.

Association and roaming transitions (schema 32) are copied out of the router
log as it is read, so they outlive the 24-hour router-log rows. Either bound
removes the oldest router time first, and the controller records how far it has
removed: a client or roaming report that reaches back to that point says so and
treats the time before it as a gap, never as present or away.

The 200,000-row cap has not been checked against a busy real fleet. Over 30
days it allows about 6,667 transitions a day across the controller. The only
real event rate measured is one six-minute router capture
(`docs/evidence/2026-08-17-pmf-wedge.log`): 12 hostapd station lines, which
become 7 stored transitions because hostapd logs most changes twice. The mock
router used in development emits no hostapd events, so it sized storage, not
the rate: on the final schema 32, 200,000 synthetic rows take about 34 MB with
all five of their indexes (about 172 bytes a row), and pruning 10,000 rows past
the cap took about 80 ms on a development machine.
A fleet that roams heavily reaches the cap before 30 days, and the reports
then say where their history starts.

Also since v0.1.1, startup condenses exact matching legacy raw rows in one
transaction before the API serves requests. It retains their original
first/latest evidence and receive timing, then removes only the raw duplicates
represented by the condition record. It does not relabel an old record as newly
observed.

v0.1.4 adds the separate, non-destructive current-condition query and guided
card in **Logs → General**. It is independent of event filters and pagination,
names affected routers, totals occurrences, links to **Review IPv6 and Apply**,
and displays only a recent condition backed by a fresh router-log cursor. The
shipped windows are 10 minutes for recent evidence, three minutes for cursor
freshness, and 15 minutes of continuous quiet before historical
classification. The banner clears when evidence is no longer recent; stale or
gapped coverage and unsettled producer changes are **unknown**, not proof of
recovery. Thus a retained compact row can outlive the active card, and removing
a row is neither necessary nor sufficient to fix IPv6 on the router.

Router-clock comparisons are different again: the collector keeps only a
current, successful UTC comparison in memory for the General Logs notice. They
are not a durable clock time series and do not rewrite persisted router event
timestamps. The notice is shown for a fresh absolute offset of at least five
minutes.

### Current topology projection versus retained intervals

v0.1.4 can remove a redundant managed-parent candidate from the **current**
presentation while fresh FDB/LLDP/direct-placement evidence proves that it was
seen only through a multi-hop path. This is a view-time projection, not
retention or data deletion: the raw link interval and its evidence remain in
topology history. If a required source becomes stale, fails, is ambiguous, or
the direct placement closes, the candidate can appear again rather than being
suppressed by old proof.

Clean FDB-only placements are stored as inferred. Missing BusyBox VLAN
provenance is retained as neutral `vlan_available=false` evidence instead of an
edge warning by itself. Unchanged link observations extend the existing
interval instead of closing and recreating equivalent history; closed intervals
still follow the 31-day policy.

### Effective-WAN retention (introduced in v0.1.3)

The collector does not store the raw `ip` route-table output or raw netifd dump
as WAN history. A successful composite observation produces the scoped logical
network state plus a measured Internet topology edge whose port is the kernel
route interface. Current Dashboard and Device Detail use that edge only while
the device is online and both its route source and edge are at most 31 minutes
old.

If either half of the composite read fails, the collector records a source gap
and preserves the last proved network scope instead of replacing it with a
partial guess. Preserved is not the same as current: stale proof does not power
the current WAN selection. Closed route-derived topology intervals follow the
31-day topology policy above. Interface throughput still follows the ordinary
five-minute/hourly metric retention; no distinct per-uplink or failover history
is created.

## Bounded operational history

| Surface | Retention |
|---|---|
| RF scans | Newest terminal result for each stable device/radio identity; pending/running work is preserved |
| Controller-host speed tests | Newest 500 completed or failed attempts, each with the contracted plan it ran under and the provider and endpoint it ran against; an active attempt is separate |
| Speed-test provider | One setting row (provider, LibreSpeed server address, revision, who changed it and when); kept until an Owner changes it, carried by backup and restore |
| Diagnostics jobs | Up to 20 job records; completed ZIP available for 15 minutes |
| Portable backup exports | Up to five job records; completed download available for 15 minutes |
| Restore uploads/previews | Up to five uploads and five previews; 30-minute working retention |

On the first v0.1.1 start, older completed/failed speed-test rows beyond the
newest three are permanently pruned. Back up v0.1.0 data before upgrading if
that history matters.

v0.1.5 migrates schema 20 to schema 23 in order. Schema 21 adds device
`management_mode` and assigns every existing device `managed`, preserving the
v0.1.4 behavior. Schema 22 adds named policy sets, their exact-MAC membership,
and stable firewall-rule set references. Schema 23 adds source-relative
`client_observations`, its MAC lookup, and a case-insensitive global-client MAC
index for bounded policy checks. It drops the legacy Gateway index before
canonicalizing the compatibility role, then rebuilds the database guard that
permits only one managed Gateway from `functions_json` plus `role`. Startup
migration configures no router and does not infer provenance from merged global
client rows or delete user configuration, credentials, secrets, telemetry, or
topology intervals.
The v0.1.4 daemon cannot open schema-23 state, so rollback
requires the matching pre-upgrade schema-20 database, keyring, passphrase, and
old binary/image together.

## Diagnostics content and limits

Diagnostics are generated from stored controller evidence only. Generation
makes no router management call and changes no router.

The bundle can contain controller version/schema/health, stored device
model/firmware/capability facts, coverage state, bounded events, and a redacted
controller-log tail. It excludes controller passphrases, password hashes,
session/CSRF tokens, router credentials, Wi-Fi keys, private keys/certificates,
the raw database/keyring, client notes, and fixed-address assignments.

The generator caps input and output, including 256 devices, 1,024 source rows,
1,000 event rows, a 2 MiB output log tail, 4 MiB per archive member, and 16 MiB
total uncompressed member data. These are safety ceilings, not promised bundle
sizes.

## Portable backups and safety artifacts

An owner can export an encrypted `.oowrtbak` containing a transactionally
consistent database snapshot and portable wrapped key material. It includes
controller accounts/password hashes, settings, desired state, inventory,
telemetry/events, and saved credentials in encrypted form. It excludes active
sessions, the runtime passphrase, router firmware/files, controller logs, and
other backup/diagnostic artifacts.

The export passphrase is separate from the runtime passphrase, is never stored
by the controller, and cannot be recovered. Keep the artifact and its
passphrase in separate protected locations.

Before a confirmed restore replaces live state, the controller writes an
encrypted safety artifact at:

```text
<data-dir>/.oonfeewrt-recovery/safety-<restore-id>.oowrtbak
```

After the applied-restore audit receipt is cleared, retention targets the three
newest recognized safety artifacts. Files referenced by an active restore
marker, receipt, or suppression record are preserved even if that temporarily
exceeds three. Copy any safety artifact needed for long-term retention before
it becomes eligible for pruning.

## What a valid filesystem backup contains

`oonfeewrt.db` and its matching `keyring.json` are one recovery pair. The
passphrase is required to open the keyring but cannot reconstruct a lost
keyring. A keyring from another controller cannot open the sealed credential
records in the database.

Because SQLite uses WAL mode, copying only a live `oonfeewrt.db` can omit
committed data. Use one of these methods:

- SQLite's online `.backup`, followed by a copy of the matching keyring; or
- a clean controller shutdown, then copy the database and keyring together.

For the container, stop it cleanly before copying the persistent volume. Keep
the passphrase file separately.

Verify an isolated pair with the release helper:

```sh
OONFEE_PASSPHRASE_FILE=/absolute/path/to/mode-600-passphrase \
  oonfeewrt-recoverycheck /absolute/path/to/backup/oonfeewrt.db
```

The sibling `keyring.json` must be beside the database. The helper is read-only,
makes no network call, requires current schema, rejects symlinks, and rejects a
non-empty `-wal` or `-journal` sidecar. See [CLI reference](../reference/cli.md).

## Deletion and un-adoption

Deleting a policy set is refused while any enabled or disabled firewall rule
references it. Updating set membership is atomic controller state and affects
referencing rules only after a new Preview and Apply. The set stores exact MAC
identifiers, so portable backups and database copies containing policy sets
remain sensitive even when they contain no client names or live addresses.
Schema 23 retains source-relative client scope (`local`, `upstream`, or
`unknown`) and `last_seen` in `client_observations`, keyed by device and MAC.
MAC-policy validation requires a stored `local` observation from the currently
adopted Managed Gateway. Monitor-only observations neither satisfy nor
contaminate that proof, including after un-adoption. An upgrade leaves the new
table empty, and portable restore deliberately clears its contents rather than
reusing source-controller evidence as destination write authority. Provenance
remains unproved until the next successful managed-Gateway poll; active MAC
desired state blocks Preview in the meantime. Clearing existing
block/fixed-address intent one client at a time remains permitted.

Removing a device deletes its controller inventory and eventually sweeps metric
series that no longer have a device. Un-adoption is not merely database
deletion: it first attempts the reviewed router cleanup, and optional-capability
rollback can block it. Export diagnostics or evidence before removal if the
history is needed.

The controller does not claim that every deletion is recoverable. Treat
account deletion, device removal, retention pruning, and restore replacement as
material operations and preserve a verified backup first.

## Related pages

- [Architecture](./architecture.md)
- [Safety model](./safety.md)
- [CLI reference](../reference/cli.md)
- [Troubleshooting recovery problems](../reference/troubleshooting.md)
- [Installation, backup, upgrade, and restore](../INSTALL.md)
