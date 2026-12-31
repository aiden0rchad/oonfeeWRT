# oonfeeWRT v0.2.0

v0.2.0 is a large release: a redesigned interface, many new read-only views,
more ways to be alerted, a safer Apply, and safer upgrades.

**Read this before you upgrade.** The first start changes the database from
schema 25 to schema 44. This is one-way: v0.1.8 cannot open the database
afterwards. The new version copies the old database and keyring aside first, so
you can go back. The steps are under **Upgrade and go back** below.

Prepared December 31, 2026. Publication is established only by a completed
exact `v0.2.0` tag workflow and the GitHub release. Source notes, pull-request
checks, or a tag alone do not establish that artifacts are ready. Verify
standalone archives with `SHA256SUMS` and verify the container's keyless
signature, provenance, SBOM, and immutable digest.

## Highlights

**Interface**

- A redesigned interface with eight sections, tabbed panels for devices and
  clients, and quick search with Ctrl+K or Cmd+K.
- One topology layout shared by everyone on the controller, with manual pins.

**See more of your network**

- Wi-Fi quality per access point, a channel analyser built from your own scans,
  and the 802.11r/k/v state each network really has.
- Roaming history for 30 days, availability reports for routers and clients, and
  a hint for clients that stay on a weak access point.
- Switch ports with speed, duplex and history, and a drawing of your rack.
- WireGuard peers, handshakes and traffic. No private or preshared key is read.
- Up to 500 speed tests, compared with the plan you pay for, and optionally run
  against your own LibreSpeed server.

**Alerts and connections**

- Alerts by ntfy, Telegram and browser push as well as webhook.
- New alert conditions, among them memory, CPU, temperature, roaming, switch
  ports, WireGuard, slow Internet, and a chosen client going offline.
- Optional and off by default: MQTT, Home Assistant discovery, hourly AdGuard
  Home history, and read-only access for an AI assistant you already use.
- API tokens that expire, for scripts.

**Everyday use**

- Pause a device without removing it.
- A notice when a new release is out.

## Changes to Apply

- Every device gets its full time budget. Before, a run over several devices
  shared three minutes, and the last ones could be left on the old settings.
- When a run stops at a device, you can continue with the devices it did not
  reach. You are asked to agree to which ones are written and which are left.
- A change that worked is recognised when the router's answer was lost, and only
  on evidence. Without it the result is **Unknown**, and it says how to undo it.
- **Reverted** is shown only when the old settings were seen on the device.
- A lost answer to the apply itself is followed up. Before, it showed only that a
  request had failed although the change could be live.

## Check your Wi-Fi passwords

A password must have 8 to 63 characters, or be a key of 64 hexadecimal digits
with WPA2. OpenWrt does not start a network with any other. v0.2.0 says so in
Preview. **If an enabled network has such a password, no change can be applied to
any device until you correct it.** A disabled network is not checked.

## Also fixed

- Access recovery after a firmware upgrade that adds an SSH key type, and an
  access file that firmware upgrades used to delete
  ([#45](https://github.com/aiden0rchad/oonfeeWRT/issues/45)).
- Missing Wi-Fi client totals on routers with a WDS link
  ([#49](https://github.com/aiden0rchad/oonfeeWRT/issues/49)).
- Preview and Apply refused for an access point that was probed while a WDS link
  was connected.
- Every Apply reverted on an access point that joins the network over the air.
  Wireless uplinks are still not verified on real hardware.
- Clients left out of the counts when no gateway is adopted, or when the adopted
  gateways are on other subnets.
- No WAN interface and no traffic chart for a monitor-only gateway.
- Key errors that hostapd logs during a normal fast roam are shown as
  information, with the reason.
- Go is 1.26.12, which fixes three vulnerabilities in the HTTP code the
  controller uses.

## Upgrade and go back

Stop any running Apply, backup, restore or diagnostics job, and keep your runtime
passphrase file. It is never copied.

- **Docker Compose:** set `OONFEE_VERSION=v0.2.0` in `.env`, then run
  `docker compose pull` and `docker compose up -d`.
- **Standalone binary:** use `upgrade.sh` or replace the binary by hand. The script
  replaces only `oonfeewrtd`. Install `oonfeewrt-recoverycheck` from the same
  archive too: the old one does not accept the new database.

On first start the controller writes a copy to
`<data-dir>/pre-upgrade/schema-25-to-44-<UTC time>/` and then migrates. If it
cannot write the copy, it does not start and changes nothing.

To go back, stop the controller, put that copy and the old version back, and start
it with the same passphrase. Changes made since the upgrade are lost, and router
changes are not undone. The exact commands are in
`docs/installation/upgrades.md`.

The image tag `0.1` stays on v0.1.8. The tags `latest` and `0.2` point to v0.2.0,
so an installation that follows `latest` migrates at its next pull.

After the upgrade:

- **WireGuard and temperature readings need new permissions on routers you
  already adopted.** Open the device, choose the **Manage** tab, and use **Review
  or refresh controller access payload** (**Review or refresh read-only
  observation ACL** on a monitor-only device). usteer status on managed access
  points needs the same step. Until then these values are shown as unavailable.
- **Behind a reverse proxy,** backup, restore and API token requests need exactly
  one `X-Forwarded-Proto: https`, from a proxy on loopback or listed in
  `OONFEE_TRUSTED_PROXIES`.
- The controller asks GitHub's public releases page whether a newer version
  exists. It sends no inventory and no identity.

**Update from here** under Settings → Updates is switched off in this release. It
needs a release-signing key, and this build has none. Update with Docker or the
script.

## Validation and evidence limits

- Upgrades from databases made by v0.1.0-rc.1, v0.1.0, v0.1.3, v0.1.4, v0.1.5,
  v0.1.6 and v0.1.8 were tried with standalone builds on macOS. Each migrated,
  kept its login and passed the integrity check. Going back to v0.1.8 with the
  safety copy worked. The same was not tried with the container image.
- Reporters tested builds of `main` from before the last changes on real
  hardware. [@flubba](https://github.com/flubba) confirmed access recovery and two
  real firmware upgrades on a Tenda BE12 Pro and a D-Link DAP-X1860, and upgraded
  a v0.1.8 controller from schema 25 to 44.
  [@ishanpendharkar](https://github.com/ishanpendharkar) confirmed the WDS fix on
  Linksys WHW03 routers.
- [@oddballza](https://github.com/oddballza) tested the final Apply changes on one
  Extreme WS-AP3915i with OpenWrt 25.12.7: normal changes, and lost answers to the
  apply and to the confirm. Each time the reported result matched the device.
- **Not tried on real hardware:** an Apply to several devices in one run,
  **Continue** after an interrupted run, a controller that stops during an Apply,
  the final form of the client count and the fast-roam log lines, and the later
  fixes for WDS links, wireless uplinks and several subnets. Automated tests
  against a simulated router cover these.
- ntfy, Telegram, browser push, AdGuard Home, Home Assistant and assistant access
  were tested against local stand-ins, not the live services.
- Most screenshots in the documentation show the earlier interface.

Thanks to [@oddballza](https://github.com/oddballza),
[@flubba](https://github.com/flubba) and
[@ishanpendharkar](https://github.com/ishanpendharkar) for code, reports and tests.
