# Tools

## Controller database tools

`dryrun`, `optdiff`, `stalecheck`, `livecheck`, `recoverycheck`, and `applyone`
open controller state through the same schema-14 cryptographic boundary as the
daemon. The v0.1.6 source schema is **25**: 14 remains the secret-sealing
epoch, 15 is the cross-feature policy semantic boundary, 16 is the attested
observability shape, 17 adds the optional-capability rollback ledger, and 18
adds controller-host speed-test jobs/history. Schema 19 adds the controller
account foundation: canonical roles, enabled/deleted state, ASCII-NOCASE
username uniqueness, last-enabled-owner protection and transactional mutation
audit. Schema 20 adds the closed-topology-history query index and normalizes two
historical topology-source names. Schema 21 adds explicit Managed and Monitor
only device modes, schema 22 adds reusable exact-MAC policy sets, and schema 23
adds source-relative per-device client provenance, the case-insensitive
`clients_mac_nocase` lookup used by bounded policy checks, and a hardened
one-managed-Gateway index. That migration drops the legacy Gateway index before
canonicalizing the compatibility `role`, then rebuilds the guard from both
`functions_json` and `role` so a disagreement cannot bypass it. Schema 24 adds
bounded controller alert rules, incidents, delivery state, and an encrypted
webhook destination. Schema 25 adds the encrypted AdGuard Home connection.
Schema 26 adds `devices.paused_at`, an operator's pause of polling. Schema 34
adds the assistant access setting (off) and marks assistant tokens; every token
that existed before it stays an ordinary script token.
The v0.1.5 release remains a schema-23 checkpoint; v0.1.6 uses schema 25.
The published `v0.1.0-rc.1`, v40 artifact, and
their hardware evidence remain historical schema-17 checkpoints; they do not
describe the current release. Set
`OONFEE_PASSPHRASE_FILE` to an absolute path naming the controller's mode-0600
passphrase file. The tools open `keyring.json` next to the database and refuse a
missing, wrong, or mismatched keyring.

```sh
export OONFEE_PASSPHRASE_FILE=/absolute/path/to/mode-600-passphrase

go run ./tools/dryrun /absolute/path/to/oonfeewrt.db
go run ./tools/optdiff /absolute/path/to/oonfeewrt.db
go run ./tools/stalecheck /absolute/path/to/oonfeewrt.db
go run ./tools/livecheck /absolute/path/to/oonfeewrt.db
go run ./tools/recoverycheck /absolute/path/to/recovery/oonfeewrt.db
go run ./tools/applyone /absolute/path/to/oonfeewrt.db DEVICE_HOST
```

The first five open SQLite with `mode=ro` plus `query_only`. This source build
requires the current schema, 44 and `secret_state.scrub_complete=1`; they never migrate,
finish a scrub or
repair a colliding/partial observability table. Start the controller writable
first when upgrading an older database.
The first four may read the routers named by the store, but do not stage or
apply router changes. `recoverycheck` makes no network calls: it requires an
exact sibling `keyring.json`, opens and validates every sealed record, and
prints counts only. Its validation includes the encrypted alert destination
and AdGuard Home configuration, without contacting either service or exposing
their secrets. Run it on an isolated recovery copy: it refuses sibling
SQLite `-wal` or `-journal` files that contain state rather than blessing a
snapshot whose self-contained database state is uncertain. A transient
`-shm` file and empty sidecars carry no recoverable database pages and are not
treated as backup members.

`applyone` is different: it opens the controller store writable, may migrate an
older database, and applies to the one explicitly named router. Stop the daemon
before using it. Both processes take the same exclusive data-directory lock, so
`applyone` refuses to start while the controller (or another writable tool) owns
the store. Before using it,
take a consistent SQLite `.backup` (or stop/checkpoint cleanly) and copy the
matching `keyring.json`. Do not discover a schema migration during a router
apply. Its direct-write admission gate refuses a missing or unadopted target,
an invalid stored management mode or function set, every Monitor-only target,
and an unsafe MAC-policy scope. Every MAC must have a stored `local` observation
from the currently adopted Managed Gateway; Upstream/Unknown and missing
provenance fail closed before a router write. Monitor-only observations neither
satisfy nor contaminate that proof. This tool does not bypass the
one-managed-Gateway, Preview, policy-set resolution, ownership, rollback, or
health-check safety contracts.

