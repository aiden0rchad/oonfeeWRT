---
title: Requirements and compatibility
description: Controller host, network, OpenWrt, storage, and security requirements for oonfeeWRT v0.1.8.
---

# Requirements and compatibility

Use this checklist before installing or adopting a router with **oonfeeWRT
v0.1.8**.

::: info v0.1.8 upgrade and optional-feature requirements
This development branch is **unreleased after v0.1.8** and uses **schema 44**.
The first start migrates schema 25 → 44; v0.1.8 cannot open it afterwards.
Keep a verified pre-upgrade backup and its matching keyring, runtime passphrase,
and v0.1.8 binary/image before upgrading.

v0.1.8 retains v0.1.6 and v0.1.7 schema **25** without a new migration.
Preserve a matching pre-upgrade recovery unit before
opening existing controller data; returning to v0.1.5 requires schema 23.
The optional rpcd helper must be built with a matching OpenWrt SDK and installed
and granted read access manually; ordinary adoption needs no helper. Firmware
catalogue and AdGuard checks require their explicitly chosen outbound paths,
not a cloud account. The installed-app experience depends on browser support
and a secure context; it does not add offline control or native TLS. See
[Firmware](../guide/firmware.md), [Integrations](../guide/integrations.md), and
[Mobile and installed app](../operations/mobile-app.md).
:::

## Controller host

The controller runs separately from managed routers.

| Installation | Supported release platforms |
|---|---|
| Standalone binary | `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64` |
| Container image | `linux/amd64`, `linux/arm64` |

Running the controller on an OpenWrt router is not supported or packaged. Use an
always-on 64-bit computer, NAS, mini-PC, SBC, server, or Mac.

Practical starting capacity:

- 1 GiB RAM;
- 2 GiB free storage; and
- a persistent local filesystem for the data directory.

The engineering envelope is at most 256 MiB steady-state RSS at 25 devices, 2%
of one modern CPU core for an idle fleet, and 2 GiB disk at full 13-month metric
retention. Twenty-five devices is a sizing/evidence target, not a hard adoption
cap. These are release targets, not a promise that every workload or diagnostic
export stays below them.

## OpenWrt devices

The documented minimum is OpenWrt **21.02 or newer** with:

- SSH reachable from the controller host for approved bootstrap and cleanup;
- `rpcd`;
- `uhttpd`; and
- the `uhttpd` ubus handler at `/ubus`.

OpenWrt 24.10 and the 25.12 series are the primary current assumptions. Actual
support is capability-driven because rpcd modules, switch architectures,
wireless drivers, and board packaging differ.

For adoption, prepare:

- the router's management IP address or resolvable name;
- an existing device-administrator login, normally `root`;
- a non-empty router administrator password; and
- independent LuCI or SSH access for recovery.

A factory-default passwordless root account is unsafe. oonfeeWRT warns rather
than blocking an explicitly trusted lab device, but production adoption should
start only after setting a password.

Choose **Managed** only when oonfeeWRT should hold desired-configuration
authority. A site permits at most one managed Gateway. Choose **Monitor only**
for an additional reachable router that should contribute polling, inventory,
telemetry, events, and topology without Preview/Apply authority. Monitor-only
adoption installs the scoped login with the distinct read-only
`oonfeewrt-monitor` ACL; desired/site configuration, optional LLDP
install/config/remove mutations, wireless-neighbor mutation, and other
package/config/remove operations remain fenced. Existing LLDP observation, ACL
maintenance, and un-adoption remain available. A supported RF scan also remains
available after a separate disruption acknowledgement; it can interrupt clients
but has no intended persistent configuration change.

### Capability-dependent OpenWrt components

Base rpcd and netifd provide core authentication, UCI, system, interface, and
network state. Richer views may depend on existing official OpenWrt components
such as `rpcd-mod-luci` or `rpcd-mod-iwinfo`, and on hostapd/driver methods.

Missing components are reported as unavailable or unsupported. Adoption does
not silently install them. The controller-managed optional-package workflow is LLDP,
which separately plans and may install official-feed `lldpd` packages after
explicit approval. See [Capabilities](./capabilities.md).

### Effective-WAN observation prerequisites

v0.1.3's WAN selection needs two read-only facts from a gateway in the same
slow topology poll:

- successful `network.interface dump` through ubus; and
- successful scoped `file.exec` of `/sbin/ip -4 route show table all`.

The shipped ACL has allowed that exact route command since v0.1.0, so upgrading
an already adopted v0.1.2 device requires no ACL refresh, re-adoption, package,
or device-administrator credential. The router must provide the stock `ip`
command and expose an ordinary installed main-table IPv4 default whose kernel
device maps to exactly one active netifd interface that also reports a default
route.

