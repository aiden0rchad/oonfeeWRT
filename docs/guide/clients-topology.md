# Clients and topology

The Clients and Topology workspaces connect endpoint presence with the
infrastructure path used to observe it. Both preserve evidence confidence and
coverage gaps so an inferred link never looks like a measured cable.

::: info Client and topology features retained in v0.1.8
v0.1.6 introduced a clearer client summary and illustrated topology nodes,
plus a browser-local editable map. These are presentation changes: they do not
add packet capture, virtual-machine discovery, new link evidence, or router
configuration authority. Published v0.1.5 keeps its original map and inventory.
:::

<div class="write-impact"><strong>Router write impact</strong><span>Viewing, filtering, and investigating clients or topology is read-only. Optional LLDP is a separate reviewed package/configuration workflow.</span></div>

## Client Devices

The Client Devices table is scoped to managed LANs and excludes adopted
infrastructure from the client count without deleting it from inventory.

<DocScreenshot
  src="clients-inventory" :width="1600" :height="1000"
  alt="Client Devices workspace with inventory and scope, presence, and connection filters"
  caption="Start with network scope and presence filters. The result count applies to the complete filtered inventory, not just the visible page."
/>

### Use the filters

Filters operate on the complete matching result before pagination:

- network scope (**This network**, **Upstream**, **Unknown**, or all);
- presence (**Online**, **Offline**, or all);
- connection evidence (**Wireless**, **Unknown**, or all);
- band of the current association (**2.4 GHz**, **5 GHz**, **6 GHz**, or **No current band**);
- inferred type (**Likely phone**, **Likely computer**, **Likely speaker** and so on, or **Unknown**, which gathers every reason there is no guess; each row and the client panel say which).

Applied filters appear as chips above the table (a new visit starts with **Network: local** and **Presence: online**): press a chip's × to remove it or **Add filter** to change one, and the choice stays in the page address, so a reload or the back button returns to the same list. The **Columns** button in the table toolbar shows, hides and reorders columns, and this browser remembers the choice; on a phone the chips become one **Filter** button and the table becomes two-line rows.

The current table does not claim that an endpoint is wired merely because no
managed AP reports it, and v0.1.8 has no client text-search or source-coverage
filter.

The count above the table is the filtered total, not merely the number of rows
on the current page.

The inventory summary makes the scopes explicit: **Matching clients** spans
all pages under the current filters, while **On this page** and **Signal
readings** describe only the loaded page. Changing a filter resets pagination.
A delayed response for a previous page or filter is not shown under the new
selection. The client workspace remains a paginated table. Devices, the
infrastructure inventory, is a separate single table with its own search and
status filter; it has no Cards or List switch.

Client illustrations in the name column are generic identity aids. They do not
prove that an endpoint is a laptop, phone, virtual machine, manufacturer, or
operating system. Names and vendor hints are not authentication.

### Read the inferred type

::: info Unreleased after v0.1.8
The Inferred type column and its client-panel evidence are new after v0.1.8.
:::

The **Inferred type** column is a guess at what kind of device a client is,
and reads as one: "Likely phone, by name" or "Likely speaker, by vendor". The
client panel's Identity section repeats it with the full evidence.

- **By name**: the name the client reported matched a hostname rule, such as
  `name contains "iphone"`. Anyone can name a device anything.
- **By vendor**: the client's MAC prefix is registered to one of a small,
  curated set of IEEE registrants chosen because what they register is mostly
  one kind of device. Some are component suppliers (Espressif's Wi-Fi chips
  are in many smart-home devices), so a vendor's part can sit in something
  else.
- **Unknown**: no guess, with the reason. A locally administered MAC, which
  is what a randomised (private) address is, is never looked up by vendor, so
  a phone that sends no recognisable name stays unknown. A name and a vendor
  that disagree also give unknown, never one of the two.

A name with an accessory word ("iPad-Charger", "TV-Backlight") names the
accessory, not the device, unless a device word comes after the last
accessory word: "Wall-Mount-IPCam" is still read as a camera. Otherwise the
name is not used and the client panel says so, naming the last accessory
word; the MAC prefix then decides alone, which on a randomised MAC means
unknown. A model name that happens to carry such a word ("IPCam-Light-Pro")
is set aside too: unknown is the safe side of a guess. A smart-home name is
the exception, because a plug or a bulb on the network is the smart-home
device itself ("shelly-plug").

