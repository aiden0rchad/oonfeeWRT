---
title: Capabilities and limits
description: What oonfeeWRT v0.2.0 can do, what depends on device evidence, and what is unavailable.
---

# Capabilities and limits

This is the user-facing capability boundary for **v0.2.0**.
The release-specific rows below retain their named version boundaries.
It is intentionally narrower than the long-term roadmap. Release inclusion
does not imply that every optional capability has physical-hardware evidence;
the boundaries below distinguish source tests from live validation.

## How to read status

| Status | Meaning |
|---|---|
| **Shipped** | Present in v0.2.0 source, UI/API, and automated tests; not a published release claim |
| **Hardware-verified** | Exercised on the published physical-router validation setup |
| **Capability-dependent** | Shipped, but visibility or operation depends on the router, driver, package set, and measured source |
| **Source-tested only** | Automated contracts exist, but the published hardware run did not execute the disruptive or optional operation |
| **Unverified** | Intended/shipped path lacks the stated physical topology or hardware proof |
| **Unavailable** | Not provided by v0.2.0 or deliberately outside the project boundary |

An unavailable measurement is not a zero. The UI distinguishes unknown,
unsupported, stale, partial, and observed-empty evidence.

## Corrections in v0.1.8

- Null or omitted LLDP package lists are normalized to arrays before the
  Devices view renders them. An empty controller-added list says **none
  recorded**; existing LLDP errors, ownership, and rollback behavior remain.
- Each configured radio keeps its authoritative UCI `wifi-device` section key,
  including when several sections share one PHY. Invalid, duplicate, or
  ambiguous targets are rejected before router writes; affected devices need a
  re-probe and fresh, unambiguous Preview before any separately authorized Apply.

These corrections add no schema migration, permission, package action, or
configuration authority.

## New in v0.1.7

v0.1.7 refines the existing controller rather than introducing new router
authority or collection methods:

- **Precision shell:** a collapsible 56px/184px sidebar with Workspace and
  Insights groups, a compact signed-in profile shortcut, and the attributed
  Lucide orbit project mark. Mobile navigation keeps full labels and touch targets.
- **Settings navigation:** Firmware and Integrations are Settings tabs with
  bookmarkable `?section=` URLs. Legacy standalone routes still work. Role
  restrictions, explicit check actions, and recovery gates remain unchanged.
- **Compact fleet summary:** one shared responsive strip with labels and
  source notes on the left and values on the right. Missing/unknown evidence
  stays visible; the layout does not estimate missing measurements.
- **Reports freshness:** changing the period or refreshing invalidates the
  displayed result and CSV export until matching data finishes loading.

Schema remains **25**, unchanged from v0.1.6. No helper installation, service
connection, firmware check, or router re-adoption is required by this refinement.
See the [visual tour](../getting-started/visual-tour.md) for the current navigation.

## Capabilities introduced in v0.1.6

These additions remain available in v0.2.0. They do not imply hardware validation
beyond the evidence stated in their guides.