Ordinary single DHCP, static, and PPPoE uplinks satisfy the modeled shape.
Equal-metric distinct defaults, ECMP/multipath, custom policy routing,
`mwan3`, unmappable runtime devices, and bond-member selection remain
unavailable rather than guessed. Those layouts can still be managed outside
oonfeeWRT, but v0.1.8 does not claim their Dashboard WAN path is authoritative.

### Optional router-clock status prerequisites

v0.1.8 can compare fresh router UTC with the controller through
`luci.getUnixtime`, falling back to `luci.getLocaltime` only when the preferred
method is unavailable. A new adoption's reviewed ACL includes these read-only
methods. An adoption created by an older release keeps ordinary polling,
Preview, Apply, and WAN observation without any change; only the clock status
may remain unavailable. If that status is wanted, an Administrator or Owner
must provide the device-administrator credential and separately approve the
updated access payload. Re-adoption is not required, and the controller never
sets the router clock or changes NTP configuration.

## Network reachability

The controller host must be able to reach every router's management address.
Normal operation is outbound L3 communication from controller to router; remote
sites therefore need an existing routed management path or VPN.

oonfeeWRT does not provide:

- a cloud relay;
- automatic NAT traversal;
- multi-site dial-out agents; or
- its own VPN.

Use an existing WireGuard or other routed management network for remote sites.
Multiple monitor-only routers can be observed across those routed subnets, but
oonfeeWRT does not configure the routes, VPN, or remote firewall policy needed
to reach them.

Common ports are:

| Direction | Port/service | Purpose |
|---|---|---|
| Browser → controller | TCP 8080 by default | Bare daemon defaults to `:8080` on all interfaces; supplied Compose publishes host loopback unless `OONFEE_HTTP_BIND` explicitly selects a management IP or wildcard |
| Controller → router | TCP 22 by default | Explicitly approved SSH bootstrap, cleanup, ACL refresh, or optional capability work |
| Controller → router | Router `uhttpd` HTTP/HTTPS port | `/ubus` polling and configuration |
| Controller host → Internet | HTTPS, when used | Release/image downloads, explicit Cloudflare speed tests and official OpenWrt catalogue checks, plus Owner-enabled public webhooks, ntfy servers, api.telegram.org, and browser push services |
| Controller → ntfy | Configured HTTPS port, when enabled or tested | Owner-selected ntfy server; private-LAN destinations require the separate recent-password-confirmed permission |
| Controller → AdGuard Home | Configured HTTPS port, only on request | Explicit aggregate checks against the Owner-configured service; private LAN endpoints are supported subject to destination restrictions and TLS verification |
| Router → package feed | Feed HTTP/HTTPS port, when used | Package-index/install traffic only during an explicitly approved optional-capability workflow |

Router endpoints may use a non-default port when included in the management
address. Firewall rules must permit the actual configured endpoint.

## Container networking

The supplied Compose setup uses bridge networking and publishes port 8080 on
host loopback by default. `OONFEE_HTTP_BIND` can explicitly select one host
management IP or `0.0.0.0`; it does not change the container's internal
`OONFEE_LISTEN=:8080`. In bridge mode:

- add-by-address, adoption, polling, and Apply work over normal routed L3;
- an explicitly requested, bounded IPv4 subnet scan can work where routing
  permits; and
- automatic discovery planning sees the container namespace's eligible
  directly attached IPv4 networks, not the host's LAN interfaces.

Discovery is not ARP- or mDNS-based in any mode. It opens bounded TCP/HTTP
probes and fingerprints stock rpcd with an unauthenticated `/ubus` object-list
request. Linux host networking is an explicit opt-in that lets the planner see
eligible host LAN interfaces; it does not turn discovery into a layer-2
protocol. Docker Desktop does not provide the equivalent interface view for
this use. Add routers by address when the planned networks omit the router's
subnet. Discovery is a convenience, never an adoption requirement.

## Browser-to-controller security

The controller has no native TLS listener. Choose one of these deployments:

1. bind to `127.0.0.1:8080` and use it only from the host;
2. keep the controller on loopback and publish it through a trusted TLS reverse
   proxy; or
3. deliberately bind it to an isolated, trusted management LAN.