The type is worked out on each read from the stored name and MAC, so renaming a
device changes it on the next refresh. Policy, scope and blocking never use
it, and the dashboard's client counts ignore it. On the Clients page the
**Inferred type** filter narrows the list, its total and the other filters'
counts like any other filter. Sorting by the column puts unknown last in
either direction.

### Read presence carefully

Presence is based on fresh fleet evidence, not on the fact that a MAC once
appeared in inventory. A historical neighbour or stale station entry must not
keep a client “online” after its live evidence expires.

Possible explanations for a missing or partial row include:

- the responsible device is offline or has not completed a poll;
- the client is outside the managed network scope;
- station or neighbour evidence is stale;
- AP attribution is incomplete;
- the client uses a randomized MAC and has a second inventory identity;
- the source is unavailable on this hardware/driver.

### Scope is also a policy safety boundary

**This network** means the controller has evidence that a client is local to
the managed Gateway. **Upstream** and **Unknown** clients can remain useful for
inventory and topology.

If no gateway is adopted, for example because the router does not run OpenWrt,
or if every adopted gateway has reported its networks and none of them, WAN
included, is the network the access point is on, that access point reaches the
router through its LAN, so the interface with its default route is not an
upstream side. A client that has joined an adopted access point then counts as **This network**. A host known only as a neighbour
on the network with that route is **Unknown**: it may be a wired client or the
router itself. A 4-address (WDS) link is not a client. If you adopt a gateway
later, a client already labelled **This network** keeps that label until its
address changes, even where the gateway places it elsewhere.

Inventory scope alone cannot authorize exact-MAC firewall sets, direct-MAC
Secure rules, block intent, or fixed IPv4 intent. A **This network** label that
comes from joining an access point is not stored as a source observation, so it
does not count even if that access point is later adopted as the Gateway.

Schema 23 preserves source-relative client observations by `(device_id, MAC)`.
MAC policy requires a stored **local** observation from the currently adopted
Managed Gateway. A Monitor-only AP, Switch, or routed device neither satisfies
nor contaminates that proof, including after it is un-adopted; its clients stay
visible for observation. Portable restore deliberately clears source-relative
observations, and authorization rejects stale or implausibly future-dated
evidence. If the managed Gateway has not observed the client successfully—
commonly just after an upgrade or portable restore—use a managed network/zone
or explicit IPv4 scope, or wait for a successful Gateway poll.

## Open Client Observability

Select a client row to open the joined investigation workspace. It keeps a
shared time cursor across the evidence it can correlate, including:

- current identity and presence;
- network and AP/path attribution;
- client, AP, and site health context;
- an event spine around the selected time;
- wireless/traffic metrics and accessible tables when present;
- explicit source and freshness gaps.

Use the same time cursor when comparing a client symptom with AP load, radio
quality, WAN health, and events. Correlation by time is more reliable than
comparing each screen's latest value after the incident has passed.

<DocScreenshot
  src="client-observability" :width="1600" :height="1000"
  alt="Client Observability workspace with a shared investigation time cursor"
  caption="Move the shared cursor to investigate one moment across client, path, and event evidence. Empty panes or metrics remain evidence limits, not proof that nothing happened."
/>

### A client investigation sequence

1. Confirm the client identity, including MAC randomization possibility.
2. Check whether presence is current and which source asserted it.
3. Identify the managed network and AP/device attribution.
4. Move the shared cursor to the reported incident time.
5. Correlate signal/traffic data with AP/device and site health.
6. Read events immediately before and after the change.
7. Open Topology at the same time when the infrastructure path may have moved.
8. Record unavailable evidence as a limitation in the conclusion.

## Current topology

Open **Topology** to view nodes and active link intervals. Sources can include:

- client wireless associations;
- bridge forwarding-database observations;
- neighbour data;
- default-route/uplink evidence;
- optional LLDP.

Each edge includes a confidence and medium. Confidence describes the evidence,
not the importance of the device.

<DocScreenshot
  src="topology-current" :width="1600" :height="1000"
  alt="Topology workspace in Current mode with infrastructure placement and evidence controls"
  caption="Current topology shows supported placement with its confidence and source coverage. An unplaced node is still part of inventory; the controller is not inventing an attachment for it."
/>

For the Internet edge, the selector introduced in v0.1.3 chooses the unique usable lowest-metric IPv4
default in the installed main table and maps it to one active OpenWrt logical
interface. The edge's port is the runtime kernel device, such as
`pppoe-wan`; expanded evidence can also show the different logical interface,
such as `wan`. These are two names for one proved uplink, not duplicate edges.

