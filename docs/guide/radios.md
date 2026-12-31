# Radios and channel planning

The Radios workspace combines inventory, measured RF data, source gaps, and an
evidence-aware channel plan. It helps you decide what to investigate; it does
not claim spectrum knowledge the hardware did not report.

In v0.2.0, compare the exact stable-radio series in
[Statistics](./statistics.md) when one current RF value needs historical
context. A cleaner chart or compact channel-classification note does not fill
missing measurements or remove DFS restrictions. The [isolated demo](./demo.md)
has a synthetic populated channel plan for UI exploration; its radio values
are not scans or hardware compatibility evidence.

<div class="write-impact warning"><strong>Router write impact</strong><span>Viewing radio inventory, metrics, and the channel plan is read-only. Starting an RF scan is disruptive to clients on the serving radio and requires an explicit acknowledgement.</span></div>

## What the workspace contains

### Channel Plan

The channel plan lays out known radios, bands, current channels, and evidence
that can support a placement decision. The per-radio table adds utilization,
interference, airtime, retry/failure, signal, and a scan-derived channel score
when those sources are available. The latest scan row shows its outcome and BSS
count; **Neighbouring networks**, below the table, shows what that scan saw.

<DocScreenshot
  src="radios-channel-plan" :width="1600" :height="1000"
  alt="Radios workspace showing the Channel Plan and channel classification information"
  caption="Earlier layout: Compare radios within the same band and consider channel width and source freshness. A channel placement is not a promise that the surrounding spectrum is clear."
/>

Treat it as a plan, not an automatic optimizer:

- a missing scan does not mean the channel is clear;
- channel width changes the overlap picture;
- 2.4 GHz, 5 GHz, and 6 GHz rules differ by regulatory domain and hardware;
- DFS channels can require radar handling and availability checks;
- client compatibility can matter more than the cleanest measured channel;
- observations from one AP do not describe the exact RF environment at
  another AP.

### Per-radio observability

The v0.2.0 UI presents **Channel classification** as compact information,
not a router fault. OpenWrt's `freqlist.restricted` flag does not prove DFS
status, and the current controller does not persist explicit DFS or configured
channel-exclusion evidence. Channels stay **Restricted** or unknown where
appropriate. Refreshing or running an RF scan cannot supply that missing
classification. Consult the router's wireless settings and driver information
for the restrictions it reports; do not bypass them to clear a notice.

Each radio row identifies the device, stable radio key, band, channel,
utilization/interference and related metrics, scan capability, and source state
that the controller can establish. The stable key is the configured UCI
`wifi-device` section, such as `radio0`, not a runtime PHY or BSS name. v0.1.8
keeps distinct section keys when multiple configured radios share one PHY and
fails Preview closed when those targets cannot be resolved uniquely.

Values can be:

- **Observed** — a valid recent sample exists;
- **Stale** — earlier evidence exists but has crossed its freshness window;
- **Refresh failed** — an older sample is shown with a failed latest attempt;
- **Unavailable** — the required source or capability is not available;
- **Not measured yet** — no successful collection/scan has produced a value.

Do not compare an observed value with an unavailable one as though both were
numbers.

### Neighbouring networks

::: info New in v0.2.0
The Neighbouring networks scan-snapshot view is new in v0.2.0.
:::

For each radio whose latest stored scan completed, **Neighbouring networks**
draws what that one scan saw. It is labelled **Snapshot, not continuous** with
the scan time; a scan older than a day is marked so. Nothing here starts a scan
or changes a channel.

