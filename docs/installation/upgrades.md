# Upgrade and roll back

oonfeeWRT keeps controller state in SQLite plus a separate keyring. Upgrade safety depends on preserving a matching database/keyring/passphrase set before replacing a binary or image.

> **Outcome:** The controller runs v0.2.0 at schema 44 with its existing state intact, and you retain a verified recovery unit matching the version you may need to restore.

## Upgrade from v0.1.8 or earlier {#upgrade-from-v018}

The automatic safety copy and `upgrade.sh` are new in v0.2.0. Supported older
versions upgrade directly to schema 44; no intermediate install is needed.

The database migration is one-way. An older controller refuses a migrated
database. Before it migrates, the new controller copies the database and the
keyring aside, so you do not have to.

Stop any Apply, backup, restore, or diagnostics job first. Keep your runtime
passphrase file. It is never copied.

### Docker Compose

Run these in the directory that holds your `docker-compose.yml`.

```sh
echo "OONFEE_VERSION=v0.2.0" >> .env
docker compose pull
docker compose up -d
```

If `.env` already has an `OONFEE_VERSION` line, edit that line instead of
adding a second. Nothing else changes: the data volume and passphrase stay as
they are.

### Standalone binary

Download the script, then run it. It needs `curl`, `tar`, and `sha256sum` or
`shasum`.

```sh
curl --fail --location --output upgrade.sh \
  https://raw.githubusercontent.com/aiden0rchad/oonfeeWRT/v0.2.0/deploy/upgrade.sh
sh upgrade.sh -v v0.2.0 -b /usr/local/bin/oonfeewrtd
```

Leave out `-v` to install the latest release. Leave out `-b` to use the first
`oonfeewrtd` on `PATH`. The script downloads the archive and `SHA256SUMS` over
HTTPS and stops if the checksum does not match. It keeps the old binary as
`oonfeewrtd.previous` next to the new one. It does not run the binary, read your
data directory, or touch your service. Use `sudo` only if you cannot write to
the binary's directory.