The same mapping decides whether a neighbour address is **Upstream**. If route
or logical-interface evidence is unavailable or ambiguous, oonfeeWRT preserves
the last proved network cache but reports the current source failure instead
of reclassifying from interface names.

### How v0.1.4 projects a multi-hop wired path

Bridge FDB entries describe where a MAC was seen, not necessarily where its
device is plugged in. For example, a Gateway can see an AP's downstream client
MAC through the AP-facing port while the AP reports the client's direct
placement. Drawing both observations as direct attachments would put one client
under two managed devices.

The current view therefore applies a source-aware presentation projection:

1. FDB, STP port mapping, and LLDP identify when an FDB row may be transit
   evidence through a physical link to another managed device.
2. A matching direct association, LLDP, or physical FDB placement can suppress
   that redundant candidate only while the complete managed-device path and
   every source needed to prove it are fresh.
3. The same rule follows more than one managed hop, so a client behind an AP
   and downstream switch is not also drawn directly under each upstream node.
4. The candidate interval is not deleted or rewritten. Historical mode retains
   the raw interval and evidence that the controller actually observed.
5. If the direct placement closes or any required source becomes stale, fails,
   or is ambiguous, the possible transit candidate becomes visible again. The
   graph exposes uncertainty instead of extending an old proof.

A clean physical FDB-only placement is labelled **inferred**, not measured.
Stock BusyBox `brctl showmacs` often cannot report VLAN identity; v0.1.4 records
that fact as neutral `vlan_available=false` metadata rather than adding a
warning to every otherwise clean edge. Missing port mapping, unknown medium,
competing parents, or conflicting identities still remain explicit gaps or
ambiguities.

### Filter and inspect

Use the controls to filter by:

- confidence;
- medium;
- VLAN;
- current versus historical mode;
- selected historical time/range.

Zoom changes the visual workspace only. The accessible topology details and
complete interval table preserve the underlying information for keyboard and
screen-reader use.

Select a node to open its identity or device workspace. For exact edge source,
time range, confidence, port, and ambiguity evidence, use the **Accessible
topology details** table and expand its **Evidence** cell. When duplicate names
exist, use the stable device/node identity rather than the label alone.

## Arrange the map

1. Open **Topology** and choose **Current** or **History**.
2. Select **Arrange layout**. Drag a node to move its drawing. Selecting it
   outside arrangement mode still opens its details.
3. For keyboard control, focus a node and use the arrow keys. Hold **Shift** for
   a smaller step. Alternatively choose **Node to arrange** and use the four
   labeled direction buttons below it.
4. Press **Escape** to cancel an unfinished drag. Each completed move is saved
   on the controller; **Done arranging** returns to inspection.
5. Use **Reset shared layout** to clear the arrangement of the selected mode
   for everyone on this site and restore the automatic placement.

There is one arrangement per site for Current and one for History, shared by
every account and browser. Viewers see it; arranging and resetting need an
Operator, Admin or Owner. It is stored in the controller database, so it
travels with a controller backup. It is never written to a router. The
controller keeps at most 2,000 positioned nodes per mode, node identifiers of
1 to 512 UTF-16 code units, coordinates from 0 to 20,000 map pixels and
1,000,000 bytes of stored positions (UTF-8, as the controller writes them):
the same limits the screen applies.

**Two people arranging at once.** Every save names the revision of the layout
it was made from, and one browser sends its own moves one at a time, each from
the revision its own previous save returned, never from a layout someone else
saved meanwhile. When someone else saved in between, the controller refuses
the save and nothing is written; the screen redraws their layout and says,
just below the toolbar, that your move (or reset) was not saved, who saved
theirs and when. Make the move again on top of theirs. A move only changes the
node moved: positions of nodes your view does not show (another history range,
a collapsed group) stay as others left them. When a save gets no answer, the
screen says it may not have been saved and reads the shared layout again: the
map then shows the layout as the controller has it now or, if that read fails
too, the last layout the controller confirmed, and the notice says which.

**Moving a browser's arrangement over.** Earlier releases kept a separate
arrangement in each browser. When an Operator, Admin or Owner opens Topology in
such a browser, a notice offers it: **Replace shared layout** makes it the
shared arrangement (which changes the map for everyone), **Remove it from this
browser** discards it. Nothing is moved without that choice, even when the site
has no shared arrangement yet: the browser copy never recorded which controller
it was made for, so it may belong to another controller once reached at the
same address. Arranging waits until the controller confirms the move.
Arrangements made for the older, larger node sizes are moved over at the same
centres. The browser copy is removed only once the controller confirms the
save, and only if no other tab changed it meanwhile; entries that could not be
moved stay in the browser. A browser holding copies from both older releases
offers the newer one first and keeps the older one until it is offered in turn.
A viewer's browser copy is left alone.

