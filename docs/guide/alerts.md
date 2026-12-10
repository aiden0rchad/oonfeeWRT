---
title: Alerts and notifications
description: Configure sustained offline, WAN latency, WAN loss, memory and speed-below-plan conditions, and opt-in offline alerts for chosen clients, with a category and an urgency, honest evidence states, and optional encrypted delivery to a webhook, ntfy or Telegram.
---

# Alerts and notifications

::: info Added in v0.1.6
Alerts was introduced in v0.1.6. The screenshots were captured on 12 September
2026 from the v0.1.7 release-candidate UI source, before tagging; no rule or external
notification destination was enabled for the captures.
:::

Alerts turn the controller's existing observations into conditions you can
follow over time. They answer questions such as “Has this router remained
offline?” and “Has the gateway's measured loss stayed above my threshold?”

The controller evaluates rules even when no browser tab is open. It stores
condition state, incident history, cooldowns, and pending notifications in its
own database. A missing observation is **unknown**, not a healthy measurement
and not confirmation that an existing incident recovered.

<div class="write-impact"><strong>Router write impact</strong><span>Alert rules are controller-local. Evaluation uses existing inventory and stored telemetry; it does not contact, reconfigure, restart, or install software on a router. Optional webhook, ntfy and Telegram delivery makes outbound HTTPS requests from the controller only after an Owner explicitly configures and enables it.</span></div>

<DocScreenshot src="alerts-overview" :width="1600" :height="1000" alt="Alerts workspace with rule, incident, and notification-delivery sections" caption="Rules, incidents, and optional external delivery are separate. No rule was saved and no notification delivery was configured for this capture." />

## Create a rule

1. Sign in as an **Owner** and open **Insights → Alerts**
   (direct route: `/alerts`).
2. Choose one of the conditions below and, for a device condition, an adopted
   device. **Speed below plan** has no device: it is measured from the
   controller host.
3. Give the rule a short, recognizable name.
4. Set its threshold, sustained duration (not asked for **Speed below plan**,
   which reads the latest completed test), notification cooldown, and urgency.
5. Enable and save the rule. Allow the next one-minute evaluation to run.

<DocScreenshot src="alerts-rule" :width="1600" :height="1000" alt="Unsaved alert rule form with device, condition, sustained-duration, and cooldown controls" caption="Review the target, condition, sustained duration, and cooldown before saving. This form was left unsaved; it did not create a rule or send a notification." />

All signed-in roles can read rules and incidents. Only Owners can create,
change, or remove rules and configure notification delivery. The endpoints
retain the controller's normal session and CSRF protections.

::: info Unreleased after v0.1.8
The conditions added after v0.1.8 are memory use, CPU use, high temperature,
frequent roaming, client offline, speed below plan, stale WireGuard handshakes,
port flapping, degraded port links and ghost devices. Categories and urgency
are also new. Device-offline, WAN latency/loss rules, incidents and webhook
delivery shipped in v0.1.6.
:::

