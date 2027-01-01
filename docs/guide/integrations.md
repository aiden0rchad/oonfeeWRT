# Read-only integrations

::: info Find Integrations in v0.2.0
Open **Settings → Integrations**, or bookmark `/settings?section=integrations`
on your controller. The older `/integrations` URL remains an alias for this
tab. The page heading is **Settings**; the selected **Integrations** tab
identifies its content. Opening it reads saved connection metadata without
contacting AdGuard Home or a router.
:::

The Integrations workspace adds focused visibility into an existing
AdGuard Home service and WireGuard interfaces on an adopted OpenWrt router, and
can publish router state and alerts to your own MQTT broker. It does not
install services, create tunnels, change DNS protection, import configuration,
or run arbitrary commands.

::: info Added in v0.1.6
These integrations were introduced in v0.1.6. Checks are explicit snapshots, not
background polling or scheduled monitoring. Missing evidence remains unknown.
The screenshots were captured on 12 September 2026 from the v0.1.7 release-candidate
UI source before tagging. No service was connected for these captures.
:::

<DocScreenshot src="integrations-overview" :width="1600" :height="1000" alt="Integrations overview before connecting AdGuard Home or requesting a WireGuard observation" caption="Earlier layout: Not connected means no AdGuard Home connection is configured; it is not evidence that DNS or a VPN is failing. No external service was connected for this capture." />

## Permissions and effects

| Action | Controller role | Effect |
| --- | --- | --- |
| View connection settings | Any signed-in role | Reads redacted controller-local settings. Passwords are never returned. |
| Save or remove AdGuard Home settings | Owner, with recent reauthentication | Changes only the controller's encrypted connection record and its audit log. Saving a different server origin, or removing the connection, also deletes the stored AdGuard Home history (removal turns history off too); if history is on, its next poll uses the connection now saved. |
| Check AdGuard Home | Admin or Owner | Makes two HTTPS GET requests to the explicitly configured server. |
| View AdGuard Home history | Any signed-in role | Reads the hourly totals already stored in the controller. Does not contact AdGuard Home. |
| Turn AdGuard Home history on or off, or change its interval | Owner; every change needs recent reauthentication | Changes only the controller's schedule record; one audit record for turning it on or off and one for changing the interval. While it is on, the controller makes two HTTPS GET requests to the saved server on that schedule. |
| View SNMP devices | Any signed-in role | Reads the saved list and the last readings held by the controller. Communities are never returned. |
| Add, change or remove an SNMP device | Owner; every change needs recent reauthentication | Changes only the controller's encrypted record and its audit log. While a device is on, the controller sends it SNMP read requests every 60 seconds. |
| Check WireGuard | Admin or Owner | Reads one fixed method from the manually installed helper on the selected router. |
| View, save, remove, turn on or off MQTT publishing | Owner; every change needs recent reauthentication | Changes only the controller's encrypted broker record and its audit log. |
| Test the MQTT connection | Owner | Connects to the saved broker. Sends one message to the test topic only while publishing is on. |
| Turn Home Assistant discovery on or off, or change its prefix | Owner; every change needs recent reauthentication | Changes only the controller's MQTT record and its audit log; one record per change. |

No external service is contacted merely because a connection was saved or a
page was opened. AdGuard Home aggregate history is an optional schedule, off by default.
WireGuard peers are collected automatically every five minutes through the
adoption ACL; the helper check below remains a separate explicit action. AdGuard Home connection changes
are saved and audited in one transaction. Check results identify the endpoint
or device actually checked and include the observation time.

## AdGuard Home

### Connect an existing server

1. Open **Settings → Integrations**, select **Connect AdGuard**, and enter the
   AdGuard Home **HTTPS origin**, for
   example `https://dns.example.net:3000`. Enter only scheme, host, and optional
   port—not `/control`, a reverse-proxy subpath, or a login URL.
2. Enter its API username and password. These belong to the existing AdGuard
   Home service; the controller does not create an AdGuard account.
3. Leave the certificate fingerprint blank for normal certificate-chain and
   hostname validation. If the private service uses a self-signed certificate,
   provide the exact leaf-certificate SHA-256 fingerprint after verifying it
   through a trusted channel.