Filters hide evidence without inventing a new placement. New nodes receive an
automatic position; removed nodes are ignored. A saved position is not used
while its node is unplaced, but it stays saved and applies again once the node
is placed. Unplaced nodes stay in their separate lane, even while arranging.
Moving a node cannot make an inferred link
measured, reconnect an offline client, or create a cable or VM relationship.

The confidence legend, source details, interval table, and expired last-known
placements remain available alongside the graphics. Node status and attachment
evidence answer different questions: an online device can still be unplaced.

## Pin where a node connects

::: info Unreleased after v0.1.8
Operator pins on the topology map are new after v0.1.8.
:::

A pin is an operator stating where a device or client connects, for a placement
the routers cannot report (an unmanaged switch, a port without LLDP). It is a
statement, not a measurement, and the controller treats it as one:

- **Its own evidence kind.** The pinned link carries evidence kind `manual`,
  source `operator_pin`, with who pinned it and when, and confidence
  **Pinned by operator**. That confidence sits outside the measured, inferred
  and ambiguous order of observed evidence: a pinned link is never counted or
  drawn as measured. It is drawn with its own dash-dot line and an italic
  "pinned" label, and its table row has no "last seen" age.
- **Precedence.** On the current map, a pin decides its node's parent over every
  observed placement of that node, whatever their confidence. Where routers
  report the pinned node above its own pinned parent, that report is set aside,
  never the pin, and listed. The observed placements are not discarded: the
  **Where it connects** section says under **Routers report** whether they
  currently show the same connection, the same device without a port, a
  different one (each listed, with any that agree), or nothing. A placement
  that no router has reported in the last 31 minutes (its sources stopped
  answering, or answer without it) is listed as last reported, never as what
  the routers report now, and never as a dispute. Where a chain of reports
  would put the pinned node above its own pinned parent, a link in it that is
  only last reported is set aside first, and that chain is not called a dispute.
- **Contradictions are said, not hidden.** When a router reports the node on
  another parent or another port, the pinned link turns amber and reads
  "pinned, disputed", the node's description says so, and a notice at the top
  names the pin and what the routers report instead, with its confidence.
  Neither side is quietly trusted: check the cabling (or, for a wireless
  client, where it is associated), then keep or remove the pin. An observation
  that names no port does not contradict a pinned port; the port stays the
  pin's alone.
- **No measurement beside it.** A pinned client shows no signal reading on its
  link, and a device counts pinned clients apart ("3 clients (1 pinned)").
- **Current map only.** Pins are never written into the observed intervals.
  History, reports, alerts and client paths keep only what routers reported.
- **Audited.** Every pin, re-pin and removal is an audit event
  (`topology_pin.set`, `topology_pin.remove`) naming the account that made it.
- **Never sent to a router.** A pin changes only the drawing.

To pin, open a device or client panel, or any link's panel, on the current map
and use **Where it connects**: choose an adopted device under **Connects to**,
optionally a **Port (optional)** of up to 32 characters, and select **Pin
here**. Everyone on the site sees the pin. The confirmation appears once the
map, read again after the change, draws it; if that read fails, the panel says
the change was made, that the view still shows the earlier placement, and
offers **Refresh map**. **Remove pin** deletes it, and its confirmation appears
once the map read after the removal draws what the routers report. A removal
names the pin as it was read: if someone re-pinned it since, nothing is
removed and the screen says so. Pinning from a link's panel asks routers for
nothing; a device's own panel, as anywhere, asks its router for fresher
statistics while open. A device under **Not currently placed** has a **Pin**
button beside it (**View connection** for a viewer), which opens only **Where it
connects** and asks routers for nothing; closing it returns to that button. A
client that no router currently places is not on the map: open it on
**Clients** and select **Show on topology map**, which opens its panel (marked
**Not currently placed**) with the same form. While the controller looks the
client up the panel stays open; if the lookup fails it says so there and offers
**Retry**, and it closes only when the controller holds no such client. Pinning
needs an
Operator, Admin or Owner; a viewer sees pins but not the form. The parent must
be an adopted device, the child an adopted device or a client the controller
has recorded, a node cannot be pinned under itself or under a node it already
parents through other pins, and a site keeps at most 1,000 pins.

A stale pin can hide a real change: if a device is moved and the routers can
report the new place, the screen shows the dispute; if they cannot, the pin
keeps drawing the old place. Review pins after recabling.