The published fresh-start hardware checkpoint was promoted through schema 16 to
schema 17 and validated there. A later controlled live-lab checkpoint reached
schema 19, v0.1.4 uses schema 20, v0.1.5 uses schema 23, and v0.1.6 uses schema 25. These
are separate evidence epochs: do not infer that an arbitrary retained store has
migrated because the source or release has. Upgrading v0.1.5 to v0.1.6 follows
23 → 24 → 25; upgrading v0.1.4 follows 20 → 21 → 22 → 23 → 24 → 25. These
controller-local migrations make no router call. Before upgrading, retain the
matching pre-upgrade database, keyring, runtime passphrase, and old controller
binary. Downgrading to v0.1.5 requires restoring that schema-23 pair, not merely
replacing the binary. For any older store, start the
matching daemon writable and complete/validate migration before using a
write-capable tool. The five read-only tools require the current schema and
never migrate it; although `applyone` opens writable and can run migrations,
pre-migrating with the daemon keeps schema change separate from a router apply.

Database and keyring are one restore unit. A passphrase cannot recreate the
keyring's random data key. A database copied alone from a live WAL store may be
stale, and a pre-v14 database backup may contain plaintext WLAN/mesh keys and
secret-derived ownership hashes. Migration neither rewrites nor deletes old
backups; protect them and require explicit operator confirmation before
deletion.

## `releasesign`

Makes the signed release manifest that **Update from here** requires. It makes
no network call and never touches a controller or router.

```sh
go run ./tools/releasesign keygen -out /offline/release.key   # prints the public key
go run ./tools/releasesign manifest -tag vX.Y.Z -dir dist/     # oonfeewrt-release.json
go run ./tools/releasesign sign -key /offline/release.key -dir dist/
```

Keep the private key offline and out of this repository. Pin the printed public
key in release builds with `-ldflags "-X main.releaseSigningKey=<public key>"`;
a build without it keeps **Update now** off. The release workflow takes it from
the repository variable `OONFEE_RELEASE_SIGNING_KEY` and publishes the archives
with the unsigned `oonfeewrt-release.json`. To make the release installable,
download those files to the offline machine, run `sign` there, and upload only
`oonfeewrt-release.json.sig` to the same release
(`gh release upload vX.Y.Z dist/oonfeewrt-release.json.sig`). Until the
signature is there, every controller refuses that release.

## `probe.py`

Validates every `[verify]` assumption in the oonfeeWRT design against a real
OpenWrt device. **Run this before writing product code.**

Python 3.8+, standard library only. No `pip install`, no `jq`. Runs on macOS
as shipped.

---

## Prepare the device

The probe needs `/ubus` reachable. On a stock install:

```sh
opkg update
opkg install rpcd rpcd-mod-file rpcd-mod-iwinfo rpcd-mod-luci uhttpd-mod-ubus
uci set uhttpd.main.ubus_prefix=/ubus
uci commit uhttpd
/etc/init.d/uhttpd restart
/etc/init.d/rpcd restart
```

(On OpenWrt 25.x substitute `apk add` for `opkg install`.)

Note what you installed — the probe reports which packages are present, and part
of what you're measuring is how much of this a *stock* device already has. On a
stock 25.12.5 image all of the above was already present and `ubus_prefix` was
already set, so try the read-only run before changing anything.

**The ACL must go on first, and `--write-tests` cannot pass without it.** A stock
device grants no access to `uci.configs` or `iwinfo.devices`, and no access to a
config named `oonfeewrt_probe`, *regardless of which user you authenticate as* —
rpcd's `list read '*'` only expands over the access-groups defined on disk. See
IMPLEMENTATION §10. So:

```sh
scp -O deploy/acl/oonfeewrt.json root@DEVICE:/usr/share/rpcd/acl.d/
ssh root@DEVICE 'touch /etc/config/oonfeewrt_probe /etc/config/oonfeewrt_probe2'
ssh root@DEVICE '/etc/init.d/rpcd restart'
```

