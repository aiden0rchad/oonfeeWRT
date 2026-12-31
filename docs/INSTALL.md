# Install oonfeeWRT

> **Upgrade caution:** v0.2.0 migrates supported older databases to **schema 44**.
> Before migration the controller copies the database and keyring aside. Keep
> the runtime passphrase and old binary/image. Returning requires that copy
> and the old version. Follow [migration and rollback](installation/upgrades.md#upgrade-from-v018).
> Ordinary adoption remains agent-free; firmware checks do not flash routers.

oonfeeWRT is a controller that runs on a computer, NAS, or server. It does not
replace OpenWrt firmware and no controller binary runs on a router.

This guide targets `v0.2.0`, with controller schema **44**. Publication and
artifact availability are established only by the completed exact-tag workflow
and [GitHub release](https://github.com/aiden0rchad/oonfeeWRT/releases/tag/v0.2.0),
not source preparation or a tag alone. Back up both the
controller and each router before using it on a network you cannot afford to
interrupt. Upgrade and rollback from historical `v0.1.0-rc.1` are documented
below.

## What can change a router

Nothing is installed merely by starting the controller, scanning, or adding a
device address. Router changes are separate, default-off actions:

1. **Controller access payload during adoption:** after an explicit prompt,
   one rpcd ACL JSON file and one scoped `oonfeewrt` login are added. This is not
   a package, executable, daemon, service, or firmware change. The supplied
   administrator credential is used for that SSH action and is not stored. A
   Managed device receives the managed ACL group; a Monitor only device
   receives the distinct read-only `oonfeewrt-monitor` group.
2. **LLDP capability:** after adoption, a separate workflow may install the
   official OpenWrt `lldpd` package and its feed dependencies. Refreshing the
   package index, installing the displayed exact plan, and configuring physical
   interfaces each require their own acknowledgement. Rollback restores the
   recorded configuration and service state and removes only packages recorded
   as additions.
3. **Network configuration:** WLAN, network, DHCP, firewall, and explicit IPv6
   policy changes occur only after Preview and Apply. They are controller
   desired state, not hidden adoption side effects. Existing networks upgrade
   to **Router managed**, which leaves their IPv6 settings unchanged. Explicit
   **Prefix delegation** or **Disabled** policy is the sole narrow exception to
   section ownership: it may patch allowlisted options on the exact existing
   management LAN, its single matching DHCP section, and conventional
   `wan`/`wan6`; it never creates, claims, renames, or deletes those foreign
   sections, and ambiguous or conflicting layouts block Preview.

Monitor-only devices remain available to polling, inventory, telemetry,
events, and topology, including across routed management subnets. They are
excluded from Preview, Apply, desired/site configuration, optional LLDP
installation/configuration/removal, wireless-neighbor mutations, and other
package/config/remove operations. Existing LLDP observation, scoped ACL
maintenance, and un-adoption remain available. The controller host must already
reach their SSH and HTTP or HTTPS `/ubus` endpoints; oonfeeWRT creates no route
or VPN.

A supported Monitor-only radio can still run a separately acknowledged RF
scan. This is an active, transient observation that may interrupt clients while
the serving radio is off-channel; it has no intended persistent configuration
change.

Un-adoption removes the scoped login and ACL. It is blocked until any recorded
LLDP capability is rolled back, so package residue cannot be silently orphaned.

## Choose a controller host

Use a supported 64-bit Linux or macOS host on the management LAN:

- `linux/amd64`, `linux/arm64`, `darwin/amd64`, or `darwin/arm64` for binaries;
- `linux/amd64` or `linux/arm64` for the container image;
- network reachability from the controller to each OpenWrt management address.

The controller's HTTP listener has no native TLS. Bind it to loopback by
default. Use a trusted reverse proxy for TLS or deliberately bind to a trusted,
isolated management LAN.

## Install the binary

Set the release and platform. On macOS, `uname -m` reports `x86_64` rather than
the archive's `amd64`, so normalize it:

```sh
VERSION=v0.2.0
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  arm64|aarch64) ARCH=arm64 ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
NAME="oonfeewrt_${VERSION#v}_${OS}_${ARCH}"
BASE="https://github.com/aiden0rchad/oonfeeWRT/releases/download/$VERSION"

curl --fail --location --remote-name "$BASE/$NAME.tar.gz"
curl --fail --location --remote-name "$BASE/SHA256SUMS"
grep "  $NAME.tar.gz\$" SHA256SUMS > "$NAME.sha256"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum --check "$NAME.sha256"
else
  shasum -a 256 --check "$NAME.sha256"
fi
tar -xzf "$NAME.tar.gz"
"$NAME/oonfeewrtd" -version
```

The macOS binaries are not Developer ID signed or notarized.
Use the checksum-verified archive above; do not bypass a checksum mismatch.

Keep the extracted binary in that directory or install it on `PATH`:

```sh
sudo install -m 0755 "$NAME/oonfeewrtd" /usr/local/bin/oonfeewrtd
sudo install -m 0755 "$NAME/oonfeewrt-recoverycheck" \
  /usr/local/bin/oonfeewrt-recoverycheck
```

Create separate private directories for persistent state and the unattended
passphrase. The database and `keyring.json` are created in the data directory.
Keep that directory mode `0700`. v0.1.0 and later force newly created SQLite
database, WAL, and SHM files to mode `0600`. Historical `v0.1.0-rc.1` relied on
the process umask for its sidecars, so keep `umask 077` during an RC upgrade.

```sh
install -d -m 0700 "$HOME/.local/share/oonfeewrt" "$HOME/.config/oonfeewrt"
umask 077
head -c 32 /dev/urandom | base64 > "$HOME/.config/oonfeewrt/passphrase"
chmod 600 "$HOME/.config/oonfeewrt/passphrase"

oonfeewrtd \
  -data-dir "$HOME/.local/share/oonfeewrt" \
  -passphrase-file "$HOME/.config/oonfeewrt/passphrase" \
  -listen 127.0.0.1:8080
```

Open `http://127.0.0.1:8080` and create the first owner. The generated
passphrase enables unattended restarts: it is no longer an independent second
factor, so protect it with host permissions and backups. Setting
`OONFEE_PASSPHRASE` is rejected; secrets never belong in environment values.

For an interactive start, omit `-passphrase-file`. A terminal prompts twice on
first run and once after each restart.

## Run the container

After publication, the version-pinned release image is
`ghcr.io/aiden0rchad/oonfeewrt:v0.2.0`. It is multi-platform, defaults to
UID `65532`, and has no shell or package manager. The command below instead uses
your non-root host UID with bind-mounted state, which keeps permissions and
backups straightforward on both Linux and Docker Desktop.

Install `cosign` from the
[official Sigstore instructions](https://docs.sigstore.dev/cosign/system_config/installation/),
then verify the GitHub Actions keyless identity before first use. At publication,
the `0.2.0`, `0.2`, and `latest` aliases point to v0.2.0. The `0.1` tag stays
on v0.1.8; rolling aliases can advance. Pin `v0.2.0` for the release
version, or its verified digest for immutable deployment identity.

```sh
[ "$(id -u)" -ne 0 ] || { echo "run Docker as a non-root user" >&2; exit 1; }
install -d -m 0700 \
  "$HOME/.config/oonfeewrt" \
  "$HOME/.local/share/oonfeewrt-container"
umask 077
head -c 32 /dev/urandom | base64 > "$HOME/.config/oonfeewrt/passphrase"
chmod 600 "$HOME/.config/oonfeewrt/passphrase"
```

Bridge mode works on Linux and Docker Desktop. It intentionally publishes only
to host loopback. The shipped discovery path is a bounded TCP `/ubus` scan, not
ARP or mDNS; a bridge usually does not expose the router's LAN subnet, so adopt
by address.

```sh
cosign verify \
  --certificate-identity "https://github.com/aiden0rchad/oonfeeWRT/.github/workflows/release.yml@refs/tags/v0.2.0" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  ghcr.io/aiden0rchad/oonfeewrt:v0.2.0

docker run -d \
  --name oonfeewrt \
  --restart unless-stopped \
  --read-only \
  --user "$(id -u):$(id -g)" \
  --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --stop-timeout 150 \
  --tmpfs "/tmp:rw,noexec,nosuid,nodev,uid=$(id -u),gid=$(id -g),mode=0700" \
  -p 127.0.0.1:8080:8080 \
  --mount "type=bind,source=$HOME/.local/share/oonfeewrt-container,target=/data" \
  --mount "type=bind,source=$HOME/.config/oonfeewrt/passphrase,target=/run/secrets/oonfee-passphrase,readonly" \
  -e OONFEE_DATA_DIR=/data \
  -e OONFEE_LISTEN=:8080 \
  -e OONFEE_PASSPHRASE_FILE=/run/secrets/oonfee-passphrase \
  ghcr.io/aiden0rchad/oonfeewrt:v0.2.0
```

To use Compose instead of the direct `docker run` command, create a private
deployment directory, download the exact v0.2.0 file, and create its dedicated
mode-0600 passphrase. The service uses the same release image, a named data
volume, and a loopback-default bridge mapping. Its `OONFEE_HTTP_BIND` override
can select one deliberate management address; host networking remains an
explicit Linux-only edit documented in the file.

```sh
install -d -m 0700 oonfeewrt-compose
cd oonfeewrt-compose
umask 077
curl --fail --location \
  --output docker-compose.yml \
  https://raw.githubusercontent.com/aiden0rchad/oonfeeWRT/v0.2.0/deploy/docker-compose.yml
head -c 32 /dev/urandom | base64 > passphrase
sudo chown 65532:65532 passphrase
sudo chmod 600 passphrase

printf '%s\n' \
  'OONFEE_VERSION=v0.2.0' \
  'OONFEE_HTTP_BIND=127.0.0.1' > .env
chmod 600 .env
docker compose up -d
```

The v0.2.0 Compose file keeps the loopback default but accepts
`OONFEE_HTTP_BIND=<controller-LAN-IP>` when browsers must connect directly from
a trusted management LAN. This changes only host-side publishing.
`OONFEE_HTTP_BIND=0.0.0.0` explicitly publishes on every host IPv4 interface;
it is not a browser URL. Prefer one concrete host IP, use a literal IP during
first-owner setup, enforce firewall policy, and do not expose the controller's
unencrypted port 8080 to the Internet.

On Linux, host networking lets the on-demand subnet scanner enumerate eligible
host LAN interfaces. Replace the `-p` line with `--network host` and set
`-e OONFEE_LISTEN=127.0.0.1:8080`. The scanner performs a bounded TCP probe for
an unauthenticated OpenWrt `/ubus` endpoint; it does not implement ARP or mDNS.
An ordinary bridged container may not see a host-LAN subnet to scan, so use
add-by-address there. Adoption, polling, Preview and Apply work over routed L3
in either mode.

## Put TLS in front

Keep the controller on loopback and proxy it from the same host. A minimal Caddy
site is:

```text
oonfeewrt.example.internal {
    reverse_proxy 127.0.0.1:8080
}
```

Use a name and certificate trusted by your clients. Preserve WebSocket upgrades
and `X-Forwarded-Proto: https`; Caddy does both by default. The controller then
marks session cookies `Secure`. Do not expose port 8080 directly to the Internet.

## Back up and upgrade

`oonfeewrt.db` and its sibling `keyring.json` are one recovery unit. A copied
database without its matching keyring cannot reveal sealed credentials, even
with the passphrase. Back up the passphrase separately.

For a live binary install, use SQLite's backup API rather than copying a
WAL-mode database file directly:

```sh
install -d -m 0700 /path/to/private-backup
sqlite3 "$HOME/.local/share/oonfeewrt/oonfeewrt.db" \
  ".backup '/path/to/private-backup/oonfeewrt.db'"
cp -p "$HOME/.local/share/oonfeewrt/keyring.json" \
  /path/to/private-backup/keyring.json
```

Verify a restore pair before depending on it:

```sh
OONFEE_PASSPHRASE_FILE="$HOME/.config/oonfeewrt/passphrase" \
  oonfeewrt-recoverycheck /path/to/private-backup/oonfeewrt.db
```

For a container install, stop it cleanly before copying the bind-mounted state.
This avoids requiring SQLite tooling inside the scratch image:

```sh
docker stop --time 150 oonfeewrt
install -d -m 0700 /path/to/private-backup
cp -p "$HOME/.local/share/oonfeewrt-container/oonfeewrt.db" \
  "$HOME/.local/share/oonfeewrt-container/keyring.json" \
  /path/to/private-backup/
docker start oonfeewrt
```

For a Compose named volume, stop the service and use trusted volume-snapshot
tooling to preserve the whole volume before v0.2.0 opens it. Record the exact
Compose project/volume identity and retain the matching passphrase file. This
raw snapshot is the simplest direct rollback path; never copy only the main
SQLite file while WAL may be active.

Verify the copied pair with the release archive's `oonfeewrt-recoverycheck`
before restarting after a real restore.

To upgrade, retain that backup, stop the old process cleanly, replace the binary
or container tag, and restart with the same data volume and passphrase file. The
controller migrates its database on startup and refuses an unsupported downgrade.

### Upgrade from v0.1.8 to v0.2.0

Stop running Apply, backup, restore, and diagnostics jobs. Keep the runtime
passphrase and v0.1.8 binary/image. Set `OONFEE_VERSION=v0.2.0` and pull/recreate
the Compose service, or replace the standalone binary and matching recovery
helper from the verified archive. `upgrade.sh` replaces only `oonfeewrtd`, leaving
the old helper behind. The v0.1.8 helper accepts only schema 25 and refuses 44.

On first start the controller copies the database and keyring to
`<data-dir>/pre-upgrade/schema-25-to-44-<UTC time>/`, then migrates to schema 44.
If the copy cannot be written, startup stops without changing the database.
The runtime passphrase is never copied. To return, stop v0.2.0, restore that
matching database/keyring pair and the old version, and restart with the same
passphrase. Changes made since upgrading are lost; router changes are not undone.
See [the exact commands](installation/upgrades.md#upgrade-from-v018).

<span id="upgrade-from-v0-1-6"></span>

### Upgrade from v0.1.6 or v0.1.7

Use the same direct procedure. These releases also start at schema 25 and end
at schema 44. No intermediate install or re-adoption is required. Keep their
matching old version and runtime passphrase with the safety copy.

### Upgrade from v0.1.5 and roll back

Use the same direct procedure from schema 23 to schema 44. To return, restore
the schema-23 safety copy with its keyring, passphrase, and v0.1.5 binary/image.
A schema-44 portable backup cannot be imported by the older release.

### Upgrade from v0.1.4 and roll back

Use the same direct procedure from schema 20 to schema 44. To return, restore
the schema-20 safety copy and matching old version. Devices predating management
modes become Managed; no router configuration is applied by migration.

v0.1.0–v0.1.3 start at schema 19 and follow the same direct procedure to schema
44. Retain the matching old release and passphrase with its schema-19 copy.

### Upgrade from v0.1.0-rc.1 and roll back

Use the same direct procedure from schema 17 to schema 44. Returning requires
the schema-17 safety copy, matching keyring, runtime passphrase, and RC binary
or image. Never point an older daemon at schema 44 or change schema metadata.

After any upgrade, refresh the browser, check inventory and polling, and review
the router-write gate. New WireGuard, temperature, and managed-AP usteer reads
need a separately acknowledged access refresh on previously adopted devices.

**Update from here** is switched off in v0.2.0 because the build has no
release-signing key. Use Docker or the script. A standalone build with a pinned
key supports the Owner-operated [update workflow](installation/upgrades.md#update-from-here).

## Portable backup and restore

v0.1.0 automates the paired recovery workflow above. An owner can export one encrypted native
`.oowrtbak` containing a consistent live-WAL database snapshot and matching
wrapped key material from **Settings → Backup & Restore**. The artifact includes
controller state only; it is not a backup of foreign or unmanaged router UCI.

Use TLS through the trusted reverse proxy above, or access the controller
directly on loopback. Export start/download and restore mutations require recent
account-password reauthentication. Choose a separate export passphrase of at
least 16 Unicode characters and at most 4096 UTF-8 bytes; it is not stored by
the controller. Restore accepts the raw `.oowrtbak`, authenticates and migrates
only a disposable copy, and shows manifest identity, source/target schema and
recovery counts before any replacement.

Confirmation requires that export passphrase again, the current controller
runtime/boot passphrase, exact `RESTORE CONTROLLER`, and all four safety
acknowledgements. The runtime passphrase is not the signed-in account password.
For a container, keep `/data` on the same persistent volume and keep the same
protected `OONFEE_PASSPHRASE_FILE` across ordinary restarts; otherwise the
database/keyring pair will not reopen. The confirmed restore uses a controlled
in-process restart, not an unattended router operation.

Before replacement, the controller retains the prior pair as a mode-0600
encrypted artifact at
`<data-dir>/.oonfeewrt-recovery/safety-<restore-id>.oowrtbak`, protected by the
same export passphrase used for confirmation. It is not automatically expired
by time. After the applied-restore audit receipt is cleared, retention targets
three recognized safety artifacts, fills available slots newest-first and
prunes the rest. Artifacts referenced by an active restore marker, receipt or
suppression record are always preserved, even if that temporarily exceeds
three. For longer retention, copy one to protected backup storage
before pruning and document its passphrase separately. It can be uploaded through
the same staged restore workflow later.

Successful restore revokes all controller sessions. Restored desired state is
never automatically applied to routers, and router writes remain persistently
suppressed until an owner reauthenticates and enters exact
`RESUME ROUTER WRITES`. Read-only monitoring of restored devices may resume
after restart while that gate remains active. Removing it immediately
re-enables automatic 802.11k neighbour maintenance; the reconciler may write
hostapd RRM neighbour state even though restored desired configuration is not
automatically Applied. Review the restored inventory and intent before
removing the gate.

## First adoption

1. Set a root password in LuCI before adoption. A factory-default passwordless
   OpenWrt account is unsafe.
2. Open **Devices**, scan or add the router by management address, and inspect
   the reported model, firmware, SSH host key, and warnings.
3. Read the controller-access-payload disclosure. Select it only if you accept
   the ACL file and scoped-login changes described above.
4. Enter the router credential only when prompted. Review the read-only
   inspection and, when sharing hardware evidence, use its sanitized
   compatibility-report export rather than the raw response.
5. Leave LLDP off unless measured physical topology is worth installing an
   official router package. If enabled, review every package and interface plan.

The controller never needs a custom OpenWrt image or controller-authored router
package. See [`FRESH-START-VALIDATION.md`](FRESH-START-VALIDATION.md) in this
release archive for the factory-reset proof and known evidence gaps.