## Draw the rack

::: info Unreleased after v0.1.8
The shared rack drawing below is new after v0.1.8.
:::

**Rack** in the topology toolbar shows the site's physical rack: the devices in
it, by slot, and the current map's links between them. The controller cannot
detect where a device sits, so every position and height is typed in by an
operator, and the drawing says so: the heading line names who last saved the
rack and when, each slot shows its span with the word "entered", and the legend
calls a slot "position and height entered by an operator, not detected".
**Slots as entered** under the drawing lists the same slots as text, with full
names; selecting one opens the device's panel, as on the map. Everyone on the
site sees the same rack, also when the map has no device left. The rack is read
again with the map and on **Refresh**; an open form keeps what was typed.

- **Links keep their confidence.** A link between two devices in the rack is
  drawn in the cable channel to the right of the rack with the map's line
  style: solid for measured, dashed for inferred, dotted (with an amber port
  name) for ambiguous, dash-dot for a pin, amber for a disputed pin. The lines
  are schematic: they show which devices are linked, not where a cable runs
  (the note above the drawing says so). The port name sits above its line at
  the parent device, or `?` when the link names no port; a name too long for
  the room is shortened there and given in full in the lists. A device with more
  links than its height can label has its port names in the lists only.
  Opening a link, in the drawing or in **Links in the rack**, opens the same
  link panel as the map, with its evidence; **Previous** and **Next** follow
  the rack's lists, and closing the panel returns to the row it was opened from.
- **Links leaving the rack** (to an adopted device outside it, or the internet)
  are listed under the drawing, with their confidence, and not drawn. Links to
  clients, and to an address the controller could not tie to one device, stay
  on the map and in the table.
- **A device that is no longer adopted** keeps its slot, hatched, with the name
  it had when the rack was last saved (at most 64 characters) and "no longer
  adopted", and no links: the map no longer has the device. The same holds for
  a device the map still shows only because a pin names it. Its slot can be
  moved or removed in the editor, but while the device is not adopted a removed
  slot cannot be added back, and no slot can be added for it.
- **Current map only.** The rack is drawn on the current map; **History** is
  unavailable while it is shown.

To enter or change the rack, an Operator, Admin or Owner selects **Enter a
rack** or **Edit rack**, types the rack's name and height in U, and adds each
device with its lowest U (U1 is the bottom) and its slot height in U. A new row
starts with both numbers blank: nothing is filled in for you. The form refuses,
before anything is sent, a slot that overlaps another, one that goes past the
top of the rack or below U1, and a device in two slots; the problem is written
under the row it is about, beside the fields it concerns, and the drawing
outlines the slots in question in amber while the form is open; a link that
touches such a slot, or a slot whose numbers are not yet complete or that lies
past the top, is listed under **Links in the rack** but not drawn until the
problem is fixed. While a problem is shown, **Save rack** is unavailable and
**Review problems** moves to the first field with one. The
controller applies the same rules, and refuses a rack name sent as text it would
have to rewrite. **Save rack** changes the drawing for everyone; the form is
locked until the controller answers. If the answer is lost (including a gateway
timeout), the rack is read again, and the newest rack known decides what the
form says: saved, not saved, or replaced by someone else's.
If someone else saved the rack
after the form was opened, nothing is saved and the form and drawing keep what
was typed: **Cancel** shows their rack, and saving again replaces it. **Remove
rack…** asks first. Every save and removal is an audit event
(`topology_rack.save`, `topology_rack.remove`) naming the account and the rack
before and after. Nothing is sent to a router.

### Check cables

::: info Unreleased after v0.1.8
The rack's Check cables view is new after v0.1.8.
:::

**Check cables** above the rack drawing is off each time the rack is opened,
for every account; the choice is not remembered. While it is off the
controller works nothing out and the screen shows nothing of it. Turned on, the
rack is read again with the check, shown for the saved rack only (not while the
form is open). It is worked out again whenever the map is read again and when
its oldest reading stops being current (counted from when the check was asked
for). If the map then draws a link between racked devices differently from
what was checked, or a link the check never saw, nothing is shown until the
cables are checked again. If the map is being read at that moment, the check
waits a second and asks again, up to four times.

It is advice, never an observation: it sits in a dashed box marked "Advice, not
observed" below the drawing (first on a phone). It lists each **measured** cable
between two devices in the rack whose parent port shows a fault at its last
read (half duplex, a speed below the expected one, or a firing flapping rule),
with the faults. A check the reading could not make (no duplex or speed, no
expected speed, port rules unread) is listed under **Checks the last reading
could not make**; such a cable is not called clean.