Do not expose port 8080 directly to the Internet. A reverse proxy must preserve
WebSocket upgrades and `X-Forwarded-Proto: https` so session cookies are marked
`Secure`. The [installation guide](../INSTALL.md#put-tls-in-front) includes a
minimal Caddy configuration.

## Persistent data and secrets

The data directory must:

- use an absolute path;
- be writable by the controller's operating-system user;
- persist across restarts and container replacement; and
- remain private (`0700` is recommended).

The controller creates `oonfeewrt.db`, `keyring.json`, and private working
directories there. Preserve the database and matching keyring together. The
runtime passphrase must also be recoverable from separate protected storage.

For unattended startup, point `-passphrase-file` or
`OONFEE_PASSPHRASE_FILE` at a regular file that is not group- or world-readable
(`0600` is the documented mode). `OONFEE_PASSPHRASE` is intentionally rejected;
do not put the passphrase value in the environment, Compose file, command line,
or process arguments.

See [Data and retention](../concepts/data-retention.md) before designing backup
or volume snapshots.

## Installation artifacts

Use these artifacts only after the completed exact `v0.1.8` tag workflow and
GitHub release establish publication; source preparation or a tag alone does
not establish availability. For v0.1.8:

- download release archives and `SHA256SUMS` from the v0.1.8 GitHub release;
- reject any checksum mismatch;
- note that macOS binaries are not Developer ID signed or notarized; and
- verify the OCI image's keyless signature before first use where `cosign` is
  available.

The version-pinned image is `ghcr.io/aiden0rchad/oonfeewrt:v0.1.8`. Stable
aliases exist and rolling aliases can advance; only a verified digest pin is
immutable.

## Source-build requirements

Building is not required to run a release. To build the repository:

- Go toolchain **1.26.11** (declared by `go.mod`);
- Node.js **22**;
- npm; and
- a POSIX shell for repository scripts.

Container image builds additionally require Docker Buildx. Browser tests need
the pinned Playwright Chromium installed by `npm --prefix ui run
test:browser:install`.

See [Engineering reference](./engineering.md).

## Verified hardware boundary

The existing physical-router validation record covers:

- Linksys WRT3200ACM; and
- TP-Link Archer C6 v2;

both on OpenWrt 25.12.5. The Archer C6 v2 also passed the full 60-minute class-C
polling/resource budget harness. v0.1.3 adds external, reporter-confirmed
read-only inspection evidence for a Cudy M3000 v2 with Motorcomm YT8821 on
OpenWrt 25.12.5 (`mediatek/filogic`): two physical radios, direct LAN `eth1`,
WAN `eth0`, and no independent switch ports.

That Cudy evidence does not cover adoption/bootstrap, Apply/rollback, WLAN and
client operation, tagged VLAN management, polling/resource budgets, topology,
RF scans, speed tests, un-adoption, or other Filogic boards. Three-or-more-AP
fan-out, real mesh backhaul, wireless uplink, literal peer isolation, the full
Filogic/class-B resource budget, and MT7621 also remain unverified.

v0.1.3's PPPoE/default-route correction has separate evidence: issue #20
provided real route output, and automated regression tests cover the
DrayTek-management-plus-PPPoE shape, lower metrics, equal-metric ambiguity,
direct-interface fallback, composite failure, and rolling API/UI compatibility.
That does not add a third end-to-end hardware-validation target.

This is evidence, not an allow-list. Another OpenWrt device may work, partially
work, or expose driver-specific gaps. Adopt one non-critical device first and
read its capability report.

## Pre-adoption checklist

- [ ] Controller runs `v0.1.8` (`oonfeewrtd -version`).
- [ ] Data directory and matching passphrase backup are protected.
- [ ] Controller healthcheck passes.
- [ ] Browser access is loopback-only, trusted-LAN-only, or behind trusted TLS.
- [ ] Controller host reaches router SSH plus the selected HTTP or HTTPS
      `/ubus` endpoint.
- [ ] Managed versus Monitor only authority is chosen deliberately; any routed
      monitor-only subnet is already reachable from the controller.
- [ ] Every exact MAC used by a policy set, Secure draft, block, or fixed-address
      policy has a stored `local` observation from the currently adopted Managed
      Gateway. Monitor-only observations neither satisfy nor contaminate this
      proof, including after un-adoption. After an upgrade or portable restore,
      allow a successful managed-Gateway poll to recreate missing source-relative
      observations before Preview. Portable restore clears prior observations;
      stale or implausibly future-dated evidence is never authorization.
- [ ] Router runs supported OpenWrt with `rpcd` and the `uhttpd` ubus handler.
- [ ] A gateway provides the stock `/sbin/ip`; the standard adoption payload
      will grant its exact read-only route command to the scoped login.
- [ ] Router administrator password is set.
- [ ] OpenWrt configuration backup exists.
- [ ] Independent LuCI/SSH recovery path is available.
- [ ] The first target is non-critical.
- [ ] You understand the access payload and will review capability gaps before
      Apply.

## Verify the controller host

```sh
oonfeewrtd -version
oonfeewrtd \
  -listen 127.0.0.1:8080 \
  -healthcheck
```

The healthcheck must exit successfully and the running controller's `/healthz`
body must be exactly `ok`. Then sign in, open **Devices**, and use read-only
Inspect before authorizing adoption.

For failures, use [Troubleshooting](./troubleshooting.md).