The `touch` is required because `uci.add` returns `NOT_FOUND` for a config file
that does not exist — it will not create one. (OpenWrt has no sftp-server, so
plain `scp` fails; use `scp -O`, or pipe through `ssh 'cat > path'`.)

The `oonfeewrt-probe` access group in that file exists only for this tool. Do
not ship it to production devices.

## Run it

Read-only first. This touches nothing:

```sh
python3 probe.py 192.0.2.1 --user root --ask-password
```

Then the important one. This writes, but only to a scratch config no service
reads:

```sh
python3 probe.py 192.0.2.1 --user root --ask-password --write-tests \
  --json /path/outside/repository/report.json
```

The raw JSON can contain device and deployment identifiers. Keep it in private
storage outside the repository and never commit or publish it. For a shareable
read-only compatibility artifact, use the controller's bounded **Export
sanitized compatibility report** instead.

Useful flags:

| Flag | Effect |
|---|---|
| `--https` | use HTTPS (certificate not verified — measuring handshake cost, not trusting the device) |
| `--write-tests` | run the apply/confirm/rollback tests |
| `--poll-seconds N` | length of the CPU-cost window (`0` to skip) |
| `--json PATH` | dump sensitive raw findings for private diffing; keep the path outside the repository |

## What it checks

1. Device identity, and which **class** it is per `DEVICE-BUDGET.md`
2. Full ubus object/method surface, vs. what the architecture assumes
3. Whether **JSON-RPC batching** works
4. **Transport cost** — keep-alive vs. fresh connection, which is the dominant
   cost on weak CPUs
5. Device CPU during a simulated focused poll
6. Which binaries `file.exec` can reach
7. Installed packages and free `/overlay` space
8. Radio data: station fields, survey availability, whether interference and
   airtime are computable
9. DSA switch, firewall4, and **flow-offload settings** (the accounting tradeoff)
10. UCI read path, and how much foreign config already exists
11. **apply / confirm / rollback** — including a deliberate no-confirm test that
    proves the device reverts itself

It ends with a **VERDICT** section translating findings into design decisions.
That's the actual deliverable; the rest is evidence.

## Safety

Read-only unless you pass `--write-tests`. Those tests:

- touch only a scratch config named `oonfeewrt_probe`, which no service reads,
  so applying it cannot affect networking
- never touch `network`, `wireless`, `firewall`, `dhcp`, `system`, or `dropbear`
- clean up after themselves, including on failure
- deliberately let one rollback timer expire, to prove the revert actually happens

Still — run it first on a device you can physically reach. That advice applies to
any tool that writes to a router, including the one you're about to build.

## Then what

Fold anything surprising back into `docs/ARCHITECTURE.md` **before** writing
product code. Findings that would change the design:

Read the report's three-state marks carefully: `PASS` / `FAIL` / `n/a`. An `n/a`
reading **NOT OBSERVABLE** means the ACL blocked the check, not that the device
lacks the capability — never cut a feature on that evidence. (An earlier version
of this tool conflated the two and reported "no DSA" and "legacy iptables" for a
device that has both.)

**The same trap applies to ad-hoc scripts you write alongside this one**, and it
is easy to walk into. A ubus helper that returns `None` on failure, consumed as
`(call(...) or {}).get("results", [])`, turns *one failed call* into *"zero
stations"* — indistinguishable from an empty radio. That pattern produced a
confident, wrong finding during hardware validation (a 131-second "divergence"
between `iwinfo.assoclist` and `hostapd.get_clients` that did not exist; 57
status-checked samples later showed 100 % agreement). Any measurement script
here should return the call status alongside the data and print it, so a failure
can never masquerade as a measurement.

| Finding | Consequence |
|---|---|
| Rollback doesn't revert | Redesign the safety mechanism. Blocking. |
| No batching | Longer poll intervals; revisit the budget |
| Handshake > 120 ms | Persistent connections mandatory; consider ECDSA or HTTP on a management VLAN |
| Hardware offload on | Per-client accounting off by default; surface the tradeoff |
| No survey data | Radios screen loses interference and airtime |
| No DSA | Hide the Ports screen for that device |

Run it against each hardware class you intend to support and diff the JSON. The
differences between them are your capability model, discovered rather than
guessed.