A cable is judged only when the parent's latest LLDP read, within the last 31
minutes, saw it on that port; no other link that LLDP read or a measured link
names that port; and the parent's last complete, current DSA port read lists
the port. Every other link between racked devices is listed under **Links not
judged** with why: inferred, ambiguous or pinned links are never used.

For a faulty cable, a **suggested move** to another port of the same device is
listed under **Suggested moves** and, on a wide screen, drawn in the rack as a
separate violet long-dashed line in a lane of its own, with a hollow end dot and
the label "suggested: *port*"; it never takes an observed link's style. One that
cannot be labelled in full, or whose ends find no room on a device below the
observed ends, and every move on a phone (where the drawing scrolls
and a label could sit off screen), is listed only. Observed links never move to
make room: while the check stays on, the room the drawn moves took is kept, so a
recheck that briefly withholds them leaves every observed line where it was. A
move is suggested only when all of these hold for the other port:

- **The same bridge, one that filters no VLAN.** netifd's status of the bridge
  (`network.device status`, its `bridge-attributes` and `bridge-vlans`), which
  the poll already reads, says VLAN filtering is off and no VLAN is configured,
  so no port in it is set apart by VLAN. That is what netifd is configured to
  apply, not a reading of the switch, and the screen says "configured, not
  observed". On a bridge that filters VLANs no move is suggested: netifd's
  status leaves out VLANs set on a port's own device section and those added
  while it runs, so two ports with equal entries may still differ. Membership
  is also unknown on swconfig switches, for a port in no bridge, when the
  status was not read on the last poll or lacks the bridge, its members or its
  filtering setting, when netifd does not report the port as up (it prints a
  port's 802.1X setting only then), when an 802.1q device sits on the port
  itself (by LuCI's reported parent; a VLAN device whose parent LuCI does not
  report may sit on any port, so it makes every port unknown) or 802.1X is set on it, when
  netifd's member list is not a list of names, and
  when a port is listed twice in one VLAN; the faulty cable then says why.
- **Nothing says the port is in use.** The bridge's whole forwarding table was
  read on every topology cycle of the last 24 hours: the bridge list and both
  reads of every bridge in it answered, every address sat on a named port, and
  no cycle was missed or failed. No move is suggested until such a run is 24
  hours old, so none in the first day after the controller starts or after a
  cycle that broke the run (the run is held in memory only). None of those
  reads placed an address on this port; no bridge's read and no stored link
  holds a wired address on a port it could not name; the latest LLDP read names
  no neighbour on the port; no current, pinned or last-24-hour link names the
  port (the device's own Internet uplink counts as a link on its port); the
  last 24 hours of the device's links could be read; and its port rules could
  be read and judged. The port reading and the VLAN reading must come from the
  same held poll and name the same bridge.
- **Switched on with no link.** The current device list gives the port
  `IFF_UP` and no carrier, the newest completed five-minute link record agrees
  and is still current, no link change was seen in the last hour, and no
  carrier was recorded on it in the last 24 hours (by a link record, a record
  straddling either end counting, or by a held port read); it is neither the
  WAN nor the upstream port, no port rule is firing on it, and the owner has
  not marked it to stay empty. The suggestion shows the time of the port read
  behind it and lapses when that link record or the port read stops being
  current. Two faulty cables never get the same port: the second says which
  suggestion already goes there.

Otherwise the cable is listed under **Port faults with no suggested move**, with
why: its port's VLANs are not known (and what was missing), whether the other
ports are in use cannot be told, no free-looking port has exactly its VLANs, the
only free-looking ports are switched off or in another bridge (a move would
need a setting), or none looks free. Stock interfaces cannot prove a port is
free: a cable to a switched-off device reads the same as an empty socket, so
look at the port before moving a cable. Nothing is saved, audited or sent to a
router.

## WireGuard tunnels

::: info Unreleased after v0.1.8
WireGuard tunnel links on the current topology map are new after v0.1.8.
:::

On the current map, each WireGuard peer of a router whose read is current is a
tunnel, listed under **WireGuard tunnels** below the map or table. The reads are
the router's own WireGuard state (`/usr/bin/wg show all endpoints`,
`/usr/bin/wg show all allowed-ips` and `/usr/bin/wg show all public-key`,
beside the Phase 33 peer reads, about every 5 minutes, through stock rpcd);
opening the map reads no router.

A tunnel is configuration and runtime state, not a measured connection. It is
never part of the tree, never moves a node, never counts as placement
evidence, and a handshake is not proof that it carries traffic. It is drawn as
a neutral grey long-dashed route beside the tree, labelled with the router's
WireGuard interface, and only between two ends that are both on the map. A
router's unresolved peers are one dotted stub ending in a leaf.

The controller names the far end only by evidence it can show, and every clue
is listed in the tunnel's panel:

- **Another adopted router**, only by key: the peer's public key is the own
  public key of one of that router's WireGuard interfaces (read by
  `wg show all public-key` in that router's current read), and of no other
  router's interface. The endpoint, an allowed IP at that interface's address
  and the far router listing this router's own key back are shown as further
  evidence when they hold, but none is needed and none alone names a router:
  an endpoint behind NAT is the NAT box's address, and default tunnel subnets
  repeat across unrelated tunnels. A peer whose endpoint or allowed IP points
  at an adopted router but whose key is not one of its keys stays unresolved
  with that reason (it may be a host behind the router, or an old
  configuration), and so does one whose key two routers hold, or this
  router's own key. A router's own keys from its last successful own-key
  read, within the last 25 minutes, still count against a match by the same
  key while its current read lacks them (paused, failed, or the key read
  refused), so losing one of two holders names no one.
- **Never a LAN host.** When no router clue points anywhere, the endpoint is
  in exactly one of the router's own LAN subnets and no other router holds it,
  the peer completed a handshake within 5 minutes of the read, and the
  router's own neighbour table, read completely in the last 25 minutes, has
  exactly one REACHABLE entry at that address on that subnet's interface (not
  DELAY or PROBE, nor STALE), the panel shows that host as evidence, but the
  peer stays **Unresolved**: the entry names the host that held the address at
  that moment, and no read binds a peer's key to a host (an address handed to
  another host in between, or a relay on the LAN, would be named instead).
  The key only rules out the routers whose keys were read; the panel says how
  many were not. Static entries (`/etc/ethers`, permanent ARP), host hints and
  DHCP leases only give the host its name. A failed poll drops the table.