| Condition | Category | Default urgency | Threshold | Required evidence |
|---|---|---|---|---|
| Device offline | Device | Critical | Not applicable | An adopted device that has answered before, has active polling, and has exceeded its effective offline timeout |
| WAN latency | Internet | Warning | Greater than the configured milliseconds | Fresh, consecutive five-minute ICMP latency rollups from the currently observed managed gateway |
| WAN loss | Internet | Warning | Greater than the configured percentage | Fresh, consecutive five-minute ICMP loss rollups from the currently observed managed gateway |
| Memory use | System | Warning | Greater than the configured percentage of the device's memory | Fresh, consecutive, complete five-minute memory-share rollups (`sys_mem_pct`) from the selected device |
| CPU use | System | Warning | Greater than the configured percentage of the device's CPU time (all cores) | Fresh, consecutive, complete five-minute CPU-share rollups (`sys_cpu_pct`, busy over total between two `/proc/stat` readings) from the selected device. A router whose access list does not allow the read, or that has just restarted, stores no reading, so the rule awaits evidence rather than reading 0% |
| High temperature | System | Warning | Greater than the configured whole number of degrees Celsius (1 to 149) | Fresh, consecutive, complete five-minute temperature rollups (`sys_temp_c`, the hottest valid thermal zone of each poll) from the selected device. A device with no thermal zone, an access list that does not allow the read, or a sensor that gives no valid reading stores nothing, so the rule awaits evidence rather than reading 0 °C. While the device's newest poll has no temperature, or its polling is paused, a stored bucket is not used either, so an incident is neither opened nor resolved. What is too hot depends on the chip; check the board maker's figure |
| WireGuard handshake older than threshold | Device | Warning | Not applicable: each peer's stale threshold is set on the peer, on the device's [WireGuard tab](./devices.md#read-a-devices-wireguard-peers); a peer without one is never counted. Sustained time at least 5 minutes | A current polled WireGuard read of the selected device. Every read across the sustained time must find at least one thresholded peer whose latest handshake is older than its threshold, or that has never handshaken (not necessarily the same peer). An unavailable, missing or out-of-date read, or paused polling, awaits evidence. A handshake age is not proof the tunnel is down: an idle peer stops handshaking. While at least one such rule is enabled for the device, a thresholded peer crossing its threshold either way is also written to the event log; with no enabled rule nothing is judged or written |
| Frequent roaming | Wi-Fi | Warning | More than the configured whole number of roams to or from the access point in an hour | The last hour of every Wi-Fi router's log, read without a break and freshly, with no association history removed by retention inside it, from an access point that logs Wi-Fi associations |
| Speed below plan | Internet | Warning | Below the configured whole percentage of the [internet plan](./dashboard.md#set-the-internet-plan) | The latest completed Cloudflare speed test someone ran by hand, which must have finished within the last 24 hours and run under the plan still in force. A test against your own LibreSpeed server measures the path to that server, not the internet connection, and is never used. Nothing runs tests on a schedule |
| Port flapping | Port | Warning | More than N observed link changes in one hour; N is 2–11, so the minimum firing count is 3 | Complete, fresh port observations; changes between reads can be missed. Sustained time at least 5 minutes |
| Degraded port link | Port | Warning | An up link below its expected speed, or more than N errors in an hour; N is 1–1,000,000,000 | Expected speed is the highest negotiated speed stored in the last seven days or the Owner's override; missing speed/counter evidence remains unknown. Sustained time at least 5 minutes |
| Ghost device | Port | Warning | No numeric threshold | DSA only: forwarding-table MACs on a down or Owner-marked expected-empty port, confirmed after a later forwarding-table cycle. Sustained time at least 5 minutes; this is evidence of a stale or unexpected entry, not proof of an attached device |
| Client offline | Client | Warning | Not applicable | Made only from a client's panel (below). No current sighting of the client by any adopted device, while every device that last saw it can still be read and has read again the source that saw it |

Port alert settings are Owner-only on the device's Ports tab: expected speed,
"Nothing should be connected here" (expected empty), and leaving the port out
of ghost rules. The two ghost settings need a DSA switch. Flapping and
degraded-link rules still cover the port. They change controller evidence
expectations, never the switch configuration.

### Category and urgency

Every rule belongs to one **category**, which follows from its condition:
**Device**, **Internet**, **Wi-Fi**, **Client**, **Port**, or **System**. The three
port conditions belong to Port. The
Rules list is grouped by category, and both the Rules list and the open
incidents can be filtered by category and by urgency (the filters are kept in
the page address, for example `/alerts?urgency=critical`).

Every rule also has an **urgency**: **Critical**, **Warning**, or **Info**. A new
rule starts at **Use condition default**, which follows its condition's default
urgency (above) when the condition changes; naming an urgency, even the one the
default happens to be, keeps it through a change of condition. Urgency colours each open incident (critical red, warning amber,
info in the accent colour) and orders them most urgent first, on the Alerts
page, in the Dashboard headline and its attention list, and in the mark on
**Insights** in the sidebar; where the sidebar shows labels (expanded, or the
menu on a phone) the urgency is also printed under **Insights**, or "Urgency
unknown" for incidents the controller counted but could not list. A recovered incident names its urgency in words, without a
coloured dot. Urgency never changes the sustained duration, the cooldown, the
evidence rules, or when an incident opens or recovers.

An incident keeps the category and urgency its rule had when it opened. Rules
saved before categories existed were given their condition's category and
default urgency when the controller upgraded; their open incidents too.

**Speed below plan** is filed under Internet rather than System: it is a
measurement of the internet connection against what you pay for, even though
the test runs from the controller host.

**Frequent roaming** is filed under Wi-Fi rather than Client or Device: its subject is
one access point, its evidence is that access point's hostapd log, and what
changes the count is the radio side (cell overlap, transmit power, 802.11r/k/v)
rather than any one client or the router's health.

### Offline alerts for a chosen client

::: info Unreleased after v0.1.8
Opt-in Client offline rules from client panels are new after v0.1.8.
:::

No client is followed by default. An Owner opts one in from its panel: open it
on **Clients**, and under **Offline alert** read what the rule will do, then
choose **Alert me when it goes offline**. That saves an enabled **Client
offline** rule named after the client, with a 30-minute sustained duration
(**Alert after** in the panel), a one-hour cooldown and Warning urgency; all of
them but the client can be changed afterwards on **Alerts → Rules**, where the
panel's **Change or remove in Alerts** button, which receives focus after the
opt-in, opens the rule. Alerts names the rule's target by the client's current
name, with the MAC it follows in the rule's panel. A Client offline rule is
never created from the Alerts page, and its condition and client cannot be
changed, by the page or the API: it follows that one MAC address. Other roles
see the rule and its state in the client's panel but cannot add one. While the
panel stays open, the alert state follows the controller's minute-by-minute
refresh, never an answer to a request that started earlier, and **Controller
last evaluated** gives the age of the controller's latest rule evaluation
("Awaiting first evaluation" before one), with the Alerts page's warning when
that evaluation is more than three minutes old. When the panel's own read
fails it says so, with **Retry**, above whatever an earlier read showed. An
open incident of a disabled
rule says to re-enable the rule: a disabled rule is not evaluated, so a
sighting alone cannot resolve it.

A client using a **private address** (a randomised, locally administered MAC,
the "private Wi-Fi address" of current phones and laptops) cannot be followed:
the device chooses that address and may replace it per network, per day or on
every join, so a rule would lose the client and then report a departure that
never happened. The panel says so for everyone, and the controller refuses such
a rule. To follow the device, turn off the private address for this network on
it; after it reconnects, open its new entry in **Clients** (the old entry keeps
the refused address) and add the alert there. A group address or an all-zero
address is refused too; open the device's entry that shows its own MAC address
instead.

The evidence is the presence the **Clients** screen already shows as Online
(and otherwise as **No current sighting**, never as offline, since the device
that would see the client may be the one that cannot be read); no router read
is added. The client is **present** while any adopted device
holds a current sighting of it: an access point's Wi-Fi association list, or a
router's IPv4 or IPv6 neighbour table or bridge forwarding table. It is
**offline** when none does and every device that saw it within 15 minutes of
its last sighting has answered since and no longer lists it. An access point
that answers its association list without the client makes it offline at
once, so the sustained duration is the whole silence before an alert.

The client is **unknown**, not offline, while any device that last saw it is
unreachable (in backoff after a failed poll, or not answering its minute log
poll even though its last full poll still looks recent), paused or resumed but
not yet polled again, not being polled, no longer adopted (deleted even
between two evaluations), added again since, has not answered a poll since the
controller started, failed its latest read of the source that saw the client,
or has not read that source since (the association list is read on every
poll, the neighbour and bridge tables every 15 minutes). A time on a device
later than the controller's clock is unknown too. It is also unknown until
some device has seen it since the controller started. Unknown opens nothing
and recovers nothing, so an access point outage never alerts on the clients
behind it, and an open incident stays open until a device that can be read
sees the client again: a sighting the unreachable access point reported before
it stopped answering does not count. The rule's reason names the device in
each case.

A sighting between two evaluations, such as a phone waking for a background
sync and sleeping again, starts the sustained duration again from that
sighting. So does a failed read by a device the decision needs, even one that
fails and recovers between two evaluations: the absence counts again only from
that device's first successful read after the failure.

The 30-minute default is twice the Clients screen's 15-minute online window.
A phone that stays associated while asleep is never offline; one that leaves
Wi-Fi while asleep is offline until it rejoins, so the default lets it rejoin
for its next background sync without alerting. A longer absence still alerts.
Raise the sustained duration for a client whose normal absence is longer. The
default was checked only against seeded data (a 25-minute sleep, a wake between
evaluations, a client that leaves, an access point outage); how long real
phones stay off Wi-Fi while asleep has not been measured for this controller.

Notifications go through the same webhook, ntfy, Telegram and browser-push
channels as every other rule. ntfy and Telegram say "Client offline: Garage
camera", then "Client seen again: Garage camera"; the webhook carries the
incident fields as for any rule. An unnamed client is named by its MAC
address, so for such a client the webhook, ntfy and Telegram receive the MAC.
A browser push never carries one: an address in the name is left out (written
with colons or dashes, in dotted groups of four such as `0011.32aa.bb01`, or as
twelve hex digits), and an unnamed client is "Unnamed client".

The offline timeout follows the device's effective polling interval, including
an intentionally widened interval. Pending adoption, never-observed devices,
and polling temporarily suspended for configuration work do not produce a
fabricated offline reading.

WAN probes measure the gateway's ICMP path to `1.1.1.1`. They do not prove the
availability of every Internet service, DNS resolution, or complete ISP uptime.
A monitor-only router or a device without proved current managed-gateway
placement cannot provide these WAN rule inputs.

**Nothing runs speed tests on a schedule.** The owner declined scheduled tests
and any standing consent, so **Speed below plan** is evaluated only on tests
someone starts with **Run speed test** on the Dashboard, each acknowledged by
hand at the time. It says nothing about the line between tests: after a quiet
day the rule awaits evidence rather than reporting the line as fine.

Its evidence is the **latest completed Cloudflare test**, compared with the
plan that test ran under. A test against your own LibreSpeed server measured
the path to that server, not the internet connection, so it is passed over,
and so is a result recorded under a provider the controller does not know, or
a Cloudflare result recorded against an endpoint other than
`https://speed.cloudflare.com` (for example a hand-edited or restored row). Its value is the lower of the download and upload shares of
that plan, each a whole percentage rounded down: 79.6% is 79%, below an 80%
threshold, and a share of ten times the plan or more is shown as **1,000% or more**. A
rate the plan leaves empty is ignored. A failed or cancelled test, or one still
running, is not a result: it is skipped, never replaces the latest completed
test, and never opens or resolves an incident. The latest completed test is
not evidence when it finished more than 24 hours ago, ran while no plan was
set, or ran under a plan that has since changed (even back to the same rates):
the rule then awaits evidence, shows why, and opens or resolves nothing until
someone runs a new test. A changed plan is never applied to an older result.

Because each test is one measurement, the rule has no sustained duration: the
form shows **Evaluated: latest completed test, read about once a minute**
instead. At each one-minute evaluation the rule reads only the latest
completed test, so if a test below the threshold is followed within the same
minute by a completed test above it, only the later one is judged. An incident
opens at the first evaluation that finds a fresh qualifying result, and a
newer completed test is needed to resolve it. Its reason names that test's whole share
and the threshold, never a condition that lasted. The rule, its incidents,
and the notification say **Measured from the controller host**; the result
reflects the plan only when the controller uses the network's internet
connection. Tests are ordered by when they were started, so two finishing in
the same second still count in order. A firing notice is checked against the
latest completed test immediately before every send: if that test stopped
being evidence (it turned 24 hours old, or the plan changed) the notice is
cancelled rather than sent late, and the incident stays open until a fresh
test confirms recovery. If a newer test confirms the breach before the notice
is delivered, the notice carries that newer result instead, and the open
incident shows the same share. While a rule awaits evidence its panel leaves
out **Since** (the time its earlier state began would read as the time it began
waiting); the incident keeps its own start time. An open incident
whose rule is waiting for evidence names the rule's next step in its panel: a
new test, or, when the plan was cleared, "Set one in Settings → Site, then run
a new speed test". Freshness is counted from the test's measured finish, so a
clock stepped back during a test cannot make it look newer than it is.

### Sustained duration and cooldown are different

- **Sustained duration** is how long recurring evidence must show the condition
  before an incident opens. For device and WAN rules the allowed range is
  60 seconds to 24 hours; a speed-below-plan rule has none (above).
- **Cooldown** limits new firing notifications from a rule after a previous
  firing notification was queued. The allowed range is 60 seconds to seven days.
- A continuing incident is not sent repeatedly every minute. A fresh recovery
  is a separate transition and can produce its own notification.

WAN and memory evidence is recorded in five-minute buckets. A one-minute
sustained setting does not turn those samples into minute-resolution
measurements: another fresh bucket is still required. Reading the same retained
point repeatedly never satisfies a hold. A bucket stays usable until it ended
ten minutes ago, because the next one is stored shortly after its end rather
than exactly at it; an evaluation in that moment keeps a pending hold. A
missing bucket (two buckets more than five minutes apart) or a long evaluation
interruption resets a pending hold rather than inventing continuity.

Maximums: 50 rules; 80 characters in a rule name; latency threshold above zero
and at most 60,000 ms; loss threshold above zero and at most 100%; memory
threshold above zero and below 100% (a share never exceeds 100%, so 100 could
never fire); speed-below-plan threshold a whole percentage from 1% to 100% of
the plan, compared with a whole share (a threshold an earlier version saved as
a fraction is rounded up, so it still warns on every result it warned on before).

**Memory use** reads the device's average memory share over five minutes, as
the controller already stores it; no new router read is added. Only the newest
stored bucket that ended within the last ten minutes is read. It counts when it
is complete, holds at least one sample and a share between 0 and 100%; when it
does not, the rule is unknown rather than answered by an older bucket. An
unknown reading never opens or resolves an incident.

**Frequent roaming** counts the roams to or from the selected access point in the
last hour, from the stored association history; no new router read is added. A
roam is recorded by the access point the client joined, so the count needs the
log of every router that logs Wi-Fi associations, not only the selected one's.
The rule is unknown, and never opens or resolves an incident, while any of
those logs has not been read without a break for that whole hour (it resumes an
hour after a gap), while a newer read of one of them found its log broken or
empty, while the newest read is more than five minutes old, for an hour after a
Wi-Fi router is removed (its last minutes before the removal were never read),
when retention has removed history inside the hour, or when the device has
never logged a Wi-Fi association (a wired router, or hostapd not logging),
since a count of zero there would prove nothing. The hour is counted in the
controller's time, by when each roam was read, so a router clock that is off
cannot hide a roam from it. The threshold is a whole number of roams from 1 to
100,000.

An open incident whose rule has lost its evidence stays open and reads
**Firing, … · awaiting evidence**; its value is the one it opened with, not a
measurement taken now.

## Understand a rule's state

| State | Meaning | What to do |
|---|---|---|
| Disabled | Evaluation is switched off for this rule | Enable it when monitoring is wanted |
| Unknown | Fresh usable evidence is unavailable | Check device reachability, polling state, gateway selection, and telemetry coverage |
| Pending | The condition is observed, but the sustained duration is not yet proved | Allow fresh observations to continue; inspect the source rather than assuming an alarm |
| Firing | A sustained condition opened an incident; for **Speed below plan**, the latest completed test measured below the threshold | Investigate the router or WAN path named in the incident, or run another speed test |
| Clear | The latest usable observation is within the rule threshold | No action is required for that observation |

An incident remains open through unknown coverage. It resolves only after a
newer usable observation proves recovery. The incident list and the current
rule state therefore can differ: an open incident alongside an unknown rule
means “recovery has not been confirmed,” not a contradictory health score.

Disabling a rule stops evaluation and cancels its pending notification attempts,
including retries. It does not falsely mark an active incident resolved.
Re-enabling the rule does not replay those cancelled notifications.
Changing its target, condition, threshold, urgency, or any other setting while that incident is active is blocked;
wait for observed recovery or remove the rule. The lock follows the open
incident, not the rule state: it holds while the rule is unknown, and while the
incident is older than the newest 100 the page lists (each rule in
`GET /api/v1/alerts` names its open incident in `open_incident_id`, null when
it has none). While locked, the form shows the stored settings and **Save rule**
changes only Enabled, through `PUT /api/v1/alerts/rules/{id}/enabled` with
`{"enabled": true|false}`. That request changes nothing else of the rule as
the controller holds it at that moment, so it never writes back settings
another owner saved meanwhile. Removing a rule stops its
evaluation and pending delivery, but retains its historical incident record.

Rule targets also bind to the original device identity internally. Removing a
router and later reusing its numeric inventory ID cannot silently redirect an
old rule to a different device: every save first checks that the rule's
stored device is still the adopted device it was saved for. A rule whose
device has been removed or un-adopted, or whose ID now names another device,
keeps its original identity and can still be disabled or enabled; any other
change, retargeting included, is refused until you delete the rule and create
a new one for an adopted device.

## Enable optional webhook delivery

Local incident monitoring works without an external service. To receive events
elsewhere, configure a receiver that accepts a generic JSON webhook.

1. Open the notification delivery configuration as an Owner.
2. Enter the receiver's **public HTTPS** URL.
3. If required by the receiver, enter its bearer token.
4. Tick **Send automatic alerts to this webhook** and choose **Save webhook
   settings**. Saving does not send a test notification. This switch is the
   webhook's alone; each ntfy or Telegram channel has its own.
5. When a new qualifying condition occurs, inspect delivery status in Alerts
   and confirm receipt in the receiving service.

The entire destination URL and bearer token are encrypted with the controller
keyring. Read responses expose only the destination hostname and whether a
destination is configured; they never return its URL path, query string, token,
or ciphertext. Leaving a secret field omitted preserves its saved value;
clearing the URL removes the destination when delivery is disabled.

This is a **generic webhook**. For ntfy and Telegram, use their own channels
([below](#send-to-ntfy-or-telegram)); other services with a different required
payload need an adapter you control.

### Network and privacy boundary

- HTTPS and valid TLS certificates are required. Redirects are not followed.
- Localhost, private networks, link-local addresses, reserved ranges, and
  metadata-service addresses are blocked. Self-hosted private-LAN receivers are
  not supported by this delivery path.
- DNS answers are checked at send time and the actual connection is pinned to
  an approved public address. A hostname resolving partly to private addresses
  is rejected. Environment proxy settings cannot bypass this check.
- The receiver sees the controller's outbound public address and the incident
  fields, including rule name, device name, condition, category, urgency,
  value, timestamps, and optional `detail`. Port detail includes port names and
  client MAC addresses on a ghost port; stale WireGuard detail includes the
  interface and first 8 characters of each peer public key. Configure delivery only to a destination you trust
  with that information.

### Payload and delivery behavior

Each request uses `Content-Type: application/json` and includes:

```json
{
  "event_id": "oonfeewrt-alert-12-firing",
  "event": "firing",
  "at": 1800000000,
  "incident": {
    "id": 12,
    "rule_id": 3,
    "rule_name": "Unexpected device on lan3",
    "device_id": 1,
    "device_name": "Gateway",
    "condition": "port_ghost",
    "category": "port",
    "urgency": "warning",
    "state": "firing",
    "started_at": 1800000000,
    "resolved_at": null,
    "value": 1,
    "delivery_state": "pending",
    "delivery_error": "",
    "detail": "lan3 (link down): aa:bb:cc:dd:ee:ff"
  }
}
```

All API and notification timestamps are Unix **seconds**. `resolved_at` is
`null` until a newer observation confirms recovery. `category` is one of
`device`, `internet`, `wifi`, `client`, `port`, `system`; `urgency` is one of
`critical`, `warning`, `info`. Both are the rule's when the incident opened, so
the firing and recovery notices of one incident carry the same values. The
request also includes `X-OonfeeWRT-Event-ID` with the same stable event identifier.

The receiver should return a `2xx` response and deduplicate by `event_id`.
Delivery is **at least once when retried, not exactly once**: the receiver may
accept a request just before the controller loses its response or restarts.

Delivery is bounded to two attempts per evaluation, a five-second request
timeout, up to three attempts per event, five minutes between retries, and a
30-minute pending-event lifetime. The queue holds at most 100 events. Failures,
expiry, queue exhaustion, and cooldown suppression are visible; transport
errors are redacted so destination credentials cannot appear in status text.

The controller retains up to 500 incident records and returns the newest 100
in the workspace. Configuration changes cancel pending delivery rather than
replaying old incidents to a newly selected destination. A restart waits one
evaluation cadence before processing; cooldowns and open incidents survive.

### Restoring a controller backup

A portable restore pauses external webhook, ntfy and Telegram delivery and
cancels queued notifications before the restored database can become active.
It preserves rules, incident history, cooldown history, and the encrypted
destinations, except browser push subscriptions: those are removed, and each
browser turns push on again. A browser removed after the backup was made
therefore cannot be reached from the restored controller, though the backup
file itself still holds its sealed subscription until that file is deleted.
Pending holds and the last evaluation are reset; existing open incidents are
not marked recovered without newer evidence.

After restoring, review the destinations and the new controller environment in
**Alerts → Delivery**, then explicitly turn each one back on when ready.
Re-enabling does not replay cancelled historical notifications. In-app rule
evaluation can resume independently of external delivery.

## Send to ntfy or Telegram

::: info Unreleased after v0.1.8
ntfy and Telegram channels, including the private-LAN ntfy permission below,
are new after v0.1.8. Existing webhook delivery keeps its separate queue.
:::

Beside the webhook, an Owner can add up to four **channels** in
**Alerts → Delivery**, each an [ntfy](https://ntfy.sh) topic or a Telegram chat.
Every channel, and the webhook, has its **own queue**: a channel whose server is
down or slow delays only its own notices, never the webhook's or another
channel's. Each follows the webhook's rules — up to three attempts in total,
five minutes apart, a 30-minute lifetime, a five-second request timeout. A
channel holds at most 50 waiting notices; the webhook holds 100.

When the alert state nears its storage limit, channel material gives way first
and the webhook's queue and the incidents are kept: notices are refused from
the channel holding the most waiting notices, newest first, so a dead channel's
backlog goes before a healthy channel's notice. A channel that loses notices
this way says "Alert storage is full" in its card, and the incident shows that
channel as failed; a refused notice is not retried, but the next qualifying
event is queued as usual once there is room. A new channel, or a changed
destination, is refused while storage is that full, since a channel's own
settings are never given up for space.

The controller keeps the newest 500 incidents. An open incident, or one the
webhook still has a notice for, is never dropped. Channels and browsers
together can hold up to 600 waiting notices, so they could otherwise keep
every one of the 500 alive and stop the controller from recording the next
incident. When that happens, the oldest closed incidents that only channel
notices still hold give up those notices, and their channels' cards say so.

1. Open **Alerts → Delivery** as an Owner and choose **Add a channel**.
2. Pick **ntfy** and enter the server's HTTPS URL (for example
   `https://ntfy.sh`; the topic goes in its own field), a topic of 1–64
   letters, digits, `-` or `_`, and an access token if the topic needs one; or
   pick **Telegram** and enter the bot token from BotFather and the chat ID (a
   number such as `-1001234567890`, or `@channelname`). A bot can write to a
   person only after that person has messaged it, and to a group only after it
   is added.
3. Leave **Send automatic alerts to this channel** ticked, or untick it to keep
   the channel without sending, and save. **Saving sends nothing**; saving an
   existing channel drops its waiting notices so no old event goes to a changed
   destination. A refused save keeps what you typed, tokens included.
4. Choose **Send test** to send one test notification now, even when the
   channel's automatic alerts are off. It is never queued or retried, carries no
   incident details, and its result is shown in that channel's card at once.
   Another channel can be tested while one test is still waiting. Saving the
   channel clears its test result, and so does a destination change made in
   another session once the page shows it, so a result never stands beside a
   destination it did not reach. If another session removes the channel you
   are editing, the form closes and says so.
5. **Remove** asks first and says what goes with the channel: its waiting
   notices, and its delivery results on every incident.

What each channel sends is said beside it and in its form, which names the
server you are typing before you save: each incident's number, rule name,
condition, urgency, category and start and recovery times, with the device
name and measured value when the incident has them. Firing ntfy and Telegram
notices also include incident detail: port names, client MAC addresses on a
ghost port, and the interface and first 8 characters of each stale WireGuard
peer public key. Recovery notices omit that detail. The webhook JSON includes
`detail` when present, including in recovery payloads; Web Push carries no
incident detail. The ntfy server's operator
and anyone who can read the topic can read them; for Telegram, Telegram and
everyone in the chat can. The server URL, topic, tokens and chat ID are
encrypted with the controller keyring, sealed to that one channel, and never
returned; the screen shows only the host. Changing an ntfy server keeps a stored
access token unless you type a new one or remove it; the form warns whenever a
replacement server URL is typed with the token kept, since another port or
path on the same host can be another server.

- **ntfy:** one JSON publish to the server root (below any base path) with the
  topic, a title, the message, a tag, and a priority taken from the urgency:
  critical 5 (urgent), warning 4 (high), info 3 (default); a recovery is 2 (low)
  and a test 3. An access token is sent as `Authorization: Bearer`. A reply
  that is not ntfy's publish acknowledgement for that topic (for example a web
  page at a wrong base path) counts as a failure, not a delivery.
- **Telegram:** one `sendMessage` call to `api.telegram.org` only, in HTML parse
  mode with every `<`, `>` and `&` of rule and device names escaped, and link
  previews off. Telegram's own refusal reason is shown with the token and chat
  ID removed.

Both use the webhook's network rules: HTTPS with a valid certificate, no
redirects, no proxy, every DNS answer checked and the connection pinned to a
checked address. An incident shows each channel's state for its latest event
beside the webhook's: in the table, the channels' states first (for example
"1 channel failed" or "1 channel sent"), then the webhook's, named as such
("Webhook not configured").

### Private ntfy servers

By default every destination must be on the public internet. An Owner can turn
on **Private ntfy servers** to let **ntfy channels alone** also use servers at
private addresses (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, IPv6
`fc00::/7`) and `.local` names, for a self-hosted ntfy on the LAN. That opens a
path from the controller to devices on your own network: anyone who can change
the server's name or DNS answers there could point alerts at another device.
Loopback, link-local (including the cloud metadata address), shared and
reserved addresses stay blocked, and the webhook and Telegram are not affected.

Changing the setting either way needs your controller password and leaves an
audit event naming the account, the new setting and the ntfy hosts at the time.
If another session makes the same change while you are confirming, the
confirmation closes without a write once the page refreshes, or, if your
confirmation reaches the controller first, it says nothing was changed and no
audit event is written for it.
Turning it off again keeps saved channels, but each send applies the setting in
force, so a channel with a private server shows a delivery error until it is
changed.

## Browser push notifications

::: info Unreleased after v0.1.8
Browser Web Push delivery is new after v0.1.8.
:::

An Owner can have alerts shown as **notifications in a browser**, on a desktop
or a phone, with the browser's own Web Push. Open **Alerts → Delivery** in the
browser that should receive them and choose **Turn on push in this browser**.
Only that click asks the browser for permission to show notifications, and
only while the browser has not yet been asked; opening the page never does.
Push needs the controller opened over HTTPS. On iPhone and iPad (iOS 16.4 or
later), Safari offers push only to the app added to the Home Screen: Share,
then **Add to Home Screen**, then open it from there.

Each browser gets its own card, up to eight, and its own queue with the
channels' rules (three attempts, five minutes apart, dropped after 30
minutes, at most 50 waiting), so a browser that is gone or offline never
delays the webhook, a channel or another browser. The last attempt to send a
notice starts no later than 30 minutes after it was queued, and the push
service may hold an accepted one for an offline browser for about 30 minutes
more, so a notification can appear about an hour after its notice was queued. That can
be long after the incident began: a newer speed test queues a fresh notice for
an incident already open. On browsers that show notification times, the time
shown is when the notice was queued. **Send test** works as it does for a
channel. **Last accepted by push service** on a card means the push service
took the message, not that the browser showed it.

Turning push on always makes a new subscription in that browser, ending any
it still held: one the push service reported gone can otherwise be handed
back by the browser and fail again. It replaces only the subscription the page
read; if another tab turned push on or off in the meantime, nothing is
replaced and the page shows the browser's subscription as it now is. If the
controller's answer is lost, the page never stores the subscription a second
time; it reads the controller's list instead and says whether this browser has
a card, keeping the browser's new subscription either way. If that list cannot
be read either, or the page cannot read this browser's subscription, it says
so and offers **Check again** instead of **Turn on** until both can be read,
since it cannot tell which card is this browser's. Two tabs of the same
browser turning push on or off take turns, so one tab's cleanup never ends a
subscription the other just stored (browsers without the Web Locks API do not
take turns).
**Turn off push in this browser** asks first, checks the browser still holds
the subscription the question was about, then deletes the stored
subscription with its waiting notices and its delivery results, and then
ends this browser's own subscription. To pause a browser's alerts instead,
edit its card and turn automatic alerts off: that keeps the subscription and
its delivery results, but cancels its waiting notices. **Remove** on another
browser's card deletes the controller's copy and stops sending to that
browser; the browser may keep its own subscription, and turning push on there
again replaces it.

**What the push service sees.** Every push goes through the push service the
browser uses, run by the browser's maker or a company it chose. Each card
names its service's host, and its operator where the host makes that plain
(for example `fcm.googleapis.com` is Google's, `*.push.services.mozilla.com`
Mozilla's, `web.push.apple.com` Apple's, `*.notify.windows.com`
Microsoft's). That service receives and forwards each message. It cannot read
the words, but it sees when each message is sent, which browser it is for,
that it came from this controller, and its delivery priority (RFC 8030
`Urgency`): high for a critical incident, normal for a warning or a test, low
for an info incident or a recovery. The message itself is encrypted for that
browser alone (RFC 8291) and padded to one size, so its length says nothing.
It holds only:

- a title with the urgency and the condition, such as "Critical: Device
  offline", or "Recovered: …";
- the device name (at most 64 characters), or "Measured from the controller
  host" for a below-plan speed test, or for a client offline alert the
  client's name with any MAC address left out ("Unnamed client" when nothing
  is left);
- the incident number, which the click opens, and the time the notice was
  queued.

Rule names, measured values, reasons and categories stay on the controller.
The phone or computer shows the notification, on its lock screen too if its
settings allow. Clicking it brings forward a window already showing that
incident, or opens a new one; it never navigates a controller window that is
open on another screen. The browser's endpoint and keys are encrypted by the
controller keyring and never returned; the card shows only the push service's
host.

The controller signs each push with its own key pair (VAPID, RFC 8292),
created the first time a browser turns push on and sealed by the keyring. The
signature's contact (`sub`) is this software's project page, not the
controller or its owner. The connection follows ntfy's stricter public-address
rules with private servers blocked. A push service that answers 404 or 410 is
saying the subscription no longer exists: the controller removes it with its
queue, without retrying, and the Delivery tab says which browser was removed
and why. A portable restore removes every browser's push subscription (see
[Restoring a controller backup](#restoring-a-controller-backup)).

## Troubleshoot without hiding useful evidence

| Symptom | Checks |
|---|---|
| Rule stays unknown | Confirm the router has completed adoption and a successful poll; check whether polling is suspended and whether its identity still matches |
| WAN rule stays unknown | Confirm the selected device is the observed managed gateway and Statistics contains consecutive fresh ICMP buckets |
| Hold takes longer than expected | WAN resolution is five minutes; a gap restarts the pending hold, and a retained point cannot advance it |
| New incident has no notification | Check whether delivery is configured and enabled, whether the rule is in cooldown, and whether the pending queue is full |
| Webhook delivery failed | Check public DNS, HTTPS/TLS validity, receiver authentication, and its required JSON format; confirm it returns `2xx` without redirecting |
| ntfy, Telegram or push channel failed | Read the channel's own error under **Alerts → Delivery**: it names the HTTP status or refusal (for example a wrong token, a bot blocked in the chat, a private ntfy server with the setting off, a push service refusing the signature). Use **Send test** after a change |
| Push notification never appears | Check that the browser still allows notifications for the controller's site, that the operating system shows that browser's notifications (focus modes can hide them), and on iPhone or iPad that the app was opened from the Home Screen |
| Open incident becomes unknown | Observations stopped before recovery could be confirmed; restore coverage rather than treating missing data as success |
| Rule editing is blocked | The incident is still active. Disable the rule to stop evaluation, or wait for proved recovery before changing its condition |

Alerts do not replace [Logs](./logs-diagnostics), detailed [Statistics](./statistics), or
manual investigation. They provide a compact, sustained-condition view of the
same observed network, with delivery controls that remain explicit.