The script replaces only `oonfeewrtd`. It leaves the old
`oonfeewrt-recoverycheck` in place. Install the matching helper from the
checksum-verified v0.2.0 archive, following [the manual binary steps](#_2a-upgrade-a-standalone-binary).
Each helper accepts only its own schema; a v0.1.8 helper refuses schema 44.
Retain the old helper with the old version for checking the safety copy.

Then restart the controller the way you normally start it (your service
manager, or stop it and start it again in the terminal).

### What happens on first start

If the database is older than the new version, the controller:

1. Writes a copy of the database and `keyring.json` to
   `<data-dir>/pre-upgrade/schema-<old>-to-<new>-<UTC time>/`. The folder is
   private (mode 0700) and the files are mode 0600. In the Compose image the
   data directory is `/data`.
2. Logs one line with the folder path and the old and new schema versions, and
   records a `controller.pre_upgrade_copy` event in the audit log.
3. Migrates the database.

A new install makes no copy. The newest three copies are kept. If the copy
cannot be made, for example because the disk is full, the controller does not
start and does not change the database. The error names the folder it tried to
write and the space it needs. Free the space and start it again.

### Go back

Do this only if the new version does not work for you. Changes made after the
upgrade are lost, and router changes are not undone. Never run two controllers
on the same data.

Docker Compose. Set `OONFEE_VERSION` in `.env` back to the old tag, then stop
the service and put the copy back. The image has no shell, so use a temporary
container. Find the volume name with `docker volume ls` (it ends in
`oonfee-data`). Replace `VOLUME` and `FOLDER`, the copy's name under
`pre-upgrade`.

```sh
docker compose stop
docker run --rm --user 65532:65532 -v VOLUME:/data alpine sh -c '
  rm -f /data/oonfeewrt.db-wal /data/oonfeewrt.db-shm &&
  cp -p /data/pre-upgrade/FOLDER/oonfeewrt.db /data/oonfeewrt.db &&
  cp -p /data/pre-upgrade/FOLDER/keyring.json /data/keyring.json'
docker compose up -d
```

Standalone binary. Stop the controller, then put the old binary back and
restore the copy. `DATA` is your data directory and `FOLDER` is the folder the
controller logged.

```sh
mv -f /usr/local/bin/oonfeewrtd.previous /usr/local/bin/oonfeewrtd
rm -f DATA/oonfeewrt.db-wal DATA/oonfeewrt.db-shm
cp -p DATA/pre-upgrade/FOLDER/oonfeewrt.db DATA/oonfeewrt.db
cp -p DATA/pre-upgrade/FOLDER/keyring.json DATA/keyring.json
```

Start the controller again with the same passphrase file.

### Later updates

**Update from here** is switched off in v0.2.0 because the build has no
release-signing key. A standalone binary built with a pinned key can update from **Settings → Updates**
(see [Update from here](#update-from-here)). That works only when the release
was built with a signing key. The page says so when it was not. Docker Compose
installs keep using the commands above.

::: info Controller release notices in v0.2.0
v0.2.0 includes **Settings → Updates**, a compact Settings
badge, and a first-load notice when the daemon's build-stamped executable
version is strictly older than the latest published stable release. For
example, v0.1.5 reports v0.1.6; extra commits or rebuilt images based on the
same v0.1.8 tag do not report v0.1.8 as an update.

Viewers see the badge and Updates tab but never the first-load dialog.
**Remind me later**, the close button, and Escape snooze that target for 7 days.
**Skip this version** permanently dismisses it; **How to update** records the
same dismissal and opens the instructions. Preferences are stored per browser
origin, signed-in account, and target release; a newer target prompts immediately.

Owners and admins can use **Check now** for a fresh check, subject to a
one-minute minimum interval and failure backoff. Automatic checks cache successes
for 12 hours and failures for at least 15 minutes. The instructions show copyable
commands for the build-stamped installation type; unknown installations show
both Compose and standalone guidance. Offline, malformed, development,
prerelease, and unknown-version results stay unavailable or unknown—never
falsely current.

The controller, not the browser, makes a credential-free request to GitHub's
public Releases API. No router inventory or controller/account identity is
uploaded, though the ordinary public request IP and transport metadata remain
visible to the network and GitHub. The result is not an OpenWrt firmware check
and cannot establish security posture. Release notes must be reviewed for
security changes.
:::

When that screen identifies a validated newer target, finish all ongoing
operations first. Preserve a verified matching database, keyring, runtime
passphrase, and old image/binary. For an existing Compose deployment, set the
validated target in the deployment `.env` without changing the volume or
passphrase:

```dotenv
OONFEE_VERSION=v0.2.0
```

Then, from that Compose directory:

```sh
docker compose pull oonfeewrt
docker compose up -d oonfeewrt
```

Confirm the running executable version and sign in after restart. Binary users
must download and verify the target release archive and checksums before the
same clean stop/replacement process, or use **Update from here** below. The
notice itself never installs, restarts, or runs these commands.

### Update from here (standalone binary, Owner only) {#update-from-here}

**Update from here** is switched off in v0.2.0 because the build has no
release-signing key. The workflow below requires a build with a pinned key.

On a standalone binary install, the Owner sees an **Update from here** group on
**Settings → Updates**. Container and unknown installs, Admins and Viewers never
see it. Nothing runs on a timer: an update starts only when the Owner presses
**Update now**, reviews the plan, confirms their password, sets an export
passphrase for the backup and acknowledges the restart.

The controller then:

1. Downloads the release manifest (`oonfeewrt-release.json`) and its signature
   and refuses the release unless the manifest is signed by the release-signing
   key pinned in this build and names the offered tag. The SHA-256 list proves
   the archive is intact; the pinned key proves where it comes from.
2. Downloads the archive for this host and refuses it unless its size and
   SHA-256 match the signed list. An interrupted download is discarded.
3. Takes a portable `.oowrtbak` backup into `<data-dir>/updates/backups/`,
   encrypted with the export passphrase. If the backup fails, the update stops
   and nothing on the host has changed.
4. Stops cleanly, copies the database and keyring aside, keeps the old
   executable beside the new one as `oonfeewrtd.previous`, renames the verified
   executable into place and starts it with the same arguments and environment.
5. If the new version doesn't come up healthy within two minutes and stay
   healthy for ten seconds, it is stopped, the old executable and the copied
   database go back, and the old version starts again on its own. The rollback
   and its reason are shown on **Settings → Updates** and recorded in the audit
   log as `controller.update.rolled_back`.

After a successful update the original process stays as a small parent of the
new version and passes signals to it, so a service manager still sees one
process; stopping it stops both. Restarting signs everyone out. No router is
contacted.

The button stays off, with the reason shown, when:

- the build has no pinned release-signing key (local source builds, for
  example), or the pinned key is invalid;
- the controller was started with a typed passphrase instead of
  `-passphrase-file`, so it can't restart unattended;
- the controller's user can't write to the folder its executable is in
  (for example `/usr/local/bin` owned by root); update by hand instead;
- the host is not Linux or macOS, or there is no newer release. Older releases
  are refused, including an older signed manifest served under a newer tag.

A release build can pin the public key with
`-ldflags "-X main.releaseSigningKey=<base64 public key>"`; the private key is
kept offline and is never in this repository. `tools/releasesign` makes keys,
manifests and signatures.

::: warning Limits of Update from here
- Run the controller under a service manager that stops the whole process
  group (systemd's default `KillMode=control-group`), and restart the service
  once between two self-updates.
- The folder holding the executable must be writable only by the controller's
  own service account. Anyone else who can write there can swap the file after
  it was verified.
- If the new executable can't start at all, recovery runs from whatever is
  at the executable path. If the service keeps failing after an update, put
  `oonfeewrtd.previous` back by hand and start it; it finishes the rollback
  before it opens anything.
- A controller that stops in the middle of a rollback refuses to open its
  data until a start can finish it. It says so in its log.
- The release is checked again when the update starts, but a release withdrawn
  in the last minute can still be installed. Release tags are never reused.
:::

::: info Older starting points
v0.1.6, v0.1.7, and v0.1.8 use schema 25. v0.1.5 uses schema 23.
All upgrade directly to v0.2.0 at schema 44, with a safety copy before the first
migration. Keep the runtime passphrase and the old version for returning.
:::

## What changes when upgrading from v0.1.8 to v0.2.0

The commands and the way back are in [Upgrade from v0.1.8 or earlier](#upgrade-from-v018)
at the top of this page. The first start applies 19 ordered migrations,
**25 → 44**. This is one-way: a v0.1.8 binary refuses the migrated database.
The controller copies the schema-25 database and `keyring.json` aside before
it migrates; keep your runtime passphrase and the v0.1.8 binary or image, which
it cannot copy for you. Do not edit schema metadata.

Speed-test retention rises from 3 to 500 finished tests. New managed and
monitor-only adoption ACLs grant six distinct `/usr/bin/wg show` commands and
thermal-zone list/read access. Earlier adoptions need an acknowledged
**Refresh controller access** to receive those grants. WireGuard peers are
polled every five minutes without a per-device opt-out; no private or preshared
key is read. The separate usteer grant is added only by an acknowledged refresh
on managed access points; it permits `local_info` and `remote_info` every
15 minutes, with no steering or package installation.

For backup operations behind a loopback reverse proxy, requests carrying
`X-Forwarded-For` or `Forwarded` must also carry exactly one
`X-Forwarded-Proto: https`. A direct loopback request without forwarding
headers remains accepted. See [reverse-proxy TLS](./reverse-proxy.md).

## Upgrade v0.1.6 or v0.1.7 to v0.2.0 {#upgrade-v016-to-v017}

Both start at schema 25 and upgrade directly to schema 44. Use
[the procedure above](#upgrade-from-v018). Keep the old version and runtime
passphrase; the controller makes the matching pre-migration safety copy.
Refresh the browser after restart and verify inventory, health, and the
router-write gate. No re-adoption or automatic Apply is required. New
read-only observations may need a separately acknowledged access refresh.

<span id="evaluate-development-without-losing-a-stable-rollback"></span>

## Upgrade v0.1.5 to v0.2.0 {#upgrade-v015-to-v016}

v0.1.5 starts at schema 23. Use [the same procedure](#upgrade-from-v018)
to migrate directly through the intermediate schemas to **44**. No intermediate
controller install is needed. Returning requires the schema-23 safety copy,
its matching keyring, runtime passphrase, and v0.1.5 binary/image. A schema-44
backup cannot be imported by v0.1.5.

Earlier supported versions follow the same direct procedure. v0.1.4 starts at
schema 20, v0.1.0–v0.1.3 at schema 19, and v0.1.0-rc.1 at schema 17. Keep each
starting version and its runtime passphrase with its safety copy.

A portable restore pauses external alert delivery, cancels queued notifications,
and resets evaluation continuity. Review the restored environment before
re-enabling delivery or router writes. An ordinary startup migration does not
perform this restore-specific reset.

For UI exploration without a database or router connection, use the
[isolated demo](../guide/demo.md).

## Before you begin

- Read the release notes for the version you are installing.
- Know whether the current install is a standalone binary or container.
- Locate the data directory or volume and the runtime passphrase file.
- Schedule a clean stop; do not upgrade during Apply, backup, restore, diagnostics generation, RF scan, or optional-package work.
- Preserve enough downtime to verify the new process before resuming changes.

**Router write impact:** Replacing the binary/image and migrating the database do not themselves contact or configure routers. After startup, read-only polling resumes and, for managed devices only when the write gate is open, automatic 802.11k neighbour reconciliation may update runtime hostapd neighbour lists. Monitor-only devices are excluded. A restore, unlike an ordinary upgrade, activates a persistent router-write safety gate.

<span id="version-facts-for-v0-1-7"></span>

## Version facts for v0.2.0

- The current database schema is **44**. Supported older databases migrate
  directly, with a safety copy of their database and keyring before migration.
- v0.1.6–v0.1.8 use schema 25; v0.1.5 uses 23; v0.1.4 uses 20;
  v0.1.0–v0.1.3 use 19; v0.1.0-rc.1 uses 17. Each older controller refuses
  schema 44. Returning requires its matching data and old binary/image.
- Migration preserves existing management modes, policy sets, and credentials.
  Devices predating management modes become **Managed**. Migration does not
  infer local client provenance or silently make a device Monitor only.
- Migration does not configure routers, install packages, or run Apply. Existing
  networks retain **Router managed** IPv6 policy until explicitly changed.
- New WireGuard and thermal readings need an acknowledged access refresh on
  existing devices. Managed-AP usteer status needs its separate read grant.
  Re-adoption is not required.
- `latest` and `0.2` point to v0.2.0. `0.1` stays on v0.1.8.
- `upgrade.sh` replaces only the daemon. Install the matching recovery helper
  from the archive; the v0.1.8 helper refuses schema 44.

## 1. Create a verified pre-upgrade backup

Always use **Settings → Backup & Restore** to export an encrypted `.oowrtbak`,
download it before it expires, record its separate export passphrase, and
verify that the job completed. For the simplest direct rollback,
also retain one of the raw recovery units below before v0.2.0 opens
the live data. The public recovery helper verifies raw databases but does not
extract `.oowrtbak` files. Keep schema 23 for v0.1.5, schema 20 for v0.1.4,
or the exact schema supported by your earlier rollback target. Verify with
that source release's matching recovery helper before replacing it.

For a standalone filesystem recovery pair while the controller is live, use SQLite's backup API:

```sh
install -d -m 0700 /path/to/private-backup
sqlite3 "$HOME/.local/share/oonfeewrt/oonfeewrt.db" \
  ".backup '/path/to/private-backup/oonfeewrt.db'"
cp -p "$HOME/.local/share/oonfeewrt/keyring.json" \
  /path/to/private-backup/keyring.json
```

Verify it:

```sh
OONFEE_PASSPHRASE_FILE="$HOME/.config/oonfeewrt/passphrase" \
  oonfeewrt-recoverycheck /path/to/private-backup/oonfeewrt.db
```

For the documented bind-mounted `docker run` layout, stop cleanly before copying:

```sh
docker stop --time 150 oonfeewrt
install -d -m 0700 /path/to/private-backup
cp -p "$HOME/.local/share/oonfeewrt-container/oonfeewrt.db" \
  "$HOME/.local/share/oonfeewrt-container/keyring.json" \
  /path/to/private-backup/
docker start oonfeewrt
```

For a Compose named volume, stop the service and use trusted volume-snapshot
tooling to preserve the whole volume if you want a direct in-place rollback.
Record the exact Compose project/volume identity and retain the matching
passphrase file. A portable `.oowrtbak` remains the preferred off-host backup,
but restoring it to an older version uses that version's clean-instance path rather
than an in-place file extraction.

Never copy only the main SQLite file while WAL is active. It may omit committed state.

## 2A. Upgrade a standalone binary

1. Download, checksum-verify, and extract v0.2.0 using [Install the binary](binary.md).
2. Stop the old daemon using the same process manager or foreground terminal that started it. Give it time to finish a graceful shutdown.
3. Replace the executable:

   ```sh
   sudo install -m 0755 "$NAME/oonfeewrtd" /usr/local/bin/oonfeewrtd
   sudo install -m 0755 "$NAME/oonfeewrt-recoverycheck" \
     /usr/local/bin/oonfeewrt-recoverycheck
   ```

4. Confirm the installed version:

   ```sh
   oonfeewrtd -version
   ```

5. Start it with the unchanged absolute data directory and unchanged runtime passphrase source.

Do not point a new process at a copied database while leaving the old process running against the same files.

## 2B. Upgrade Docker Compose

Download the exact v0.2.0 Compose file beside the existing one, compare it,
and reapply only intentional local
changes. Do not replace `.env`, `passphrase`, or the named volume:

```sh
curl --fail --location \
  --output docker-compose.yml.v0.2.0 \
  https://raw.githubusercontent.com/aiden0rchad/oonfeeWRT/v0.2.0/deploy/docker-compose.yml
diff -u docker-compose.yml docker-compose.yml.v0.2.0
OONFEE_VERSION=v0.2.0 docker compose -f docker-compose.yml.v0.2.0 config --quiet
```

After reviewing the diff, replace `docker-compose.yml` with the v0.2.0 file or
merge its changes deliberately. Update the existing `.env` without removing
other intentional deployment values. Pin both the release and the publish
address you intend to retain across future lifecycle commands:

```dotenv
OONFEE_VERSION=v0.2.0
OONFEE_HTTP_BIND=127.0.0.1
```

Use the controller's specific trusted management-LAN IP instead of `127.0.0.1`
when remote browsers must connect directly. Then, from that directory:

```sh
docker compose config --quiet
docker compose pull
docker compose up -d
```

The service keeps the existing `oonfee-data` volume and passphrase bind mount.
Confirm that you did not add `-v` to any `down` command.

Loopback remains the default. If you do not persist `.env`, repeat both
`OONFEE_VERSION` and `OONFEE_HTTP_BIND` on every Compose lifecycle command.
Do not publish raw port 8080 to the Internet.

## 3. Verify the upgraded controller

```sh
CONTROLLER_URL=http://127.0.0.1:8080
curl --fail "$CONTROLLER_URL/healthz"
```

Set `CONTROLLER_URL` to `http://<controller-LAN-IP>:8080` instead when `.env`
publishes only on that trusted address.

For Compose:

```sh
docker compose ps
docker compose logs --tail=200 oonfeewrt
docker compose exec oonfeewrt /oonfeewrtd -version
```

In the browser:

1. Sign in again; sessions are process-local and do not survive restart.
2. Confirm the expected devices, site settings, accounts, and event history.
3. Confirm devices resume read-only polling and retain their chosen management
   mode. Devices predating v0.1.5 become **Managed** during schema 21 migration.
   Do not change one to Monitor only merely as an upgrade
   check. When ownership requires a different mode, use the reviewed
   un-adopt/re-adopt workflow and inspect the replacement ACL plan.
4. On a PPPoE or multi-default-candidate Gateway, allow one network/topology
   cycle (up to approximately 15 minutes), then verify the Dashboard path and
   device WAN chart use the installed main-table route's kernel device.
5. Confirm an unavailable route explains its source gap instead of selecting
   an equal-metric, multipath, or unmappable candidate.
6. Open **Settings → Networks** and confirm existing networks show **Router
   managed** IPv6 policy unless you previously chose another policy in a test
   build. Do not select Prefix delegation or Disabled merely as a verification
   step; either choice becomes a router change only after Preview and Apply.
7. If router-clock status matters, review and apply the optional
   controller-access refresh for each previously adopted router, then confirm
   the clock warning clears or reports the actual offset. This access refresh
   does not change router time or NTP settings.
8. For a wired multi-hop layout, confirm the live topology does not show a
   managed downstream device attached directly to multiple upstream devices.
9. Open **Policy Engine → Object Manager** and confirm existing named client sets
   are preserved. Sets are initially empty only when upgrading from before
   their schema 22 introduction. Creating a
   test set changes controller desired state; do not do it as a health check.
10. Generate Preview and verify Monitor-only devices are absent from the target
    fleet and set-backed rules show their exact resolved MAC members. Schema 23
    first introduced source-relative provenance with a successful managed-Gateway
    poll. Upgrades from before schema 23, or portable restores, can temporarily fail active MAC
    intent closed until every referenced MAC has a stored local Gateway
    observation. Monitor-only observations neither satisfy nor contaminate that
    proof. Clear existing block/fixed-address intent per client if needed, or use
    network/zone or explicit IPv4 scope instead.
11. Open **Settings → Backup & Restore** and confirm the pre-upgrade router-write
    gate state is preserved. Existing restore-based suppression must remain
    active until its separate recovery review is complete. Do not resume
    router writes merely to validate an upgrade.
12. Run Preview before the next Apply; do not assume desired and observed state still match after downtime.
13. Review **Statistics**, **Reports**, and **Settings → Accounts**.
    Missing historical buckets must remain gaps, not zero activity.
14. Review **Alerts**, **Firmware**, and **Integrations** without enabling a
    webhook, checking an external service, or installing the optional helper
    just to validate the upgrade. Fresh v0.1.5 upgrades have no alert rules or
    AdGuard connection; controller firmware installation remains unavailable in v0.2.0.

## Roll back v0.1.5 to v0.1.4

The following explains that earlier release transition. When rolling back
directly from v0.2.0, retain its schema-44 recovery unit and use the same exact
pre-v0.1.5 schema-20 target below; schema 23 is not a compatible substitute.

Do not point v0.1.4 at a database that v0.1.5 migrated to schema 23. Rollback is
a matched data restore:

1. Stop v0.1.5 cleanly.
2. Retain the schema-23 database/keyring pair separately for diagnosis or a
   later return to v0.1.5.
3. Restore the verified pre-upgrade schema-20 database and matching
   `keyring.json`.
4. Restore/use the passphrase that belongs to that pair.
5. Install the v0.1.4 binary or set the exact v0.1.4 image tag, then start it.
6. Verify accounts, devices, event history, and polling before making changes.

This rollback removes monitor-only mode, reusable policy sets, and the v0.1.5
UI changes. The restored schema-20 state predates any v0.1.5 set/membership
edits and treats its devices under the v0.1.4 one-managed-Gateway model. It does
not undo router settings deliberately applied while v0.1.5 was running; review
those separately.

If the portable `.oowrtbak` is your only schema-20 recovery point, do not aim
v0.1.4 at the schema-23 volume. Start v0.1.4 against a new empty data directory
or volume, create its temporary owner, and use **Settings → Backup & Restore**
to restore the pre-upgrade artifact with its export passphrase. Confirmation
also uses that clean instance's runtime passphrase. Verify the restored state
before discarding either the old schema-23 data or the recovery artifact.

## Older rollback targets

The v0.1.3 daemon uses schema 19 and cannot open schema 20, 23, 25, or 44. Reaching
v0.1.3 requires its own matching pre-v0.1.4 schema-19 database, keyring, and
passphrase; do not use the v0.1.4 recovery point described above. A portable
schema-19 backup must be restored through clean v0.1.3 state.

The v0.1.1 startup pruning of older speed-test rows cannot be reversed unless
those rows exist in a pre-v0.1.1 backup.

## Roll back to v0.1.0-rc.1

Do not point the RC daemon at a schema-19, schema-20, schema-23, schema-25, or schema-44 database. Rollback is a data restore:

1. Stop the stable controller.
2. Retain its current database/keyring pair separately (schema 44 for v0.2.0).
3. Restore the untouched schema-17 database and matching `keyring.json` captured before migration.
4. Use the prior runtime passphrase file.
5. Install the v0.1.0-rc.1 binary or image.
6. Start and verify the RC.

Controller rollback does not roll back router configuration.

## Troubleshooting and recovery

### Startup refuses to downgrade the database

The database schema is newer than the daemon understands. Stop. Install the compatible newer daemon or restore the older version's matching pre-upgrade database/keyring pair.

### The new daemon cannot unlock the keyring

Verify that the unchanged runtime passphrase file and the keyring from the same data pair are present. Do not create a new keyring over the existing database.

### The controller is empty after upgrade

It is probably using a new path or volume. Stop it before making changes. Reconnect the original data directory/volume and matching passphrase source, then restart.

### Startup stops on a pending controller restore

A confirmed restore finishes at the next start, and only a daemon of the same database schema can finish it. If the daemon was replaced while a restore was pending, startup fails with `failed validation: store: database is at schema vN; closed read-only tools require vM` and changes nothing: the current database and the pending restore stay as they were. Put back the daemon that prepared the restore, start it once so it completes the restore, check the result, stop it cleanly, and then upgrade. Do not remove the restore files under the data directory by hand.

### The UI loads old or missing assets

Reload the page. Official binaries embed content-hashed assets and serve `index.html` without persistent caching. Confirm the proxy does not cache `index.html` or override API `no-store` headers.

### A migration fails

Leave the failed data pair untouched for diagnosis. Restore the verified pre-upgrade pair and old version instead of manually editing `schema_version` or database tables.

## Next steps

- [Back up and restore the controller](../operations/backups.md)
- [Review routine maintenance](../operations/maintenance.md)
- [Verify reverse-proxy TLS](reverse-proxy.md)