For a peer whose key matches no router, some clues veto an address match
however many others agree: an endpoint two routers hold, an endpoint of a
router that runs no WireGuard (a host behind it), a link-local endpoint, the
router's own address, or a tunnel address that a router whose read is not
current (a paused one included) also holds. None of these can name the peer:
only a key does.

Such a tunnel has confidence **inferred**. Anything else stays a leaf marked
**Unresolved**, with the reason. No tunnel is drawn to an end the evidence
does not name.

A router whose WireGuard cannot be read is listed with why (no `wg` installed,
an access list that does not grant the reads, a failed or old read). A router
on the access list from before the endpoint and allowed-IP reads were added
still shows its peers in its WireGuard tab, but its tunnels are not drawn until
the acknowledged ACL refresh adds them. A router on the list from before the
own-key read was added (Phase 41) has its tunnels drawn, but no other router's
peer can be named as it, and the list says so until the refresh. Tunnels are
not shown in historical mode.

## Historical topology

Historical mode answers **what links did the controller have evidence for at a
given time?** It does not reconstruct packets or invent missing intervals.

Choose a preset or custom range. The view uses interval semantics: a link is
present when its evidence interval overlaps the selected time. A last-known
placement may be shown separately from a currently supported link.

<DocScreenshot
  src="topology-history" :width="1600" :height="1000"
  alt="Topology workspace in History mode with retained interval and time controls"
  caption="History, scrolled to the time selector and graph at 75% map zoom. Missing intervals stay missing; historical placement is not reconstructed from today's graph."
/>

Topology history is retained for 31 days. A request near or beyond that bound
can be marked retention-truncated. Export or record incident evidence before
the window expires when it must be kept longer.

## Evidence coverage and LLDP

The coverage indicator accounts for every adopted device relevant to the
current request. One device with stale/unreadable topology sources makes the
fleet view incomplete; oonfeeWRT does not hide that by drawing only the easier
links.

LLDP can strengthen direct infrastructure adjacency evidence. It remains
optional because enabling it may install the official OpenWrt `lldpd` package
and configure physical interfaces. Review the exact package and interface
plans on the device page, and retain the rollback ledger.

LLDP can also establish which managed peer is on an FDB-observing physical
port, which helps the current-view projection recognize transit evidence. It
does not replace client association, FDB, neighbour, STP, or route evidence;
each source answers a different question and must still be fresh.

## Troubleshooting clients

