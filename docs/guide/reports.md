# Reports and period comparisons

::: info Added in v0.1.6
Reports was introduced in v0.1.6. The screenshot was captured on 12 September
2026 from the v0.1.7 release-candidate UI source before tagging, using retained data
from a development network.
:::

Reports turns retained WAN observations and per-router poll records into a
readable review. Use it to compare recent conditions, see how often each router
answered the controller, share a CSV summary, and see whether enough evidence
exists to support a conclusion. Use [Statistics](./statistics.md) for detailed
time-series exploration.

<div class="write-impact"><strong>Router write impact</strong><span>This page reads stored controller data only. It does not increase polling, run probes, contact a router, or change network configuration.</span></div>

<DocScreenshot src="reports-overview" :width="1600" :height="1000" alt="Reports workspace with period selection, WAN summaries, and observed-interval coverage" caption="Compare the selected and previous periods together with their coverage. These are retained observations from one development network, not uptime or traffic-accounting guarantees." />

## Generate a report

1. Open **Insights → Reports** from the sidebar, or use `/reports`.
   Any signed-in role can read it.
2. Select **24 hours**, **7 days**, or **30 days**. Seven days is the default.
3. Confirm the gateway name and displayed start/end times.
4. Read each value together with its observed-interval count and the previous
   period's coverage.
5. Use **Refresh report** for a new snapshot or **Export CSV** to download the
   values and coverage shown.

The end time is rounded down to a completed hour. Both periods have the same
length and aligned boundaries. The previous period ends exactly where the
selected period starts. The page does not silently keep old-period values
under a new period selector while a request loads. In v0.1.7, a period change
or refresh immediately invalidates the previous result for display and export.
Wait for the requested report to finish before exporting; the CSV's UTC dates
come from that completed report, not from an older selection. A late response
from an earlier request cannot replace the current report.

## Understand the five summaries

| Summary | Meaning | Does not prove |
| --- | --- | --- |
| Observed reachability | Sample-weighted average of the gateway's recorded ICMP reachability samples | Continuous ISP, gateway, or Internet uptime |
| Average latency | Sample-weighted round-trip latency to the displayed probe target | Application response time or latency to every Internet destination |
| Average packet loss | Sample-weighted recorded ICMP loss percentage | The cause of packet loss or failure of all protocols |
| Average download | Observed receive rate on the gateway's verified WAN interface | Total billed usage or attribution to individual clients |
| Average upload | Observed transmit rate on that same interface | A speed test or an estimate of available link capacity |

Percent changes in reachability and packet loss use **percentage points**
(`pp`). A move from 1% to 2% loss is +1 percentage point. Other differences use
their original units. A change is not marked inherently good or bad: higher
traffic may be expected, and different data coverage can alter a comparison.

## Coverage is part of the result

Each card shows **observed / expected completed intervals**. For example,
`20 / 2016 intervals observed` means only 20 five-minute buckets in a seven-day
window contain usable observations. It does not mean the network was down for
the other intervals.

- Missing, incomplete, unaligned, or invalid buckets do not become zeros.
- A bucket with samples can still contain missed polls. Bucket coverage is
  not proof of uninterrupted sampling.
- Averages are weighted by the number of samples in each stored bucket, not
  by treating every five-minute or hourly mean as equally sampled.
- Prior and selected periods may use different retained resolutions. Both
  retain their own denominator and sample counts.
- No current evidence is shown as `—`, not 0% or 100%.
- If a series request fails, its error appears on the affected card. Other
  successfully loaded series remain available.

## Gateway and interface changes

Both periods use the **currently selected gateway** and its **currently proved
interface series key**. The report does not combine old gateways or guess that
two differently named interfaces are the same WAN. A gateway or route change
can therefore produce a gap in the prior period. If an interface key cannot be
proved, throughput is unavailable even when ICMP history exists.

## Routers

::: info Unreleased after v0.1.8
The Routers report below is new after v0.1.8.
:::

Below the WAN summaries, **Routers** lists every adopted router with these
figures, each beside its own observed / expected intervals:

| Figure | Meaning | Does not prove |
| --- | --- | --- |
| Availability | The average answered share of the five-minute windows in which the controller polled the router; each polled window counts once, however many polls it held, at every period length | That the router stayed up between polls, or that its clients had service |
| Poll round trip | Time from the controller sending a poll to the router's answer: the network both ways plus the router's own work | Internet latency; only the gateway's WAN probe is called latency |
| Memory in use | Sample-weighted memory use the router reported | Memory pressure between polls |
| Receive / Send on an interface | Observed rate on each stored interface, never summed (a bridge and its members carry the same bytes) | Billed usage or per-client totals |

**What counts as an answer.** A poll is answered when the router returns it,
even if it refuses or garbles some of the questions inside (the router is up;
what it let the controller read is a separate question). It is unanswered when
no reply came back: no connection, a failed login, a reset connection or a
timeout. A poll the controller could not prepare (a database or credential
failure on its own side) or cut short itself is not counted at all.

**Time the controller did not poll is a gap, not an outage.** When the
controller was stopped or restarting, or polling of a router was paused, it
recorded nothing for that time. Those intervals lower coverage and never lower
availability. Only a poll the router failed to answer counts against it. A
window split by a controller restart still counts once, with the polls from
both sides of the restart. The window in which the controller came back from a
crash, whose earlier polls were lost with the process, is left as a gap rather
than scored on the polls after the crash alone.