| Capability | What is available | Boundary |
|---|---|---|
| [Reports](../guide/reports.md) | Equal-length period comparisons, sample-weighted averages, explicit coverage, CSV export | Stored WAN evidence only; not billed byte totals, whole-network DPI, or an ISP uptime guarantee |
| [Alerts](../guide/alerts.md) | Owner-configured device-offline, WAN latency/loss, memory use, CPU use, high temperature, frequent roaming, client-offline, speed-below-plan, WireGuard stale-handshake, port-flapping, degraded-port and ghost-device rules, each with a category (device, internet, Wi-Fi, client, port, system) and an urgency (critical, warning, info); persistent incidents coloured and ordered by urgency; generic webhook, ntfy, Telegram and browser Web Push delivery, each with its own queue | Missing/stale evidence stays unknown; urgency never changes holds or cooldowns; push messages pass through the browser maker's push service; no router remediation |
| [Firmware](../guide/firmware.md) | Stored identity inventory and explicit official same-branch catalogue checks | No image download, staging, flashing, scheduled update, or recovery guarantee |
| Optional router helper | Manually built/installed, narrow on-demand rpcd helper source | Ordinary adoption remains agent-free; no automatic install, daemon, listener, arbitrary-command channel, or firmware-write method |
| [Integrations](../guide/integrations.md) | Explicit AdGuard Home aggregate checks, and an opt-in Owner schedule storing AdGuard Home's hourly query and blocked counts for 90 days; WireGuard peers read automatically every five minutes through the adoption ACL, plus a separate helper-backed explicit check; unreleased after v0.2.0, read-only SNMP v2c devices the Owner adds (status, ports, negotiated speed, traffic, errors, PoE state), every 60 seconds; MQTT publishing of router state and alert transitions to the owner's broker, off by default | No DNS changes, tunnel creation, key export, query-log ingestion, domain or per-client DNS history, SNMP writes, SNMPv3, traps or discovery. SNMP read on one RouterOS router and one PoE switch only. AdGuard Home history verified against a fake server built from the official API description only, not a real AdGuard Home. MQTT publishes only, never subscribes, and never sends client identities; Home Assistant discovery is opt-in and off by default. Verified against an in-process MQTT 3.1.1 fake only, not a real broker |
| [Editable topology](../guide/clients-topology.md#arrange-the-map) | Illustrated nodes, drag/keyboard arrangement, reset; one arrangement per site shared by every account and browser, saved on the controller; [operator pins](../guide/clients-topology.md#pin-where-a-node-connects) stating where a device or client connects | Arranging is cosmetic. No connection is invented from evidence: every observed link comes from what routers report. A pin is the one connection the controller does not observe, and it reads as one everywhere: drawn and labelled "Pinned by operator", never counted or drawn as measured, audited with who set or removed it, shown on the current map only, contradicted plainly when routers report otherwise, and never sent to a router. No VM nesting |
| [Inventory presentation](../guide/devices.md#find-your-way-around-the-inventory) | Devices table, search/status filters; clearer paginated client summaries | Device illustrations do not infer manufacturers; client kinds are drawn only beside an inferred type labelled as a guess (see [Clients and observability](#clients-and-observability)); page-scoped counts remain labeled |
| [Mobile and installed app](../operations/mobile-app.md) | Responsive navigation, browser theme preference, installable metadata | Secure-context/browser requirements apply; no service-worker API cache, offline controller operation, or native app parity |
| [Isolated demo](../guide/demo.md) | Separate populated synthetic read-only build | No controller calls, sockets, real credentials, router changes, or public deployment implied |
| Schema 25 | Schema 23 → 24 alert state → 25 encrypted integration settings | Requires the matching pre-upgrade schema-23 recovery unit to return to v0.1.5 |

Firmware execution, full localization, and
virtual-machine nesting remain unfinished or unavailable.
SNMP devices are not on the map, in statistics or in alerts.
Neither a polished workspace nor a passing synthetic demo is proof of complete
product parity or a successful physical-network operation.

## Deployment and controller

| Capability | Branch status | Important boundary |
|---|---|---|
| Standalone Linux/macOS controller | **Shipped** | amd64 and arm64 release archives |
| Linux container/Compose deployment | **Shipped** | amd64/arm64, non-root scratch image, read-only root filesystem, loopback publish by default; `OONFEE_HTTP_BIND` may deliberately select one management address |
| Embedded web UI | **Shipped** | One process; no separate web server |
| Local SQLite storage | **Shipped** | WAL mode; database and keyring must be backed up together |
| Schema-44 upgrade | **Shipped** | Supported older versions migrate directly to schema 44 after the controller copies the database and keyring aside. v0.1.8 refuses the result; returning requires the matching pre-upgrade backup, keyring, runtime passphrase and v0.1.8 binary/image |
| Historical schema-25 upgrade | **Shipped in v0.1.8** | v0.1.8 retains schema 25 from v0.1.6 and v0.1.7. Upgrading schema 23 applies the existing durable alert state/outbox and encrypted AdGuard migrations. Earlier supported databases run prior management-mode, policy-set, and source-relative provenance migrations first. No external integration or router helper is enabled automatically. v0.1.5 cannot open schema 25; rollback requires its matching pre-upgrade database, keyring, runtime passphrase, and binary/image |
| Responsive light and dark controller UI | **Shipped** | Desktop/mobile browser coverage in both themes, a focus-managed mobile navigation drawer, and a separate Accounts workspace; the UI defaults to dark and persists the theme in the current browser |
| Native controller TLS | **Unavailable** | Use a trusted reverse proxy or trusted isolated management LAN |
| Cloud account or relay | **Unavailable** | Self-hosted only |
| Multi-site/NAT traversal | **Unavailable by design** | Use an existing routed management network or VPN |
| Controller running on a router | **Unsupported** | Not built, packaged, tested, or budgeted for OpenWrt-hosted operation |

## Discovery, inspection, and adoption

| Capability | Branch status | Important boundary |
|---|---|---|
| Add router by management address | **Shipped, hardware-verified** | Works without layer-2 discovery |
| On-demand discovery | **Shipped** | Bounded IPv4 TCP scan of eligible directly attached networks, fingerprinted by unauthenticated `/ubus` object listing; it implements neither ARP-table discovery nor mDNS, and a bridged container normally sees only its container networks |
| Read-only pre-adoption inspection | **Shipped, hardware-verified** | Authenticates to the router but creates no router/controller inventory state |
| Sanitized compatibility-report export | **Shipped** | Server-built format v1 allowlist from Inspect; bounded to 64 KiB and omitted if strict sanitization cannot prove it safe. Board-declared LAN/WAN labels remain; deployment identity, addresses, secrets, network configuration, clients, live telemetry, timestamps, extra router calls, persistence, and upload do not |
| Explicit Gateway/AP/Switch function selection | **Shipped, hardware-verified** | A device may have multiple functions; function choice controls rendered intent |
| Managed and Monitor only modes | **Shipped, source-tested only** | One managed Gateway may receive desired configuration; multiple reachable monitor-only routers may contribute polling, inventory, events, telemetry, and topology across routed subnets. A supported, separately acknowledged RF scan remains available as a transient active observation, not persistent configuration authority |
| Monitor-only mutation fence | **Shipped, source-tested only** | Preview, Apply, desired/site configuration, optional LLDP installation/configuration/removal, wireless-neighbor mutation, and other package/config/remove operations exclude monitor-only devices. Existing LLDP observation remains available. Separately acknowledged adoption/refresh installs the scoped login with the distinct observation-read-only `oonfeewrt-monitor` ACL; explicit ACL maintenance and un-adoption remain available |
| Scoped controller login and ACL | **Shipped, hardware-verified** | Separate default-off consent; one login and one ACL file, no package/executable |
| Capability probe and re-probe | **Shipped, hardware-verified** | Stores measured support/gaps; firmware changes do not have to leave stale capability truth forever |
| SSH-free steady-state management | **Shipped** | Polling and Apply use ubus; SSH remains bounded bootstrap/cleanup/optional-capability transport |
| Automatic package install during adoption | **Unavailable by design** | Optional capabilities use separate plan/consent |

## Fleet visibility and telemetry

| Capability | Branch status | Important boundary |
|---|---|---|
| Device inventory, health, model, firmware, uptime | **Shipped, hardware-verified** | Freshness and source gaps remain visible |
| Interface throughput and durable metric history | **Shipped, hardware-verified** | Five-minute rollups for 14 days; hourly for 396 days |
| Statistics workspace | **Shipped** | Read-only 6h/24h/7d/30d views of stored WAN, device, exact-interface, and available stable-radio rollups. It shows observed/expected bucket coverage and breaks lines across gaps; it does not focus devices, infer missing series, total traffic, or provide DPI/application history |
| Management-overhead readout | **Shipped, hardware-verified** | Reports poll interval, request rate/bytes, failures, installed-capability packages, and only measured attributable CPU estimates |
| Per-device poll interval override | **Shipped** | UI offers 60 seconds to 15 minutes. `0` clears the override, and values below the controller default do not increase the effective poll rate |
| OpenWrt log ingestion | **Shipped, hardware-verified** | Once per minute, bounded retention and explicit continuity gaps |
| Repeated IPv6 warning compaction | **Shipped since v0.1.1** | Exact odhcpd no-default-route repeats become one counted condition per router-log evidence epoch; this bounds controller rows but does not alter the router's log |
| Current IPv6 warning condition status | **Shipped in v0.1.4** | Current state and retained occurrence count are independent of event filters and page; the UI names affected routers and links to the primary-network IPv6 editor, while verified quiet coverage clears only the banner, not history |
| Router event-time status | **Shipped, source-tested only** | UTC comes from `luci.getUnixtime` with `luci.getLocaltime` fallback; the UI warns at five minutes of offset, does not set router clocks, and older adoptions need a separately reviewed access-payload refresh for this read only |
| Live UI updates | **Shipped** | Bounded WebSocket `device.stats`; durable history remains SQLite-backed |
| Application/DPI identification and flow history | **Unavailable** | v0.2.0 ships a feasibility and pilot-gate document only; it installs neither `nlbwmon` nor `netifyd`, and makes no application-identity claim |

## Dashboard and WAN evidence

| Capability | Branch status | Important boundary |
|---|---|---|
| Fleet status and warning/error summary | **Shipped** | Partial data is disclosed rather than flattened |
| Effective main-table IPv4 WAN selection | **Shipped, source-tested only** | Selects one usable lowest-metric installed route and maps its kernel device to exactly one active netifd default-route interface; the issue supplied real route evidence, but the v0.1.3 fix is proved by regression fixtures rather than a new published physical-controller run |
| WAN reachability charts/table | **Shipped, hardware-verified** | Gateway sends three ICMP probes to fixed `1.1.1.1` at most once per minute; this is not full ISP uptime, HTTP, or DNS validation |
| Dashboard WAN throughput | **Shipped** | Uses the proved kernel route interface only when the exact RX/TX series key exists; otherwise it stays unavailable instead of guessing `wan`, an Ethernet interface, or the first series |
| Statistics WAN history | **Shipped** | Reuses the Dashboard's exact current Gateway/route-series proof for traffic and keeps ICMP latency, loss, and reachability scoped to the fixed target. Missing buckets are visible; this is not ISP uptime or multi-WAN/failover history |
| Device Detail interface chart | **Shipped** | Uses the current proved route-device candidate directly and can remain empty until that series has samples; explicit `null` from a v0.1.3 server prevents guessing, while omission from an older server retains the rolling-version fallback |
| Controller-host speed test | **Shipped** | Cloudflare endpoint by default, or the Owner's own LibreSpeed server (audited Owner setting); about 15 MiB, one active job, 30-second hard bound, run only when someone acknowledges it; the newest 500 terminal results are retained, each with its provider and endpoint, read against the contracted plan in force when it ran and labelled "Measured from the controller host". Results of different providers or servers are never combined or charted as one series. LibreSpeed verified against a local fake of its documented backend only, not a real server; public LibreSpeed servers, Ookla and M-Lab NDT7 are not offered |
| Gateway-run speed test | **Unavailable in v0.2.0** | Would need a separately approved router capability |
| Loaded latency and loaded jitter | **Unavailable** | The controller-host method reports idle latency/jitter only |

The WAN proof is a composite of the installed kernel route table and netifd's
logical-interface dump collected in one slow topology cycle. It supports the
ordinary case of one DHCP, static, or PPPoE uplink. Distinct equal-metric
defaults, ECMP/multipath, an unmappable kernel device, malformed or missing
evidence, policy-routing-table selection, `mwan3`, manual WAN selection,
per-uplink health, and bond-member monitoring are not selected or inferred.
The baseline 15-minute collection cadence is not rapid failover detection.

## Topology

| Capability | Branch status | Important boundary |
|---|---|---|
| Internet → gateway → infrastructure → client graph | **Shipped, hardware-verified baseline; v0.1.3 route fix source-tested** | Internet edge uses the proved kernel default-route interface; the remaining graph is inferred from FDB/neighbor, association, and optional LLDP evidence |
| Current measured/inferred source labels | **Shipped** | Ambiguous links stay ambiguous; expired evidence can leave an online device unplaced |
| Topology history | **Shipped** | Closed intervals retained for 31 days; same-geometry partial-source observations retain prior semantics instead of creating needless interval splits, and closed-history lookup is indexed |
| Transitive managed-device projection | **Shipped, source-tested only** | Fresh multi-hop FDB/LLDP evidence avoids duplicate direct-parent edges in the live graph; raw history remains intact and stale, failed, or ambiguous evidence becomes visible again |
| Baseline topology without extra package | **Shipped** | A clean physical FDB-only path is inferred rather than automatically ambiguous; missing BusyBox VLAN identity is unavailable metadata, surfaced as an Unknown VLAN count rather than a repeated link warning |
| LLDP adjacency enrichment | **Shipped optional workflow, hardware-verified** | Exact official-feed package/config/service plan, separate consent, durable rollback ledger |
| Continuous physical truth without LLDP | **Unavailable** | Dynamic FDB evidence can age out |

## Clients and observability

| Capability | Branch status | Important boundary |
|---|---|---|
| Client inventory, address/name/vendor hints, association and connection source | **Shipped, hardware-verified** | Depends on host hints, DHCP/neighbor and wireless sources available on each router |
| Current wireless signal/rates/retries | **Capability-dependent, hardware-verified** | Driver/hostapd source gaps are disclosed |
| Client observability timeline | **Shipped, hardware-verified** | Joins bounded exact events, topology intervals, AP/radio/path evidence, and rollups at one cursor |
| Wi-Fi experience score | **Shipped, capability-dependent** | Requires RSSI, retry delta, and TX-failure delta in one sample; missing inputs do not get reweighted |
| Private-MAC indication | **Shipped** | Warning from the locally administered MAC bit, not identity proof |
| [Inferred client type](../guide/clients-topology.md#read-the-inferred-type) | **Shipped, source-tested only** | A guess labelled **Inferred type**, shown with its evidence: a hostname rule or the vendor of the MAC prefix. Not checked against a real client list |
| Durable per-client application usage | **Unavailable** | Requires optional accounting/DPI not shipped as a v0.2.0 controller capability; see the gated [flow-visibility feasibility review](./flows-feasibility.md) |

The controller now infers a client's type, which earlier releases did not.
It reads two things it already holds: the name the client reported and the
first three bytes of its MAC. A name is matched against a fixed list of
hostname rules ("iPhone", "Galaxy-S23", "BRW…" printer defaults and the like).
The MAC prefix is looked up in a small curated table of 64 IEEE registrants
chosen because what they register is mostly one kind of device, some of them
component suppliers (Intel, Espressif) whose chips sit in other products,
generated from the IEEE MA-L public listing
(`third_party/ieee-oui/PROVENANCE`). Every guess says which of the two it came
from. What it does not do:

- It does not treat a guess as identity. Policy, scope, blocking and the
  dashboard's client counts ignore it, and the wording is always "Likely
  phone, by name", never "Phone".
- It does not look up the vendor of a locally administered MAC, which is what
  a randomised (private) address is.
  Current iOS and Android versions use one by default on each Wi-Fi network,
  so a phone that sends no recognisable name stays **Unknown**.
- It does not guess when the name and the vendor disagree, or when neither
  says anything. Those clients show **Unknown** with the reason.
- It does not fingerprint DHCP options, open ports, traffic or mDNS, and it
  collects nothing new from routers.
- It does not list vendors that make many kinds of device (Apple, Samsung,
  Google, Amazon and others), so their devices are typed only by name.

## Radios and RF

| Capability | Branch status | Important boundary |
|---|---|---|
| Radio inventory, band, channel, width, power, client count | **Shipped, hardware-verified baseline; shared-PHY identity field-confirmed** | Stable identity is the authoritative UCI `wifi-device` section key, not a runtime PHY/BSS name. Reporter validation on a Tenda BE12 Pro proved distinct shared-PHY targets through re-probe, Preview, no-op Apply, and ownership rows; prior configuration was already corrected, so this is not fresh-write proof |
| Channel-plan view | **Shipped, hardware-verified** | Shows In use, Enabled, Restricted, or Unknown from actual frequency evidence |
| Channel utilization | **Shipped, hardware-verified** | Derived from deltas of driver `busy_time`/`active_time`, never absolute counters |
| Noise/SNR | **Capability-dependent** | Hidden/unavailable when driver evidence is unstable or incorrectly encoded |
| Interference and airtime split | **Capability-dependent** | Requires trustworthy RX/TX airtime; unavailable on the verified mwlwifi reference |
| Manual RF scan | **Shipped; Managed path hardware-verified, Monitor-only authority path source-tested** | Available to either mode when capability evidence is Present; explicit disruption acknowledgement, 45-second timeout, 4,096 BSS-row bound, newest terminal result retained. One Managed C6 5 GHz validation scan found 14 BSS entries and suggested channel 44; that does not constitute a physical Monitor-only scan proof |
| Suggested channels | **Shipped, capability-dependent** | Requires scan no older than 24 hours, fresh radio state, and recent channel plan |
| Continuous spectrum-analyzer waterfall | **Unavailable** | Requires radio/silicon capabilities not exposed as portable OpenWrt evidence |

## Site configuration

| Capability | Branch status | Important boundary |
|---|---|---|
| Site-wide WLANs and AP groups | **Shipped, hardware-verified** | Deterministic fan-out to selected APs; write-only secrets remain redacted after save |
| 2.4/5/6 GHz and WPA2/WPA3/OWE/open WLAN fields | **Shipped, capability-dependent** | Includes PMF and 802.11r/k/v fields; hardware defects and missing support can block or warn |
| Networks, VLANs, addressing, DHCP, and per-network IPv6 intent | **Shipped** | IPv6 supports Router managed, Prefix delegation (`/48`–`/64`), and Disabled. Controller-owned VLANs use owned sections; explicit management-LAN modes are the narrow exception, patching only allowlisted options on exact existing LAN/DHCP and supported conventional `wan`/`wan6` sections. They cannot create, claim, rename, or delete those sections; Preview blocks unsafe targets or static-IPv6 conflicts, and ISP delegation remains externally required |
| Firewall zones and directed forwarding | **Shipped** | Controller-owned firewall4 sections only |
| IPv4 policy records, static routes, and port forwards | **Shipped** | Preview/gates remain authoritative; application-based matching is unavailable without DPI |
| Named exact-MAC policy sets | **Shipped, source-tested only** | CRUD is controller-side desired state; rules reference a stable set ID and resolve concrete canonical members before rendering. Every member needs a stored `local` observation from the currently adopted Managed Gateway. Empty/malformed sets, missing references, mixed source definitions, and Gateway observations marked `upstream` or `unknown` fail closed; referenced sets cannot be deleted |
| Set-aware Object Manager and Master Table | **Shipped, source-tested only** | Object Manager Secure creates a reviewable set-backed IPv4 draft; Master Table resolves affected members. Direct/set MAC drafts require the same local managed-Gateway proof. Schema-23 observations are source-relative, so Monitor-only observations neither satisfy nor contaminate the proof, including after un-adoption. Set membership is not authentication and changing it requires a fresh Preview and Apply to affect a router |
| Client block and fixed-IPv4 desired policy | **Shipped** | Both are MAC-scoped and require a stored `local` observation from the currently adopted Managed Gateway. Active intent blocks Preview while that proof is absent, including after an upgrade or portable restore until the next successful managed-Gateway poll; portable restore deliberately clears nonportable source-controller observations, while existing intent can still be cleared one client at a time. Per-client rate limiting, QoS/SQM, and application/DPI policy backends are unavailable in v0.2.0 |
| Per-device overrides | **Shipped** | Limited to WLAN publication, hidden beacon, isolation, and client limit; SSID/key/security/PMF/roaming settings cannot diverge per AP |
| Preview and multi-device Apply | **Shipped; multi-device run and continuation source-tested only** | Full-fleet preflight, invalid enabled-WLAN password and ambiguous radio-target rejection before writes, full time budget per device, acknowledged partial-fleet continuation, OpenWrt rollback timer, evidence-based results and durable receipts. Final Apply results, including lost apply and confirm answers, were checked on one Extreme WS-AP3915i; several devices in one run and continuation were not |
| Automatic silent reconciliation of every desired edit | **Unavailable by design** | Saving does not Apply; operator review remains required |

## Roaming, mesh, and uplink

The site model and controller include 802.11k neighbour distribution, WLAN
roaming fields, mesh/backhaul records, uplinks, and health surfaces. The
published two-router evidence verifies WLAN fan-out and client reassociation
between the reference APs. Controller-managed 802.11k neighbour distribution is
built and source-tested, not physically proven by that record. The roam also
does not prove that 802.11r Fast Transition was used.

The following release boundaries remain:

- three-or-more-AP fan-out is **unverified**;
- real mesh backhaul is **unverified**;
- wireless uplink is **unverified**; and
- the controller does not claim to replace hardware/driver-specific steering
  behavior with its own router agent.

## Accounts, backup, and diagnostics

| Capability | Branch status | Important boundary |
|---|---|---|
| Owner, Administrator, Operator, Read-only roles | **Shipped** | Server-enforced; see [Permissions](../concepts/permissions.md) |
| Session inventory/revocation and password step-up | **Shipped** | Sessions are in memory and end on restart |
| API tokens for scripts and integrations | **Shipped** | Owner-created, secret shown once, never Owner role, refused on step-up routes; see [Permissions](../concepts/permissions.md#api-tokens) |
| [Assistant access (MCP)](../guide/assistant-access.md) | **Shipped, off by default** | Read-only, five tools, assistant tokens only, every call audited; counts in place of client lists and no MACs or addresses. Checked with a local test client only; no named assistant product verified |
| Redacted diagnostics ZIP | **Shipped** | Stored evidence only; no router calls; Administrator+ |
| Encrypted `.oowrtbak` export | **Shipped** | Separate unrecoverable export passphrase; Owner + recent reauth |
| Staged restore preview | **Shipped** | Disposable validation/migration before replacement |
| Confirmed restore with safety artifact and write suppression | **Shipped** | No automatic router Apply; all sessions revoked |

## Published hardware evidence

The stable-release documentation carries end-to-end physical evidence for
Linksys WRT3200ACM and TP-Link Archer C6 v2 on OpenWrt 25.12.5. The Archer C6
v2 passed the 60-minute
class-C polling/resource budget: 209 poll batches, no failures, and no observed
overlay write. That fresh-start evidence was produced through the pre-stable/RC
workflow and underlies the stable release.

v0.1.3 additionally carries external, reporter-confirmed read-only inspection
evidence for one Cudy M3000 v2/MT7981 Filogic variant. It proves physical-radio
counting and its direct LAN/WAN layout only; it does not prove adoption, Apply,
tagged VLAN management, operational telemetry, resource budgets, or other
Filogic boards.

Issue [#20](https://github.com/aiden0rchad/oonfeeWRT/issues/20) supplied real
DrayTek-management-plus-PPPoE route output used to reproduce the v0.1.3 defect.
The published release proves the resulting selection, ambiguity, composite
failure, and rolling API/UI behavior with automated tests. That is
**source-tested evidence**, not a new end-to-end hardware-validation record.

That evidence is deliberately specific. It does not prove all ath79, mwlwifi,
MT7621, broader Filogic, DSA, swconfig, mesh, or multi-AP combinations. Review the
[fresh-start validation record](../FRESH-START-VALIDATION.md) for exact evidence
and accepted gaps.

The WRT3200ACM evidence also records a severe board/driver boundary: its Marvell
88W8964/mwlwifi setup can wedge under WPA3/SAE or PMF until a physical cold power
cycle. The safely demonstrated configuration was WPA2-only, PMF disabled, FT
disabled, and 802.11k/v enabled after cold boot. Do not generalize a WLAN option
being present in the model into proof that this router can run it safely.

The current controller serves REST/WebSocket routes under `/api/v1`, but v0.2.0
does not publish a stable third-party API compatibility guarantee. Treat that
surface as the controller/UI contract unless a future release documents one.

## Related reference

- [Requirements](./requirements.md)
- [Safety model](../concepts/safety.md)
- [Feature parity and evidence matrix](../PARITY-MATRIX.md)
- [Troubleshooting](./troubleshooting.md)
- [Roadmap](../ROADMAP.md)