4. Reauthenticate with your controller password when prompted, and save.
5. Explicitly check the service. Review the endpoint and check time next to the
   results before comparing them with another source.

<DocScreenshot src="integrations-connection" :width="1600" :height="1000" alt="Unsaved AdGuard Home connection form with HTTPS origin, account credentials, and optional certificate fingerprint" caption="Earlier layout: The connection form was opened for illustration and left unsaved. No credentials were stored, no service was contacted, and no DNS configuration was changed." />

For a certificate file obtained through a trusted channel, its fingerprint can
be inspected locally:

```sh
openssl x509 -in server.crt -noout -fingerprint -sha256
```

Enter the hexadecimal fingerprint value, with or without colons. A supplied pin
is an explicit alternative trust decision: the certificate must match exactly
and be within its validity period. There is no “skip certificate checks” option.
Certificate renewal requires reviewing and updating the pin when pinning is used.

The password field is not populated from storage. On an unchanged connection,
leave password replacement off to keep the saved secret. Changing the origin,
username, or certificate pin requires explicitly supplying a password again;
an intentional empty password is allowed for a service configured without one.
This prevents an old credential from silently following a changed destination.

If saved settings cannot be loaded, select **Retry loading settings**. An error
does not mean no connection exists. An Owner can use **Remove saved connection**
and confirm with their controller password even when the encrypted record is
unreadable, then configure it again. Removal deletes only the controller's
connection record and stored credentials; it does not stop or alter AdGuard Home.

### What is shown

**Check AdGuard** calls only:

```text
GET /control/status
GET /control/stats
```