| Symptom | Likely explanation | Action |
|---|---|---|
| Client missing from current list | Presence expired, device poll failed, client out of scope, or randomized identity | Clear filters, check source coverage/device state, and compare MAC/hostname evidence |
| Wireless client attributed to wrong AP | Stale station data or simultaneous/ambiguous evidence | Check timestamp and association history; wait for fresh evidence rather than editing inventory |
| Wired neighbour appears on uplink | It is on the subnet carrying the default route, not a managed LAN client | Review network scoping and topology source; do not count it as a client merely because ARP saw it |
| Metrics are blank | Focused source has not flushed or hardware does not expose it | Leave the client/device view focused through the next collection/rollup and read the source note |

## Troubleshooting topology

| Symptom | Likely explanation | Action |
|---|---|---|
| No edge between known devices | No shared fresh source proves adjacency | Inspect coverage gaps; add LLDP only if its footprint is justified |
| Edge confidence is lower than expected | Inference comes from FDB/neighbour/association rather than direct LLDP | Expand the edge's Evidence cell in the accessible table and base the conclusion on the named source |
| Client or device appears directly below multiple managed parents | Required direct-path, physical-port, or source-freshness proof is missing or ambiguous, so a possible transit observation cannot be hidden safely | Expand every candidate edge and source gap; wait for a complete fresh topology cycle, and use LLDP only if stronger adjacency evidence justifies its package/configuration footprint |
| An upstream candidate reappears after previously disappearing | The direct placement closed, or one source in the multi-hop proof became stale, failed, or ambiguous | Treat the reappearing edge as uncertainty rather than a move until fresh evidence establishes one placement |
| FDB edge says inferred but has no VLAN warning | Clean FDB-only evidence supports placement, while stock BusyBox did not report VLAN provenance | Read `vlan_available` in Evidence; do not promote the edge to measured or invent a VLAN, but do not treat absent provenance alone as a broken source |
| Historical device is unplaced | Device existed but no edge interval supports placement at that time | Use last-known placement as context, not as a historical fact |
| History ends early | 31-day retention bound or missing collection interval | Read the truncation/gap notice and preserve future incidents earlier |
| Duplicate node names | Devices share display names or defaults | Rename controller display identities and use stable IDs during review |
| Internet edge is missing | No current main-table IPv4 default, equal-metric distinct defaults, multipath/ECMP, failed composite source, or no unique logical-interface mapping | Expand source coverage, correct the route or interface evidence, and wait for the next network/topology cycle; do not infer an edge from a `wan` name |
| Uplink port says `pppoe-wan` while the network says `wan` | Topology displays the proved kernel counter device and evidence retains the logical OpenWrt interface | Treat them as one mapped uplink and use `pppoe-wan` when checking runtime counters |
| "A pin disagrees with what the routers report" | An operator pinned the node to one parent or port and a router currently reports it on another | Open the pinned link, compare the connection listed under **Routers report** with the cabling, then remove the pin or correct the cabling; the pin stays drawn as stated until then |
| Your arrangement move "was not saved" | Someone else saved the shared layout after your map was read | Their layout is now shown; make the move again on top of it |
| A rack slot says "no longer adopted" | The device was removed from the controller after the rack was saved | If it has left the rack, remove its slot in the editor; if it is still there, adopt it again and, while its slot is kept, the slot draws it as adopted |
| A device in the rack has no link drawn | The map has no current link between it and another device in the rack; its links leave the rack or go to clients | Read **Links leaving the rack** and the map; the rack draws only what the map has |

## Related guides

- [Discovery, adoption, and devices](./devices.md)
- [Radios and channel planning](./radios.md)
- [Telemetry and retention](../concepts/data-retention.md)
- [Logs and diagnostics](./logs-diagnostics.md)

## Sticky clients and the signal matrix

::: info Unreleased after v0.1.8
The signal matrix and sticky-client inference, including the Owner threshold
setting below, are new after v0.1.8.
:::

Open **Settings → Wireless** for **Signal matrix** and the **Sticky-client
threshold**. The matrix shows each access point's current associated clients
and its last stored signal readings within 24 hours. A missing cell means
no report, not that the client is out of range. Stored signal averages come
from focused polls, so unwatched periods can have gaps.

An Owner can enable detection with recent password confirmation, setting RSSI
from −95 to −50 dBm and dwell from 5 to 240 minutes; it starts off. **Clients**
then shows inferred sticky verdicts. A flag needs consecutive weak readings
and a candidate in the last usable same-SSID neighbour list that has not been
ruled out as weak. A candidate need not have heard the client, so this does
not prove it is a better AP. Gaps remain unknown. The feature reads existing
observations and never steers or disconnects a client.
