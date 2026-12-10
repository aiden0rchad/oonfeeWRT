# Dashboard and Internet health

The Dashboard answers three questions quickly: **is anything wrong, can the
managed Gateway reach the Internet, and where should I look next?** It opens
with one sentence, then shows the evidence behind it: the fleet, what needs
attention, Internet health, access points, the speed test and recent activity,
without hiding missing sources.

::: info History and alerts in Insights
The workspaces introduced in v0.1.6 remain available under **Insights** in the
v0.1.8 sidebar: [Statistics](./statistics.md) for detailed history,
[Reports](./reports.md) for adjacent-period comparisons/CSV, and
[Alerts](./alerts.md) for configured sustained conditions. These are separate
from the Dashboard's current observations and recent warning summary.
A report is not a traffic bill, and a missing alert
sample is not a healthy result.
:::

<div class="write-impact"><strong>Router write impact</strong><span>Opening and refreshing the Dashboard is read-only. A controller speed test uses WAN bandwidth from the controller host but makes no router management call.</span></div>

## Before you begin

- Sign in with any controller role, including **Read only**.
- Adopt at least one device to populate fleet health.
- Assign the **Gateway** function to the device that carries the default route
  if you want Internet health. oonfeeWRT supports one managed Gateway.
- Allow time for the first collection cycle. An empty value before collection
  is different from an observed zero.

## Read the headline

Open **Workspace → Dashboard**. The page opens with one sentence that says how
the network is. It is the page's main heading, and keyboard focus lands on it.
The Dashboard never shows a health score. The first rule that matches wins:

| Order | When | The headline reads |
|---|---|---|
| 1 | A gateway has a fresh observation of no default route | “*Gateway* has no internet route.”, or “*N* gateways have no internet route.” |
| 2 | A fresh fixed-target ping gets no reply | “The internet is not answering.”, with “Last reply 14:05.” or “No reply observed since …” |
| 3 | Devices are offline | “*Device* is offline.” or “*N* of *M* devices are offline.” |
| 4 | An alert rule is firing or an incident is open | The most urgent one and its device, such as “High WAN latency on Studio gateway.”, or “*N* incidents are open.” The dot takes its [urgency](./alerts.md#category-and-urgency): red for critical, amber for warning, the accent colour for info |
| 5 | A device has an invalid management configuration | “*Device*’s configuration is invalid; writes are blocked.” |
| 6 | None of the above, and every check could be made | “No problems detected in current checks.” |
| 7 | None of the above, but a check could not be made or warnings from the last 24 hours remain | “Nothing wrong in what could be checked.”, or “Recent warnings need review.” (errors, or both, when present) |

A successful response is not proof of health, so rule 6 needs every check to
hold: the ping is fresh and answering, the device counts agree with the
inventory, no adopted device is waiting for its first poll, the alert rules
were evaluated recently, and the alert rules, the warning and error feed and
the device inventory were all read with nothing
left to attend to. If any of them is missing, the headline is rule 7 and the
line under it says which. Until the alert rules have answered once, the
headline reads “Checking alert rules…”.

A failed ping that is no longer current is reported as the last check, with
no measurement since, rather than as a current outage. Warning and error events
older than 24 hours stay in Recent activity and Logs but leave Needs attention.
An offline device, its offline alert and its unreachable event count as one problem.

The line under the headline is the evidence. With rule 6 it reads, for
example, “4 devices online · 12 clients, 9 on Wi-Fi · internet answering in
12 ms”, each part linking to its screen. With any other rule it links to
**Needs attention** (“and 2 more things need attention”, or “at least …” when
a source could not be read) and names the checks that could not be made.

## Read the Fleet summary

The Fleet summary is one strip of totals, not a path: it does not draw the
Gateway as the parent of anything. Each entry opens its screen:

| Entry | Meaning | Words that appear beside it |
|---|---|---|
| Internet | The fixed-target ping, from the Gateway | **no reply** or **unknown** |
| Each Gateway | Its name; opens the device | **offline**, **no route**, **invalid configuration**, or **monitor only** |
| Other devices | Switches, access points and others, counted by kind | **offline**, **not adopted**, **never polled** with counts |
| Clients | Connected clients in managed LANs | **Unknown**, or a note for networks not counted |

A count the controller could not make says **Unknown** and gives the reason.
When a wireless count is partial, the Fleet summary prints **Wi-Fi count
Unknown** and the subline names the devices that did not report; a partial
count is never presented as a fleet total. “No clients connected” means the
controller counted none, not that it could not count.

## Needs attention

This section appears only when something is listed. It shows named things that
are wrong, each counted once, in three groups: **Alerts**, **Devices** and
**Recent warnings and errors**. A row opens its device or its screen. Up to
five rows show per group (three on narrow screens), then “and *N* more”. Alert
rows are ordered most urgent first, each dot in its urgency's colour; open
incidents the controller counted but could not list are shown in red, because
their urgency is not known. The mark on **Insights** in the sidebar takes the
colour of the most urgent open incident in the same way.

The count is a lower bound (“≥ 3”) when a source could not be read, and the
section says which one: alert rules, the warning and error feed, or the device
inventory. If the rules were never evaluated or the evaluation is older than
three minutes, it says so; retained rule states are not a new check.

## Read the access points

**Access points** lists the adopted access points, five at most, with the
latest client count, the airtime and a small client trend. **All N access
points** opens Devices when there are more. These come from series the
controller already stores; the Dashboard starts no new collection. With very
large text or a narrow window each access point is shown as a block: its name
first, then each figure with its label.

- **Clients** is the stations associated with the access point, summed over
  its wireless interfaces, as a five-minute average. It can be fractional
  when an average is.
- **Airtime, %** is the busiest radio's BSS load as the access point
  advertises it to clients, not a measured channel utilization.
- A value older than the current window reads “last observed” with a time. An
  access point with no sample reads **Unknown** with the reason. A measured 0
  prints as 0; an unknown value is never printed as 0.
- Names open the device. An access point that is not online also shows its
  status.

## Understand Internet health

Internet health is derived from the managed Gateway, not from the browser and
not from a cloud service.

### Observed Gateway path

The selector introduced in v0.1.3 identifies one effective IPv4 uplink from the installed kernel routing
table. It selects the unique usable, lowest-metric default in the main table,
then maps that kernel device to exactly one active OpenWrt logical interface
that also reports a default-route candidate. This prevents a modem-management
interface from winning merely because netifd listed it first and maps logical
`wan` to the runtime `pppoe-wan` device when appropriate.

The route table and `network.interface` dump form one observation. If either
read fails, the route is malformed, equal lowest metrics point to different
devices, a multipath route is present, or the kernel device cannot be mapped
uniquely, the current path is unavailable. The controller preserves its last
proved network cache but does not turn that cache into a new route claim or
guess a counter series.

This scope is deliberately narrow: custom policy routing, `mwan3`, per-uplink
health, manual WAN selection, and bond-member monitoring are not modeled. A
policy-selected path can differ from the observed main-table route. Route
evidence runs on the approximately 15-minute network/topology cycle, so use a
dedicated failover monitor when sub-minute detection matters.

### ICMP reachability

The Gateway sends exactly three ICMP probes to `1.1.1.1`, no more than once per
minute. The displayed latency and loss establish only that this target was
reachable over ICMP at that time.

They do **not** prove:

- DNS works;
- HTTP or HTTPS works;
- every Internet destination is reachable;
- the ISP has met an uptime target;
- the router itself has available bandwidth.

ICMP may also be deprioritized by a network. Correlate loss with traffic,
events, device state, and an independent application test.

### Internet traffic and ping

The Internet section shows five-minute rollups over the window the controller
selected (about six hours):

- a ping timeline with one cell per interval: reply, no reply, or not
  measured;
- a zero-based chart of download and upload traffic;
- the latest latency, loss, download and upload figures beside the heading.

Latency and loss appear in the latest figures and in the table, not on the
chart. An interval with no measurement is left empty. A gap is not a zero.
**Show the figures as a table** lists every interval with exact timestamps and
values, and prints **Unavailable** where there is no value. A figure that is
older than the current window says when it was last observed. **How is this
measured?** names the probe target, the Gateway and its route interface.

Open **Insights → Statistics** when you need
the same proved WAN source over **24h**, **7d**, or **30d**, want explicit
bucket-coverage counts, or need to compare it with the Gateway's system,
interface, and available stable-radio history. See
[Statistics and historical telemetry](./statistics.md).

## Run a controller speed test

The speed test measures the path from the **controller host or container** to
the chosen provider: **Cloudflare** unless the Owner has chosen otherwise. It
is useful when that host shares the WAN path you care about, but it is not a
router-native test.

Read-only accounts can inspect the plan and history. Starting or cancelling a
test requires the **Operator**, **Admin**, or **Owner** role.

::: warning Bandwidth and privacy impact
One completed attempt transfers approximately 15 MiB—10 MiB down and 5 MiB
up—is bounded to 30 seconds, and can temporarily saturate a slower WAN. With
Cloudflare, the controller's public IP and test requests are visible to
Cloudflare. With your own LibreSpeed server, that server sees the address the
controller uses to reach it, and the test can saturate the path to it.
:::

1. Open **Workspace → Dashboard**.
2. Read the **Provider** line and the disclosure under it, which name the
   provider and its endpoint before anything is sent. Open the impact and
   consent details to review the exact endpoints, limits, controller-host
   vantage point, and data-use disclosure.
3. Select **Run speed test**. This action is the explicit,
   plan-bound acknowledgement and starts the test immediately.
4. Leave the Dashboard open to watch progress.

### Choose the provider

The **Owner** can select **Change provider** beside the disclosure. There are
two choices:

- **Cloudflare**, the default, at the fixed `speed.cloudflare.com` endpoints.
- **A LibreSpeed server you run.** Enter the address of the folder that holds
  LibreSpeed's `backend/`: `http://` or `https://`, a host on your network or
  the internet, and an optional plain path, with no user name, password, query
  or fragment. Loopback (`localhost`), link-local, cloud-metadata, shared
  (`100.64.0.0/10`), documentation and other reserved addresses are
  refused; a host name is resolved once and every answer checked before the
  controller connects, directly and never through a proxy. The controller
  downloads from `backend/garbage.php` and uploads to `backend/empty.php`
  under it, with the same byte and time limits as Cloudflare. Public
  LibreSpeed servers are not offered: they are volunteers' machines with no
  published terms for other clients. A server on your own network measures the
  local network, not your internet connection, so a LibreSpeed result is never
  compared with the internet plan and the below-plan alert does not use it.

Saving needs your controller password, sends nothing to the provider, and is
written to the audit log with the previous and new provider (a previous
setting the controller could not accept is recorded only as invalid, never
with its address). While the form is open, **Run speed test** stays disabled;
press Escape or **Cancel** to close it. After a save, the old disclosure is
taken away and **Run** stays disabled until the card has read the new
provider's disclosure; if that read fails, the card says so and offers
**Retry**. A test already running keeps the provider it started with; a
**Run** pressed under an old disclosure in another tab is refused, so the card
is read again and names the new provider first. Other roles see the provider
line without the button. Nothing runs tests on a schedule whichever provider
is chosen.

If the saved setting cannot be used (for example, a hand-edited database or
backup with a user name in the address), the card says so, does not show the
address, offers no impact and consent details, and keeps **Run** disabled until
the Owner chooses a provider again. **Change provider** then opens on
LibreSpeed with an empty address to enter again, so saving the password alone
never switches tests to Cloudflare; a provider the controller does not
recognise opens with nothing chosen.

Each result records the provider and endpoint it ran against; for LibreSpeed
the endpoint is the full server address, so two installations on one host are
two sources. Results from different providers or servers are never averaged or
drawn as one series: **Previous tests** labels every attempt with its source
and, when they differ, charts one source at a time with a **Charted source**
choice, and [Statistics](./statistics.md#read-the-speed-test-history) does the
same.

The result can include download, upload, idle latency, and idle jitter. Loaded
latency and loaded jitter are not measured in v0.1.8. The controller retains
the newest 500 terminal attempts, including failed or cancelled attempts, so
a failure does not disappear from history; the oldest is removed when a new
attempt finishes.

The card shows the most recent result when no test is running, ending with
**Measured from the controller host**. When an [internet plan](#set-the-internet-plan)
is set, each figure also says what share of the plan it reached, for example
"912 Mbps (91% of the 1 Gbps plan)", with the same-connection caveat directly
under it. **Previous tests** opens the three newest attempts as a chart and a
table, each attempt with its exact time and its own vantage line; below 720 px
the table stacks each attempt, time and source first, then its labelled values.
**Speed test history** opens every retained result in
[Statistics](./statistics.md#read-the-speed-test-history), at that section.

An open below-plan incident whose rule has no current evidence (its latest
completed test went stale, or the plan was changed or cleared) is listed under
**Needs attention** and named in the headline as "awaiting evidence", not as a
current finding about the line. The list row adds the rule's next step: a new
speed test, or, while no plan is set, "Set one in Settings → Site, then run a
new speed test". A firing below-plan rule names the time of the test it rests
on. Times are the measured finish as the controller clock read it, even when
the clock was stepped back during the test.

### Set the internet plan

An **Admin** or **Owner** can enter the contracted download and upload rates in
Mbps under **Settings → Site → Internet plan**: each above 0 and at most
100,000. Either rate may be left empty; an empty rate is not compared. Saving
is a controller setting only: no router is contacted, so there is no Preview or
Apply. Each change is written to the audit log with the previous and new rates.

Every test records the plan in force when it started. Changing the plan later
does not rewrite the comparison shown for older tests, and a test from before a
change is never evidence for the below-plan alert, even if the plan is changed
back to the same rates. Directly under the figures, one sentence says what the
alert does with that result: it uses the plan in force at the test's time
rather than the current one, or no plan was set then (and, when none is set
now, to set one in Settings → Site), or the plan has been cleared, or, after an
attempt that did not complete, "The 03:12 result qualifies for below-plan
alerts. The 05:02 attempt did not finish." That says the result is usable
evidence, not that a below-plan rule is set up. Whether the test counts
(fresh, with a usable finish, under the plan in force) is the controller's
decision by its own clock, sent with the history and naming the test it
judged; the card never judges it by the browser's clock, shows the decision
only beside the test it names, and when the controller does not count it shows
the controller's reason instead. While idle the card is read again every 30
seconds with the rest of the Dashboard, so a plan changed in another session
or a test run elsewhere does not leave it describing old evidence; a failed
read keeps the figures but drops the sentence. When no completed test appears
in the recent attempts, the card says the alert uses only completed tests,
without claiming an older one exists.

Shares of the plan are whole percentages rounded down, the same number the
below-plan alert compares, so a result never reads as meeting a threshold it
missed. Nothing runs speed tests on a schedule; the alert only reflects the
tests people run.

### Verify the result

- Confirm the result says **Completed** and has a finish time.
- Open **Previous tests** and compare the chart bars with the exact result table.
- Check whether the controller host uses the same uplink, VPN, container
  network, or traffic policy as the device path you intended to evaluate. A
  comparison with the plan is only meaningful when it does; the controller
  cannot detect this, so every result and comparison is labelled
  **Measured from the controller host**.
- Compare against live traffic. A speed test run while the network is busy is
  evidence of the combined load, not an unloaded line rate.

### Cancel or recover

Use **Cancel** while a test is running. The terminal history should report the
cancelled outcome. If the UI disconnects, reopen the Dashboard; the controller
owns the job and exposes its current or terminal state after reconnecting.

## Use recent activity and linked screens

**Recent activity** lists the newest events, with warnings and errors named as
such. **All events** opens Logs.

- Open **Topology** for confidence, medium, VLAN, history, and full source-gap
  controls. The Dashboard has no topology summary.
- Open **Logs** when a warning needs its complete details or surrounding audit
  events.
- Open the named **Device** when the event points to capability, collection,
  or management overhead.

## A practical investigation sequence

When the headline is not **No problems detected in current checks.**:

1. Read the headline and the sentence under it: what is wrong, and which
   checks could not be made.
2. Open the named item in **Needs attention**, or the device in the Fleet
   summary, and compare its online state and last-seen time.
3. Check the Internet section: the ping timeline, the latest figures and the
   Gateway path under **How is this measured?**.
4. Correlate traffic, latency and loss across the same time range.
5. Review **Recent activity**, then **Logs** for the complete record.
6. Open **Topology** for a path or placement change.
7. Run a speed test only if its controller-host vantage and bandwidth impact
   answer the remaining question.

## Troubleshooting

| Symptom | Likely explanation | What to do |
|---|---|---|
| Internet health is unavailable | No managed Gateway, stale/incomplete kernel-route and interface evidence, failed poll, or unsupported route shape | Open the Gateway device and review the default-route source gap. Correct the route or transport/permission problem, then allow the next network/topology cycle; refresh the ACL only when the UI names a missing permission |
| The Wi-Fi client count reads **Unknown** | One or more AP-function devices lack fresh station evidence; the Dashboard names them | Open **Devices**, find the named devices, and wait for or troubleshoot their focused poll |
| The headline says **Nothing wrong in what could be checked.** | Nothing is failing, but a check could not be made: the ping evidence is not current, the alert rules have not been evaluated recently, or a feed could not be read. The sentence under the headline says which | Wait one refresh, then follow the named source. An unread source is not a healthy one |
| An access point shows **Unknown** for clients or airtime | The controller has no sample for it in the current window, or the series is not reported by that device | Open the device and check its collection state. Unknown is never drawn as 0 |
| Charts show gaps | The bucket had no valid samples; the controller restarted, device was unreachable, or a source failed | Use the table under **Show the figures as a table** and Logs; do not interpret the gap as zero |
| Speed test is much slower than expected | Container/VPN path, concurrent traffic, controller-host limits, or shared WAN saturation | Verify the host path and repeat during a controlled quiet window only if another 15 MiB test is acceptable |
| Speed test fails immediately | Controller cannot reach the provider's endpoints, the saved provider cannot be used, or the job was refused by current state | Check controller logs, DNS/HTTPS egress to the endpoint named in the disclosure, and whether another test is active; when the card says the saved provider is not valid, the Owner chooses a provider again |
| A device is online but WAN health is missing | Device management reachability and Gateway Internet evidence are separate | Verify the Gateway function, default route source, and probe result on that device |
| PPPoE WAN traffic is unavailable | The kernel L3 route device has no matching counter series, cannot map to exactly one active logical interface, or the composite source failed | Compare the main-table route with OpenWrt interface state, correct the inconsistency, and wait for the next network/topology cycle; do not rename interfaces as a workaround |
| Main-table route is healthy but a policy-routed path differs | v0.1.8 does not model policy routing, `mwan3`, per-uplink health, or manual WAN selection | Treat the Dashboard path as main-table evidence only and use the policy/failover system's own status for that traffic |

## Related guides

- [Statistics and historical telemetry](./statistics.md)
- [Clients and topology](./clients-topology.md)
- [Radios and channel planning](./radios.md)
- [Logs and diagnostics](./logs-diagnostics.md)
- [Telemetry and retention](../concepts/data-retention.md)