It shows the reported AdGuard Home version, DNS-running state, protection state,
DNS-query count, count blocked by filtering rules, and average processing time
converted from seconds to milliseconds. These fields follow the
[official AdGuard Home API](https://github.com/AdguardTeam/AdGuardHome/blob/master/openapi/openapi.yaml).

Statistics describe the reporting window configured in AdGuard Home, not the
time range selected on oonfeeWRT's Statistics screen. “Blocked by filtering” is
not a sum of every possible protection module. The integration does not display
or store query logs, queried domains, top-client lists, or raw upstream responses.

### Observed, partial, and unavailable

- **Observed:** both requests returned usable expected fields.
- **Partial:** some fields were observed but others were missing or could not
  be read. Available figures remain visible; missing values are not filled with
  zero or copied from an older check.
- **Unavailable:** no usable status or aggregate was observed. Check the address,
  certificate, credentials, service API access, and controller reachability.

A reported `false` protection state means protection was reported disabled; a
missing protection field means it was not observed. Likewise, zero DNS queries
is a valid measured zero only when the service actually returned it.

### History

::: info New in v0.2.0
Scheduled AdGuard Home aggregate history is new in v0.2.0.
:::

History is a separate Owner switch, off by default. Turning it on needs a saved
connection and your controller password, and you choose how often the
controller reads AdGuard Home: every 15 minutes, every hour (the default) or
every 6 hours. Turning it on, turning it off and changing the interval each
leave their own audit record (`integration.adguard.history.enabled`,
`integration.adguard.history.disabled`,
`integration.adguard.history.interval_changed`). A change is made against the
settings as they were when you opened the form: if another Owner changed the
schedule, or saved or removed the connection, since, the change is refused,
nothing is changed or audited, and the panel shows the schedule as it is now.
Saving or removing the connection works the same way, so a form opened before
another Owner's change cannot switch servers back or delete the hours stored
since. Turning history off, or removing the connection, is answered only once a
scheduled poll in progress has stopped: after the answer no request of that poll
is sent, and it stores nothing. This promise covers scheduled polls only: a
**Check AdGuard** already running when the connection is removed can still send
its second request with the old connection. Removing the saved
connection turns history off, with its own audit record, and deletes the stored
hours. Saving a connection to a different server origin also deletes them,
with the last poll's status, and its audit record says how many; new
credentials or a new pin for the same origin keep them. Origins are compared as
the controller spells them: the host in lower case, an IP address in its
canonical form, the port in plain decimal and port 443 left out, so
`https://DNS.example:0443`, `https://dns.example:443` and `https://dns.example`
are the same, as are `https://[fd12:0::1]` and `https://[fd12::1]`. The schedule
itself is kept, so the next poll reads the server now saved, and until it has
the panel says it is waiting for that server's first poll; nothing from the
previous server stays on screen. Turning history on is sent with the revision of
the connection shown above it, and the confirmation names that server, so it is
refused if the connection changed since. History stays visible, and can be
turned off, even when the saved connection cannot be read.

Each poll makes two requests:

```text
GET /control/stats/config
GET /control/stats?recent=<window>
```

The first reads whether AdGuard Home's statistics are on and how long its
statistics window is. The second asks for at most the last 24 hours (or the
whole window when it is shorter). Versions from v0.107.27 to before v0.107.72
have the first request but ignore `recent` and answer for the whole window; the
controller then keeps only the last 24 hours of it. AdGuard Home answers with its own per-hour
series: `time_units` is `hours`, and `dns_queries` and `blocked_filtering`
carry one count per hour, oldest first, the last being the hour in progress
([`Stats` in the official API description](https://github.com/AdguardTeam/AdGuardHome/blob/master/openapi/openapi.yaml)).
The series carries no times of its own, so the controller places it with the
`Date` header of AdGuard Home's answer. If that clock and the controller's
differ by more than 5 minutes, nothing is stored, and the controller never
stores an hour that would not have ended by its own clock plus 5 minutes. The
hour in progress is never stored, because its count is not final. An answer in
the first minute of an hour is not stored either, as AdGuard Home starts the
new hour's count only when its once-a-second flush notices the hour changed;
the controller tries again two minutes later and reads the same hours. If that
flush is held up for more than a minute, one poll's hours can be placed an hour
late, and as first readings they stay so.

Only four numbers are stored for each completed hour: its start, its DNS
queries, its queries blocked by filtering rules, and when the controller read
it. The answer's top-domain, top-client and other lists are never read, and
nothing that names a domain or a client is stored. An hour already stored keeps
its first reading. These are AdGuard Home's own counts for that one hour, not
totals over its statistics window, so they are drawn as they are: never
differenced, and with no counter-reset handling. An hour with no stored figure
is a gap in the chart, never a zero.

Stored hours are kept for 90 days, the longest preset statistics window AdGuard
Home offers; that is at most 2,160 rows. Turning history off keeps them until
they age out.

The History panel shows the schedule, the last poll and, when it failed, why:

- AdGuard Home could not be reached, refused the credentials, or did not answer
  with its statistics.
- It answered, but not with the documented shape.
- Its statistics are turned off.
- It answered with per-day figures. Versions before v0.107.72 do this when
  their statistics window is longer than seven days, because they ignore the
  `recent` parameter. Days are not stored: update AdGuard Home, or set its
  window to seven days or less.
- Its answer did not say what time it was.
- Its clock and the controller's differ by more than 5 minutes.
- Its statistics window is one hour, which holds only the hour in progress, so
  there is no completed hour to store. Set it to 24 hours or more.

A failed poll keeps the hours already stored. Versions before v0.107.27 have no
`/control/stats/config` and answer it with 404; only then does the controller
ask for the whole window, which is per hour one day or seven days, and stores
its completed hours. A series of any other length, an empty one included, is
not the documented shape. A refused
credential, a server error or an answer that is not the documented shape is a
failed poll, never taken as an old version.

Restoring a controller backup, or running `oonfeewrtd -revoke-all-api-tokens`
on a filesystem copy, turns history off and keeps the stored hours and the
interval: a copy of the controller does not inherit the permission to poll
AdGuard Home with the saved credentials. A restore is refused, before history
is turned off in the restored copy, when the backup's stored hours or a schedule
left on do not belong to its saved connection, or when a stored hour is not what
a poll writes (four whole numbers, for an hour that had ended when it was read
and by the time of the restore). History has been tested only against
a fake AdGuard Home built from the official API description; a real AdGuard Home
has not been tested.

### Connection safety

Credentials and the complete connection configuration are encrypted in the
controller database using its keyring. API responses expose only the normalized
origin, username, fingerprint, and a password-present flag. Backups therefore
remain sensitive; keep controller backup files and their passphrases protected.

Explicitly configured private IPv4 and IPv6 ULA services are supported. Plain
HTTP, embedded URL credentials, query strings, fragments, paths, loopback,
link-local, multicast, common cloud-metadata addresses, shared-address space, and
selected IPv6 translation/tunneling ranges are rejected. All DNS answers must
pass address checks before the client dials a validated address. Requests do not
use environment proxies or follow redirects, and response sizes and deadlines
are bounded. A redirected authentication page is a failed check, not a service
status result.

The integration uses AdGuard Home's documented
[Basic authentication mechanism](https://github.com/AdguardTeam/AdGuardHome/blob/master/openapi/README.md).
Although oonfeeWRT makes only read requests, a service credential may have broader
rights within AdGuard Home itself. Restrict access to that credential accordingly.

## WireGuard

### Automatic peers collection

::: info New in v0.2.0
Automatic five-minute WireGuard peer collection is new in v0.2.0.
The separate optional helper check below already existed.
:::

Every adopted device, including monitor-only devices, is asked for WireGuard
peers every five minutes inside the normal poll. The adoption ACL grants six
distinct `wg show` commands (seven executions, including an interfaces recheck).
They read public keys, endpoints, allowed IPs, handshakes and counters, never
private or preshared keys. There is no opt-out. Older adoptions need an
acknowledged access refresh for these grants. Every role can read the device's
WireGuard tab and tunnel evidence. See [device peers](./devices.md#read-a-device-s-wireguard-peers).

To stop these reads, pause device polling (all collection stops), or remove
the six exec grants from the router ACL (WireGuard becomes unavailable and
retries every five minutes). An access refresh reinstalls them. See
[permissions](../concepts/permissions.md).

### Enable the separate optional helper check

1. Review the [optional router helper](/guide/firmware#optional-read-only-router-helper)
   and build/install its current source package manually on the intended router.
2. Confirm the router already has WireGuard tools if WireGuard visibility is
   wanted. The helper does not install or configure them for you.
3. Explicitly grant only `oonfeewrt-agent-read` to the controller's rpcd login.
   This helper permission is separate from the automatic collection grants.
4. In **Settings → Integrations**, select the adopted router and request a
   WireGuard check.

The controller opens its existing authenticated router channel and reads the
helper's fixed `wireguard` method. Reads are coordinated with per-device
operations; baseline polling is suspended briefly during the check. No tunnel is
started, stopped, modified, or actively probed.

### Understand peer evidence

The helper selects only interface names, latest-handshake timestamps, and
transfer counters using fixed `wg show` arguments. It does **not** read a full
configuration or `dump` and then try to redact keys. Only public peer keys are
included as identities.

For each observed interface and peer:

- **Public key** identifies the peer; it is not a private or preshared key.
- **Last handshake** is the timestamp reported by WireGuard. A zero timestamp
  is displayed as never observed, not as January 1970.
- **Received / transmitted bytes** are cumulative runtime counters. They are
  not per-second throughput and can reset when a peer or interface is recreated.
- **Unknown** means a corresponding field was not returned. Separate command
  reads can capture a peer being added or removed between observations.

An old handshake does not prove the tunnel is broken: WireGuard is deliberately
quiet when idle. The integration does not label peer connectivity from a guessed
handshake-age threshold. See the
[official WireGuard quick start](https://www.wireguard.com/quickstart/).

### No interfaces versus no evidence

A successful, empty runtime observation means no WireGuard interfaces were
reported during that check. A missing helper, insufficient ACL, missing `wg`
tool, failed router request, changed interface set, oversized response, or invalid
data is **unavailable evidence**, not zero peers or “VPN offline.”

Read responses are capped at 64 interfaces and 1,024 peers. Unsupported or
ambiguous output is rejected instead of being turned into a plausible graph.

## SNMP devices

::: info Unreleased after v0.2.0
SNMP devices are not in v0.2.0. They need a database migration; see the
[unreleased notes](../releases/unreleased.md).
:::

The controller can read switches and routers that do not run OpenWrt over
**SNMP v2c**, with read requests only (`GET`, `GETNEXT` and `GETBULK`). It has
no code that sends an SNMP `SET`, so it cannot change them. These devices are
**monitored, not adopted**: they are listed only here, not under **Devices**, and
each is marked **Monitored over SNMP, not adopted**. None is read until the
Owner adds it.

### Add a device

1. On the device, turn SNMP v2c on with a **read-only community** that is not
   `public` and is not used as a password anywhere. Where it can, limit SNMP to
   the controller's address.
2. Open **Settings → Integrations → SNMP devices**, select **Add SNMP
   device**, and enter a name, the address, the UDP port (normally 161) and the
   community.
3. Confirm your controller password. The first reading takes a few seconds;
   traffic rates appear after the second, a minute later.

SNMP v2c sends the community **unencrypted**. Use it only on a network you
trust. The controller encrypts the saved community and never shows it again,
and asks for it anew when you change the address or port.

### What is shown

| Figure | Source | Notes |
| --- | --- | --- |
| Description, name, uptime | SNMPv2-MIB | |
| Port name, state, errors | IF-MIB | Error counts run since the device started counting. |
| Speed | IF-MIB `ifSpeed`, and `ifHighSpeed` above 4.29 Gbps | Only while a port is up. Some switches report a port's highest speed in `ifHighSpeed` whatever it negotiated, so where the two disagree the bit-exact `ifSpeed` is used and a note says so. |
| Duplex | EtherLike-MIB | |
| Traffic in and out | IF-MIB 64-bit counters | The average between the last two readings. None is shown across a restart or a counter reset. |
| Processor, memory | HOST-RESOURCES-MIB | Many switches do not have it. |
| PoE state and power | RFC 3621 | The standard has no per-port power. Port states are shown only when the PoE port numbers match the interfaces, which a stack's do not. A device that contradicts itself (PoE both on and disabled, or more power used than it has) gets **Unknown** and a note. The Axis T8516 does this in a known way and is read correctly. |

The reader was run against two devices: a MikroTik RB3011 (RouterOS 6) and an
Axis T8516 PoE switch. Their recorded answers are replayed by the tests. Other
devices are read through the same standard MIBs and are untested.

A dash means the device did not give the figure, never zero. When a device
stops answering, the last reading stays with its time and is marked old. A
wrong address, a wrong community and a device that refuses the controller all
look the same: SNMP v2c does not answer any of them.

At most 16 devices and 512 interfaces per device are read. Readings are held
in memory and are not stored, so they start again when the controller
restarts. A portable restore, or `oonfeewrtd -revoke-all-api-tokens` on a
filesystem copy, keeps the devices and turns them off.

## MQTT publishing

::: info New in v0.2.0
MQTT publishing and the Home Assistant discovery option below are new
in v0.2.0.
:::

Off by default. No state or alert is published to any broker until the Owner
saves a broker and turns publishing on. The one exception is **Test
connection**, which the Owner presses: while publishing is off it logs in with
the saved username and password and sends no message. Publishing never
subscribes: nothing a broker sends reaches the controller or a router, and
publishing makes no router call.

### What the broker receives

The form shows this list word for word:

- Each adopted router by number, never by name: its role, functions, status
  (online, offline, paused or unknown), OpenWrt release number (such as
  `24.10.0`, nothing else the router reports), last-seen time, management mode
  and the number of wireless clients on it. A firmware description that is not
  an OpenWrt release is sent as `null`.
- The internet connection as the dashboard shows it: the gateway router's
  number, whether the gateway's probe gets an answer, latency, loss, download
  and upload rates, and when each was measured. No address is sent, not even
  the probe target's.
- Each alert as it opens and resolves, by number: the incident, the rule, the
  router it concerns, its condition, category and urgency, when it started and
  resolved, the measured value, and when the controller queued it (which can
  be earlier than when it reaches the broker). Rule names are not sent,
  because the owner often names a rule after a client. A client alert says
  only `client`, never which client, and names no router.
- To connect, the broker gets the controller's client identifier, the saved
  username and password, and an `offline` message it keeps for the status
  topic. **Test connection** logs in with the same username and password under
  a second identifier and no `offline` message. While publishing is off it
  sends no message and disconnects; while it is on it sends one message to the
  test topic saying when it was sent.
- No client MAC address, client name or client address is ever sent, and no
  router name, MAC address or IP address.

There is no setting to publish client identities. Anyone the broker allows to
subscribe to these topics can read every message described above; the username
and password go to the broker only, to log in. Turning publishing on sends
every router's current state at once, including when each was last seen; no
alert from before is sent.

### Topics

With the default prefix `oonfeewrt`:

| Topic | Retained | Payload |
| --- | --- | --- |
| `oonfeewrt/status` | Yes | `online`, or `offline`, which the broker publishes as the controller's last will whenever the connection ends: on shutdown, on turning publishing off, on a settings change, or when the controller disappears |
| `oonfeewrt/devices/<id>/state` | Yes | One router's state as JSON. Once the router is removed, an empty retained message clears it on the next sweep of a connected session, including a router removed while the broker was unreachable or the controller was stopped. The controller keeps the router on its list, and clears it again on the next connection, until the broker has answered a ping sent after the clear; QoS 0 gives no stronger receipt, so there is no delivery deadline |
| `oonfeewrt/wan/state` | Yes | The internet state as JSON, sent when it changes, checked each minute. `download_bps` and `upload_bps` are bytes per second (B/s), despite their key names |
| `oonfeewrt/alerts` | No | One alert opening or resolving, as JSON |
| `oonfeewrt/test` | No | Sent only by **Test connection** while publishing is on |

Every message is sent at most once (QoS 0): the broker confirms nothing. If the
broker sends the controller any message, the controller closes that connection
without reading it and connects again.

Changing the broker host, port or topic prefix starts a new list of retained
topics, and so does removing the broker. What the old broker or prefix holds
(its `status`, `wan/state` and `devices/<id>/state` topics) stays there until
you clear it on that broker, for example by publishing an empty retained
message to each topic with your broker's own tools.

Each controller needs its own client identifier and topic prefix on a broker:
two clients with one identifier keep displacing each other. A controller
restored from a backup gets a new client identifier; give it its own topic
prefix too. A filesystem copy keeps the original's identifier, so before
turning publishing on in a copy that runs alongside the original, run
`oonfeewrtd -revoke-all-api-tokens` on the copy (below), then remove the
broker there and save it again (which makes a new identifier) with a
different topic prefix.

Do not use `homeassistant` as the topic prefix when Home Assistant uses the
same broker: the controller's `status` topic would then be
`homeassistant/status`, which Home Assistant uses for its own online and
offline messages, and a disconnected controller could look available. The
form warns when the prefix makes that collision.

### Connection and credentials

Enter a host name or IP address and port, with TLS on or off, an optional
username and password, and an optional SHA-256 certificate pin. The broker
password and the whole broker configuration are encrypted in the controller
database with its keyring, the same way the AdGuard Home connection is. A saved
password is never returned, and is never reused for a different host, port,
TLS setting, certificate pin or username: changing any of those requires
entering the password again, or an intentionally empty one. Loopback,
link-local, cloud-metadata, shared-address and multicast addresses are refused.

Saving, removing, turning on and turning off each leave one audit record; a
request that changes nothing leaves none. The broker password is never written
to the audit log. A save, turning publishing on, or **Test connection** from a
form opened before another change (for example, a different broker saved in
another tab) is refused before the broker is contacted, and nothing changes.
Turning publishing off is never refused this way.

Every change cuts the connection made under the old settings before the change
is answered, including a running **Test connection**, and drops what was
waiting to be sent: nothing reaches a broker under settings the Owner has
replaced or turned off.

Restoring a controller backup, or running `oonfeewrtd -revoke-all-api-tokens`
on a filesystem copy, turns publishing and Home Assistant discovery off and
forgets the controller's discovery identifier and its list of what it
announced; the broker settings stay, sealed, until the Owner turns publishing
on again. Turning discovery on in the copy makes a new identifier, so the copy
never announces, or clears, the original's devices.

### When the broker is slow or down

Router state follows each poll: a poll marks the router as changed and the
publisher reads and sends its state on its own goroutine, so polling never
waits on the broker. A sweep each minute also catches renames, removals,
routers that stopped answering and the internet state. A router polled many
times while the broker is away is sent once, with its newest state. The
five-minute rollups are not used as the feed: they would delay a router going
offline by up to five minutes.

Alerts wait in a queue of at most 256. When it is full the oldest is dropped
and counted, and an alert older than 30 minutes is dropped rather than sent
late. Reconnects back off from 1 second, doubling, to at most 2 minutes; a
broker that refuses the account is retried every 2 minutes. The form shows the
current state, the last error, the dropped count, and the messages sent and
the last publish time since the last change of the settings or of on and off.

Verified only against an in-process fake broker that speaks MQTT 3.1.1. Real
brokers such as Mosquitto, and reconnect behaviour against them, have not been
tested.

### Home Assistant discovery

Discovery is its own switch, off by default even while publishing is on. While
it is off no discovery message is announced; the only thing ever sent under the
discovery prefix then is the empty retained message that clears one announced
earlier. Turned on, with publishing on, the controller sends one retained
[device discovery message](https://www.home-assistant.io/integrations/mqtt/#discovery-messages)
for itself and one for each adopted router, on every connection and when a
router is adopted. Home Assistant can add those devices when its MQTT
discovery is enabled and listening on this prefix. Discovery only describes
topics publishing already sends; it adds no other data:

| Device | Discovery topic (default prefix `homeassistant`) | Entities, read from |
| --- | --- | --- |
| oonfeeWRT controller | `homeassistant/device/oonfeewrt_<node>_controller/config` | Internet (connectivity), internet latency, packet loss, download and upload, from `wan/state`; alerts as `firing` and `resolved` events, from `alerts` |
| oonfeeWRT router `<id>` | `homeassistant/device/oonfeewrt_<node>_router_<id>_<token>/config` | Status (connectivity), wireless clients and firmware, from `devices/<id>/state` |

`<node>` is a random identifier made for this controller the first time
discovery is turned on. `<token>` is 16 random hexadecimal characters made
when the router is adopted and kept while it stays adopted. Device and entity
identifiers are built from these, never from a name, so renaming a router
changes nothing in Home Assistant, and the router's name is never sent. A
router removed and replaced gets new entities even when it is given the
removed router's number: the old router's discovery message is cleared, the
new router's own state is sent, and only then is it announced. Every entity
is unavailable while the status topic
says `offline`. An internet measurement that is no longer fresh, or a router
status other than online or offline, shows as unknown rather than as its last
value. No client MAC address, client name or client address is sent, and no
router name, MAC address or IP address.

The wireless client count is per router, as publishing sends it. No
fleet-wide client count is published or described: summing the routers'
counts would count a roaming client twice.

Un-adopting a router clears its discovery message with an empty retained
message, before its state, and Home Assistant removes the device. Turning
discovery off, or changing the prefix, clears every message under the old
prefix the same way; the controller keeps its list of what it announced until
the broker has answered a ping sent after the clears, and clears again on the
next connection until then. If publishing is off at the time, the clears are
sent when it is next turned on. Removing the broker, or saving a different
one, leaves the old broker's discovery messages for you to clear there.
Changing discovery keeps the queue of alerts waiting to be sent, within its
limits of 256 alerts and 30 minutes: the controller reconnects, announces
itself, and then sends the waiting alerts. While discovery is on, alerts wait
until the controller's own discovery message has been sent on the connection,
so the broker receives the Alerts entity's description before any alert; that
Home Assistant has read it by then is not something the controller can see.

The controller never subscribes, so it cannot see Home Assistant's birth
message; it relies on the documented alternative of retained discovery
messages. Verified only against an in-process fake broker; a real Home
Assistant instance has not been tested.

## Current boundaries

SNMP discovery, SNMPv3, traps, SNMP writes, SNMP devices on the topology map, integration-driven alerts, historical integration
rollups, AdGuard protection controls, WireGuard provisioning, automatic helper
deployment and MQTT commands are not included.
Configure those services in their native administration tools; use this
workspace for explicit, read-only visibility.
