# Read-only integrations

::: info Find Integrations in v0.1.8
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

<DocScreenshot src="integrations-overview" :width="1600" :height="1000" alt="Integrations overview before connecting AdGuard Home or requesting a WireGuard observation" caption="Not connected means no AdGuard Home connection is configured; it is not evidence that DNS or a VPN is failing. No external service was connected for this capture." />

## Permissions and effects

| Action | Controller role | Effect |
| --- | --- | --- |
| View connection settings | Any signed-in role | Reads redacted controller-local settings. Passwords are never returned. |
| Save or remove AdGuard Home settings | Owner, with recent reauthentication | Changes only the controller's encrypted connection record and its audit log. |
| Check AdGuard Home | Admin or Owner | Makes two HTTPS GET requests to the explicitly configured server. |
| Check WireGuard | Admin or Owner | Reads one fixed method from the manually installed helper on the selected router. |
| View, save, remove, turn on or off MQTT publishing | Owner; every change needs recent reauthentication | Changes only the controller's encrypted broker record and its audit log. |
| Test the MQTT connection | Owner | Connects to the saved broker. Sends one message to the test topic only while publishing is on. |
| Turn Home Assistant discovery on or off, or change its prefix | Owner; every change needs recent reauthentication | Changes only the controller's MQTT record and its audit log; one record per change. |

No external service is contacted merely because a connection was saved or a
page was opened. AdGuard Home connection changes are saved and audited in one
transaction. Check results identify the endpoint or device actually checked
and include the observation time.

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

<DocScreenshot src="integrations-connection" :width="1600" :height="1000" alt="Unsaved AdGuard Home connection form with HTTPS origin, account credentials, and optional certificate fingerprint" caption="The connection form was opened for illustration and left unsaved. No credentials were stored, no service was contacted, and no DNS configuration was changed." />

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

The adapter calls only:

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

### Enable the optional read path

1. Review the [optional router helper](/guide/firmware#optional-read-only-router-helper)
   and build/install its current source package manually on the intended router.
2. Confirm the router already has WireGuard tools if WireGuard visibility is
   wanted. The helper does not install or configure them for you.
3. Explicitly grant only `oonfeewrt-agent-read` to the controller's rpcd login.
   Default adoption ACLs are not expanded automatically.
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

## MQTT publishing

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
| `oonfeewrt/wan/state` | Yes | The internet state as JSON, sent when it changes, checked each minute |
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

SNMP switch discovery, integration-driven alerts, historical integration
rollups, AdGuard protection controls, WireGuard provisioning, automatic helper
deployment and MQTT commands are not included.
Configure those services in their native administration tools; use this
workspace for explicit, read-only visibility.