- **The chart** draws each network over the MHz it occupies, as high as its
  signal. The radio's own channel is shaded, and a key beside the chart names
  the marks. The width comes from the HT, VHT, HE and EHT operation details in
  the scan. A 2.4 or 5 GHz network with a secondary channel above or below its
  primary counts as 40 MHz. A network that reports 160 MHz outright counts as
  160; one whose report could mean 160 or 80+80 (the HE "160" and VHT "80 with
  a second centre" encodings) counts as 160 only when the two centre channels
  show one contiguous block, and otherwise only its primary 80 MHz is counted.
  On 5 and 6 GHz a bonded network is placed in the
  standard channel block that holds its primary channel. A dashed outline means
  the position is estimated and drawn centred on the primary channel: the scan
  gave no width (it is counted as 40 MHz), a 2.4 GHz 40 MHz network was stored
  without the side its second 20 MHz is on (scans taken before the controller
  kept it; a 2.4 GHz 40 MHz network in a new scan is placed on its reported side), the width fits more than one block (6 GHz
  320 MHz) or no standard block, or the primary is off the channel grid. A
  hatched network had no signal reported. Every network that counts toward a
  channel's value is drawn in full; the chart widens to fit it.
- **The congestion strip** gives every enabled channel in the radio's band a
  **scan congestion** value from 0 to 100, worked out from the networks that
  overlap it and how strong they were. Higher is busier. It is not airtime and
  not a percentage. 0 means no weighted overlap: nothing seen overlapping, or
  only networks too weak to count. A restricted channel shows **–**; a channel
  whose availability is not reported, and the radio's own channel when the
  list leaves it out or the radio reports no list, show **?**. Neither is given
  a value. Cells show the whole number below the value (49.9 shows as 49, so a
  cell never looks a step busier than it is). Hovering over a cell, or moving
  to it with the arrow keys, shows a tooltip with its exact value, its
  networks, networks overlapping it, strongest signal and widths. The tooltip
  stays while the pointer is on the cell or on the tooltip itself, opens above
  the cell near the bottom of the window, and Escape closes it. The suggested
  channel is always the enabled channel with the lowest value on this strip.
  On a phone the strip
  fits the screen as an overview, keeping **0**, **–** and **?** on the cells,
  and a **Channel** picker chooses what the readout describes.
- **Utilization measured by the radio** sits under the strip and is a
  different reading: the radio's own measurement of how busy the channel it
  is on was, on every poll. It is not labelled with a channel number, because
  a sample from before a channel change describes the previous channel.
- **Networks as a table** lists every network the scan returned, including any
  that do not overlap the radio's channels.

A radio without a dated completed scan is listed with the reason (no scan
stored, the scan failed or has not finished, the scan has no finish time, or it
cannot be scanned). The controller keeps one scan per radio, so there is no
trend.

## Plan a channel change

1. Confirm every intended AP appears and has the AP function.
2. Separate radios by band and channel width.
3. Review current-channel reuse among APs that can hear each other.
4. Check utilization, interference, and scan timestamps, not only their values.
5. Review the scan-derived suggestion and its evidence limits.
6. Consider the physical floor plan, wall materials, transmit power, and client
   density that controller telemetry cannot infer reliably.
7. Make one approved channel change at a time in LuCI or through an audited
   device-specific OpenWrt workflow.
8. Refresh oonfeeWRT and compare client experience and new measurements after
   the change.

oonfeeWRT v0.2.0 does not include spectrum analysis or an automatic channel
change loop, and it has no radio-channel editor or Apply path. Its planner is
read-only; only the separately acknowledged RF scan can disrupt a serving
radio.

## Run an RF scan

::: danger Client disruption
An active scan can take the serving radio off-channel. Associated clients may
pause, roam, or disconnect. Do not scan a sole production AP or a wireless
backhaul radio without a recovery and timing plan.
:::

1. Open **Radios**.
2. Find a row whose scan capability is **Present** and whose radio interface is
   known.
3. Select **Scan**.
4. Verify the device and radio key in the dialog.
5. Read and accept the disruption acknowledgement.
6. Start the scan once and wait for its terminal state.

<DocScreenshot
  src="radios-details" :width="1600" :height="1000"
  alt="RF scan confirmation dialog with a client-disruption warning and acknowledgement"
  caption="Earlier layout: Confirm the device and stable radio before acknowledging possible client disruption. This capture stops at the confirmation dialog; no scan was executed."
/>

The controller persists the latest terminal scan result for each radio. It
does not build an unlimited scan archive. Record a before/after comparison
outside the controller when a long-term RF study matters.

RF scan is also available on a Monitor only device when its capability is
**Present**. Monitor only fences persistent desired/package/configuration
authority; it does not make this active observation passive. The same separate
acknowledgement is required, the serving radio can take clients off-channel,
and the scan has no intended persistent configuration change.

### Verify the result

- Confirm the terminal result belongs to the intended device and radio.
- Check its timestamp and outcome.
- Inspect the terminal outcome, BSS count, scan-derived suggestion/basis, and
  any explicit source gaps.
- Confirm clients returned and the radio resumed its expected channel.
- Review Logs if the scan failed or the AP became unreachable.

## Interpret common metrics

| Metric | What it can indicate | What it cannot establish alone |
|---|---|---|
| Channel utilization | How busy the radio reports the channel during the sample | Which transmitter caused the activity or whether user traffic was harmed |
| Interference | Controller-derived airtime not explained by its tracked TX/RX split | Complete interference spectrum or non-Wi-Fi source identity |
| Scan congestion and neighbouring networks | Which networks one scan heard on or overlapping each channel, how strong, and how wide | Hidden transmitters, non-Wi-Fi interference, how much the neighbours transmit, client-side visibility, or continuous occupancy |
| Client RSSI | Signal at the AP for a client sample | Downlink signal at the client, throughput, or roaming readiness |
| Retry-related values | Link quality when the driver exposes a trustworthy source | A complete fleet retry rate when the focused source is absent |

Correlate RF metrics with client path, traffic, latency, events, and the time of
the observation.

## Troubleshooting

| Symptom | Explanation | Action |
|---|---|---|
| Scan button is unavailable | Capability is absent/unknown, interface name is missing, or driver source is not exposed | Reprobe the device and read the capability reason; do not install unrelated packages blindly |
| Utilization or interference is unavailable | Driver/rpcd source is missing, required counters disagree, or no valid poll has completed | Focus the device workspace, wait for collection, and check source gaps |
| Scan completes with few results | Quiet environment, band/channel visibility, driver behavior, or scan limitations | Compare from another AP and time; do not infer full-spectrum cleanliness |
| Clients disconnect | Expected scan disruption or unstable radio recovery | Let the scan finish, verify radio state, review OpenWrt/controller logs, and avoid scanning that production path again |
| Channel plan looks inconsistent | Mixed widths/bands, stale samples, or one AP lacks evidence | Align the time/source coverage before comparing rows |
| Shared-PHY Preview reports duplicate or ambiguous radio targets | Stored capability data does not prove distinct UCI `wifi-device` sections | Stop before Apply, re-probe the affected device, then inspect a fresh Preview; follow the [shared-PHY recovery sequence](./wifi.md#shared-phy-radios-after-a-controller-upgrade) if ambiguity remains |

## Related guides

- [Wi-Fi, roaming, and overrides](./wifi.md)
- [Clients and topology](./clients-topology.md)
- [Dashboard and Internet health](./dashboard.md)
- [Capability and support matrix](../reference/capabilities.md)