Availability shows 100.00% only when every poll was answered and 0% only when
none was; a share that would round onto either shows as `>99.99%` or `<0.01%`.

Availability and poll round trip are recorded from the version that added them
onward, and count from the earliest poll record kept, which the section shows;
time in the selected period before it is not counted. On a controller that has
kept its routers that is the day recording began: after 14 days it is shown to
the hour, and if every router polled on the first day has since been removed it
moves to the first poll of a router still adopted. A router adopted during the
period is counted from its adoption. Every interface with history retained from
before the end of the period is listed, observed or not; one first seen after
the period is not.

With two or more routers, the **Router** picker shows one router at a time. The
choice is kept in the page link, and the export then writes only that router's
figures beside the WAN summaries.

## Clients

::: info Unreleased after v0.1.8
The Clients report below is new after v0.1.8.
:::

**Clients** gives each client its **availability**: the share of its coverage
it was associated to Wi-Fi. **Coverage** is the time its presence could be read
from the routers' logs, out of the whole period (for example
`4 h observed of 7 d`); the rest of the period is unobserved and left out of
availability. Beside them are its recorded roams (and how many were 802.11r
fast transitions) and its disconnects; **Columns** adds the MAC address. On a
phone each row says both counts, and its **Details** button shows the MAC
address. It is
read from the hostapd connect, disconnect and roam lines in the routers' logs,
which the controller already reads about once a minute; nothing new is asked of
a router.

- **A roam is never time away.** A client that joins another access point, or
  another radio of the same one, while still associated or within 30 seconds of
  leaving the last, was present throughout. Routers' logs are read one at a
  time, so a line one access point logged before the client's newer lines on
  another can arrive a page later; it is kept as logged and read in time order
  with the rest. A departure followed within 30 seconds by a join elsewhere
  that is not a recorded roam is neither time away nor a disconnect, and the
  seconds between are a gap; a departure followed by a return to the same
  access point is one disconnect.
- **A gap in the router log is a gap.** Presence counts only while that access
  point's log was read without a break. Time away counts after a disconnect
  only until the first break in any read router's log; after that the client's
  whereabouts are unknown until a fresh line places it. Time when the log ring
  overflowed between reads, a router restarted or its clock stepped back, or
  the controller was not reading is left out of the coverage: it is never
  counted as present or as away.
- **Removing a router changes no past report.** Each line is tied to the log
  that recorded it, not to the device's ID, so a removed router's part in past
  periods stays as it was and a device later given the same ID starts afresh.
- **Wired clients read Unknown.** A client with no Wi-Fi association line
  retained (wired, behind a router whose log is not read, or one that has not
  joined or left since the history began) shows **Unknown**, never 0%.

Association history is kept for 30 days and at most 200,000 events, oldest
removed first. The section says where its history starts, and when retention
has removed history inside the selected period it says up to when; that time is
a gap. One report lists at most 2,000 clients, those with association history
first.

## Roaming

::: info Unreleased after v0.1.8
The Roaming report below is new after v0.1.8.
:::

**Roaming** counts the recorded roams in the period per access-point pair and
lists the newest 200 one by one, each with its time, the access point and
interface left and joined, and whether hostapd logged it as a fast transition
(a roam without that mark reads "No fast transition logged", which is not proof
that none happened). The **Client** picker narrows both to one client that
roamed in the period; the choice is kept in the page link. Roams arrive on the
log-read cadence, about a minute, not the moment they happen, and a roam inside
a break in the router log is not recorded.

## Export and sharing

CSV contains metric names, units, the gateway or router name (`source`), UTC
window boundaries, the value, how it was aggregated, sample counts and
coverage, for both periods of the WAN summaries and for the selected period of
each router figure. The columns:

- `value`: the figure in `unit`. Its `aggregation` column says how it was
  averaged: `sample-weighted mean` for the WAN summaries, memory, traffic and
  poll round trip; `mean of the answered share of each polled 5-minute window`
  for availability.
- `observed_intervals` / `expected_intervals`: the coverage, counted in
  intervals of `interval_seconds` (300 for availability at every period length;
  the report's own resolution, 300 or 3600, for the other figures). The
  `previous_` columns hold the same for the prior period of the WAN summaries.
- `samples`: the stored samples behind the value; for availability, the polls.
- `interface`: the interface of a traffic figure.

It does not export router credentials or client MAC lists. Gateway and router
names may still identify your environment, so review the file before sharing it
publicly. A text value starting with `=`, `+`, `-` or `@` is prefixed with `'`
so a spreadsheet does not run it as a formula.

Blank CSV values mean unavailable. They must not be imported as zero when
building a spreadsheet or downstream dashboard. Export is disabled when no
usable metric is present or the requested period/refresh has not finished. The
button names what the file will hold: **Export CSV** for both parts, **Export
WAN CSV** or **Export router CSV** when only one part has rows (no adopted
router, a failed router report, or every WAN request failed).

## If the report is empty

Check that a gateway is adopted and observed, then review
[Statistics](./statistics.md) and [device details](./devices.md). A newly
started controller needs completed collection buckets; waiting cannot recreate
history from before collection began. Check controller connectivity and source
permissions if existing history stops growing.
