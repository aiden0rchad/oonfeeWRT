package collector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/meshlink"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/observability"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// Tier is how hard we are polling one device.
type Tier string

const (
	// Baseline runs always, at ~60 s: reachability, firmware, and the few
	// series that need unbroken history. DEVICE-BUDGET §4.2.
	Baseline Tier = "baseline"

	// Focused runs only while a UI screen showing this device is open, at
	// ~5–10 s. Nobody watches the Radios page at 3 a.m.
	Focused Tier = "focused"
)

// RouterClock is a recent comparison between a router's UTC clock and the
// controller clock. ObservedAt is controller Unix milliseconds; OffsetSeconds
// is router minus controller. The collector exposes only live observations.
type RouterClock struct {
	DeviceID      int64 `json:"device_id"`
	ObservedAt    int64 `json:"observed_at"`
	OffsetSeconds int64 `json:"offset_seconds"`
}

// Snapshot is one completed poll of one device.
//
// Every field that could be absent says so explicitly rather than defaulting to
// a zero that reads like data. That is not fastidiousness: a helper that
// returned nothing on a failed call, whose caller then treated it as an empty
// result, is exactly how this project once reported a two-minute outage that
// had not happened.
type Snapshot struct {
	DeviceID int64
	MAC      string
	Name     string
	Tier     Tier
	At       time.Time
	Duration time.Duration
	// AnsweredBy is the controller's clock when the poll's batch returned:
	// every reading in it (system.info's uptime included) was taken no later.
	// Unlike At+Duration it includes the time spent preparing the batch.
	// Zero when the batch never returned.
	AnsweredBy time.Time

	// RouterUnixTime is the optional UTC epoch returned by luci.getUnixtime (or
	// luci.getLocaltime on older OpenWrt). RouterClockAt is the controller-side
	// midpoint of the batched request, avoiding timezone-adjusted
	// system.info.localtime and bounding network-delay error.
	RouterUnixTime *int64
	RouterClockAt  time.Time

	clockMethod        string
	clockMethodMissing string
	clockUnavailable   bool
	clockAttempted     bool
	clockAttemptOK     bool

	// busyDuration excludes deliberate call pacing only for adaptive backoff.
	// Duration above remains the complete externally visible diagnostic.
	busyDuration      time.Duration
	busyDurationKnown bool
	// pacedWait is the deliberate wait asked for in the batch (the gateway
	// WAN probe's ping spacing) and completedWait the part of it whose call
	// decoded; PollRoundTrip takes them out.
	pacedWait     time.Duration
	completedWait time.Duration
	// replied is set when the router returned the poll's batch, whatever each
	// call inside it said. Outcome reads it.
	replied bool

	// Err is set when the poll as a whole failed — unreachable, not logged in,
	// transport error. Every other field is then meaningless.
	Err error

	// WANOnly marks a lightweight snapshot containing a gateway probe and no
	// full-poll state. LogOnly may be true on the same batched request. Consumers
	// must use only the explicitly marked auxiliary payloads: repeating cached
	// uptime, load, clients, or topology at this cadence would turn old values
	// into new measurements.
	WANOnly bool
	// LogOnly marks a lightweight snapshot containing a router-log page and no
	// full-poll state. It keeps the one-minute continuity cursor independent of a
	// deliberately slower full baseline.
	LogOnly bool

	// Degraded lists calls that failed inside an otherwise successful poll. A
	// snapshot with entries here is partial, not bad: one denied or unsupported
	// method must not discard the rest of the poll, and must not be mistaken
	// for a zero reading either.
	Degraded []Degradation

	Board *Board
	Hosts []Host

	// Ifaces is the radio list this poll discovered, when it asked. The NEXT
	// poll uses it: the list decides which calls go in the batch, and the batch
	// is already built by the time the answer arrives.
	Ifaces      []string
	IfacesFresh bool

	// IfaceModes is each wireless interface's CONFIGURED mode — "ap", "mesh",
	// "sta" — read on the same slow cadence as the list itself.
	//
	// It exists because "which interfaces exist" is not "which interfaces have
	// clients". An 802.11s mesh point is a wireless interface like any other,
	// and `iwinfo assoclist` on one returns its PEERS: other access points. Ask
	// it without checking the mode and the controller reports the backhaul as
	// connected users — infrastructure in a list captioned "your devices",
	// which is the same complaint scoping fixed for upstream neighbours.
	//
	// An interface missing from this map is treated as an AP, which is what the
	// controller did before the map existed. Deciding the other way would let a
	// denied call silently stop counting real clients.
	IfaceModes map[string]string

	// IfaceSections maps an interface name to the UCI wifi-iface section that
	// created it, on the same slow cadence. Optional per interface: the device
	// does not always report one, and an interface without a section is
	// attributed to the DEVICE rather than guessed at — the site model permits
	// one mesh id on two bands, so a guess would be wrong exactly where it
	// would matter most.
	IfaceSections map[string]string

	// IfaceRadios maps runtime interfaces to stable UCI wifi-device keys. It is
	// selectively decoded; plaintext wireless credentials never enter this map.
	IfaceRadios map[string]string

	// WirelessRoaming is each wifi-iface's 802.11r/k/v options as the device's
	// configuration holds them, keyed by UCI section, from the same
	// getWirelessDevices reply as the modes. Nil when that reply did not decode
	// on this poll; an empty map is a reply that named no section.
	//
	// Configuration evidence only. It says what the device is configured to
	// do, not what a running access point advertises: hostapd's ubus
	// bss_mgmt_enable can switch 802.11k and v on at runtime without touching
	// UCI, and a reload that failed leaves UCI and hostapd disagreeing. Nor is
	// a section missing from it missing from UCI: the reply is netifd's
	// wireless status, which leaves out a disabled section.
	WirelessRoaming map[string]RoamingConfig

	// Steering is this poll's usteer reads; nil when the poll did not carry
	// them (the target is not granted them, or they were not due).
	Steering *SteeringRead
	// SwitchPorts is this poll's switch-port reads (switchports.go); nil when
	// the poll did not carry them.
	SwitchPorts *SwitchPortsRead

	// wirelessIfaces is every interface getWirelessDevices named on this poll,
	// with or without a mode. One without a mode, or whose mode two radios
	// dispute, is not known not to serve clients (servesClients' rule), so each
	// is a BSS the hostapd reads must cover. Set only when that reply decoded.
	wirelessIfaces []string

	// Radios is the cached per-radio inventory and channel list. Its identity is
	// always the UCI wifi-device key; runtime interfaces and PHY names are only
	// observations. RadiosKnown distinguishes a proved empty inventory from one
	// getWirelessDevices has never successfully supplied.
	Radios      []radio.LiveState
	RadiosKnown bool
	// RadiosStale means cached inventory outlived its slow refresh or its latest
	// refresh failed. Last-known values may still be displayed, but must not
	// select a current survey row or stable-key radio aggregation.
	RadiosStale bool

	// AirtimeSplit carries the target's persisted capability proof into
	// telemetry. False includes absent, refused, and unknown: none may license
	// interference or RX/TX airtime values.
	AirtimeSplit bool

	// These fields carry only this batch's radio answers into the poller's
	// cache reconciliation. A requested key absent from radioFrequencies failed
	// and therefore becomes unknown instead of inheriting a stale success.
	radioInventory      []radio.InventoryRadio
	radioInventoryAsked bool
	radioInventoryOK    bool
	radioFrequencyAsked map[string]bool
	radioFrequencies    map[string][]radio.Frequency

	// ConfiguredIfacesAbsent names wifi-iface sections that have a configured
	// mode and NO interface.
	//
	// This is §5q's signature and it used to be discarded: a mesh that applied
	// cleanly, passed its health check, landed its confirm, and whose interface
	// the driver never created. Without this the controller cannot tell "the
	// mesh you configured does not exist" from "you configured no mesh".
	ConfiguredIfacesAbsent []string

	// MeshPeers is each mesh interface's peers, read on the slow cadence.
	//
	// A key present with an empty slice is a demonstrated zero; a key ABSENT
	// means nobody asked or the answer did not come back. The state ladder has
	// a separate rung for each, and this map is where that distinction has to
	// survive — collapse it here and nothing downstream can rebuild it.
	MeshPeers map[string][]meshlink.Peer

	// Networks are the device's IPv4 subnets, refreshed on the slow cadence and
	// carried forward on every poll in between — the hosts they classify arrive
	// every poll, so a snapshot without them could not scope its own clients.
	Networks []Network
	// NetworksAt is when Networks were last read successfully: this poll's
	// time when it read them, else the carried set's. Zero when never read.
	NetworksAt time.Time
	// askedNetworks records whether THIS poll requested them, which is what
	// decides freshness. A device with no IPv4 address returns an empty list
	// legitimately, so len(Networks) cannot tell "asked, and there are none"
	// from "did not ask" — the same distinction IfacesFresh exists for.
	askedNetworks bool

	// Network refresh is a composite observation: netifd supplies logical
	// interfaces and subnets, while the kernel route table supplies the L3
	// device that actually carries the main IPv4 default route. Both must decode
	// before cached network scope is replaced.
	networkDumpKnown   bool
	networkCandidates  []networkCandidate
	mainIPv4RouteKnown bool
	mainIPv4Device     string

	// Uptime and Load are unknown, not zero, when system.info omitted them or
	// sent null (a missing number decodes to 0, and a measured 0 is real).
	// Negative flags so that the zero value stays "known" for the snapshots
	// built by hand, and only decodeInfo ever says unknown.
	Uptime        int64
	UptimeUnknown bool
	Load          [3]float64 // 1/5/15 minute, already unscaled from /65536
	LoadUnknown   [3]bool
	Memory        Memory
	// CPU is this poll's CPU utilisation, or why it has none (cpustat.go).
	CPU CPUReading
	// cpuSample is this poll's decoded /proc/stat and cpuAsked whether the
	// poll asked for it; settleCPU turns them into CPU.
	cpuSample *cpuSample
	cpuAsked  bool
	// cpuBootBefore and cpuBootAfter are the kernel boot ID read just before
	// and just after /proc/stat; the reading counts only when they agree.
	cpuBootBefore string
	cpuBootAfter  string
	// Temp is this poll's device temperature, or why it has none
	// (thermal.go); thermal is the raw evidence settleThermal reads.
	Temp    TempReading
	thermal thermalPoll
	// WireGuard is this poll's WireGuard reading, nil when the poll did not
	// carry the reads (wireguard.go); wireGuard is their raw evidence.
	WireGuard  *WireGuardRead
	wireGuard  wireGuardPoll
	Interfaces map[string]Interface

	// NetDevsFresh records that network.device status ANSWERED on this poll.
	//
	// Without it, absence from Interfaces is ambiguous — a refused call and a
	// device with no such interface look identical, and reading the first as
	// the second turns silence into a claim about the kernel.
	NetDevsFresh bool
	APs          []AP

	// APsFresh records that this poll ASKED hostapd/interface inventory which
	// BSSs are enabled, whether or not anything in it serves clients. This is
	// not independent on-air scan evidence.
	//
	// Needed for the same reason as IfacesFresh, and missing for the reason
	// that keeps catching this package out: the cache was written only when APs
	// was non-empty, which is a proxy for "asked" and wrong in both directions.
	// A device broadcasting nothing could never record that it had been looked
	// at, so the API answered "no poll has looked" about a device polled
	// hundreds of times. And a BSS that went away was never cleared, so a
	// removed SSID stayed reported as on the air forever — including one an
	// operator had just been told to remove by the takeover brief.
	APsFresh bool

	// apStatusOK counts the hostapd get_status calls that ANSWERED on this
	// poll. APsFresh is computed from it rather than from intent — see poll().
	apStatusOK int
	// apsContradicted records that dropContradictedAPs removed the answer of
	// an interface this poll's own inventory says is not an AP.
	apsContradicted bool
	// modeExcluded records that the batch left a candidate out of the hostapd
	// reads because the cached modes call it a mesh point or a station. Only a
	// mode read that answered vouches for that (apsMatchDiscovery).
	modeExcluded bool
	// ifacesAsked records that the batch carried iwinfo.devices; with
	// radioInventoryAsked it says a discovery read was due on this poll
	// (apsMatchDiscovery).
	ifacesAsked bool
	// discoveryUnconfirmed carries the poller's record that the last
	// discovery attempt failed in full: the cached list this batch was built
	// from was due a re-check that never answered (apsMatchDiscovery).
	discoveryUnconfirmed bool

	// Logs are a bounded non-streaming logd page. LogsFresh is true only when
	// the rows, boot ID and running logd PID all answered on the same poll.
	Logs      []observability.LogEntry
	LogEpoch  observability.LogEpoch
	LogsFresh bool
	logReadOK bool
	logBootOK bool
	logPIDOK  bool

	// WAN is a completed gateway-vantage reachability probe. Nil means it was
	// not attempted or did not produce a trustworthy result; a non-nil probe
	// with Up=false is the distinct, measured 100%-loss state.
	WAN *WANProbe

	// Topology carries only the current poll's no-install observations. Sources
	// explicitly distinguish an answered empty result from unavailable data.
	Topology TopologySnapshot

	Stations []Station // focused only
	Surveys  []Survey  // focused only

	// AssocAsked/AssocAnswered preserve focused-call completeness per BSS. An
	// answered BSS may still contribute per-client facts, but a radio aggregate
	// is valid only when every BSS asked on that radio answered.
	AssocAsked    map[string]bool
	AssocAnswered map[string]bool
}

type TopologySnapshot struct {
	Cycle          bool
	NetworkDevices []topology.NetworkDevice
	Wireless       []topology.WirelessRadio
	Neighbors      map[int][]topology.Neighbor
	Bridges        []topology.BridgeObservation
	LLDP           []topology.LLDPLink
	Uplinks        []topology.Uplink
	Sources        []model.TopologySourceObservation

	expected map[string]int
	answered map[string]int
	evidence map[string]int
	failures map[string]int
	// failureCauses preserves why each topology source failed. The durable
	// source state needs this distinction so a permission gap can offer an
	// explicit opt-in without presenting decode, unsupported, or transport
	// failures as something an ACL change can fix.
	failureCauses map[string]map[DegradationCause]struct{}
}

// OK reports a poll that reached the device.
func (s *Snapshot) OK() bool { return s.Err == nil }

// Complete reports a poll where every call also succeeded.
func (s *Snapshot) Complete() bool { return s.Err == nil && len(s.Degraded) == 0 }

// PollOutcome says what one poll tells about the router's availability.
type PollOutcome int

const (
	// PollNotMade: the controller never put the question to the router (it
	// could not prepare the poll, or cut it short itself). It says nothing
	// about the router and is recorded as no poll at all.
	PollNotMade PollOutcome = iota
	// PollUnanswered: the controller asked and the router did not return the
	// batch (no connection, TLS or login failure, timeout, transport error).
	PollUnanswered
	// PollAnswered: the router returned the batch, full or auxiliary, even
	// when calls inside it were refused or unreadable. That is a router that
	// is up; Devices may still call it unreachable for a refused system.info,
	// which is a different question (can the controller read it).
	PollAnswered
)

// ErrNotAsked marks a failure before anything was sent to the router: a
// database read, a credential that would not unseal. Wrap with NotAsked.
var ErrNotAsked = errors.New("collector: the router was not asked")

// NotAsked marks err as a failure of the controller's own preparation, so
// the poll it ended counts as PollNotMade. The message is err's unchanged.
func NotAsked(err error) error { return notAsked{err} }

type notAsked struct{ err error }

func (e notAsked) Error() string   { return e.err.Error() }
func (e notAsked) Unwrap() []error { return []error{ErrNotAsked, e.err} }

// Outcome classifies the poll for availability. A poll the controller cut
// short itself (its poller stopping, pausing or removing the device) failed
// with context.Canceled, which the transport attaches when the request or
// its response read fails under a cancelled context (ubus.Client). The cause
// is judged where the poll failed, never from the poller's state afterwards,
// so a refusal that completed just before a shutdown is still unanswered.
func (s *Snapshot) Outcome() PollOutcome {
	switch {
	case s.Err == nil || s.replied:
		return PollAnswered
	case errors.Is(s.Err, context.Canceled) || errors.Is(s.Err, ErrNotAsked):
		return PollNotMade
	}
	return PollUnanswered
}

// wanSpreadLimit bounds how far apart the WAN probe's replies may be for
// PollRoundTrip to take the probe out of a batch's duration.
const wanSpreadLimit = 2 * time.Millisecond

// PollRoundTrip is the controller-to-router poll round trip of a full poll
// the router answered: from sending the batch to its answer, on the
// controller's clock. It is the network both ways plus the router's work on
// the batch, so it is never called latency (D26): that word belongs to the
// gateway's WAN probe alone. A failed or auxiliary poll (a different,
// smaller request) has none.
//
// A gateway's full poll may carry the WAN probe. BusyBox ping sends at a
// fixed spacing and ends when the last outstanding reply arrives, so the
// probe took the spacing plus somewhere between its fastest and slowest
// reply; which one, the summary does not say. The round trip takes out the
// spacing and the midpoint of the two, so it is off by at most half their
// spread, and only when the probe decoded, lost nothing and its replies lay
// within wanSpreadLimit: a lost reply makes ping wait out its timeout, and a
// wide spread leaves too much of the WAN in the figure.
func (s *Snapshot) PollRoundTrip() (time.Duration, bool) {
	if s.Err != nil || s.WANOnly || s.LogOnly || s.AnsweredBy.IsZero() || s.Duration < 0 {
		return 0, false
	}
	if s.pacedWait == 0 {
		return s.Duration, true
	}
	w := s.WAN
	if s.completedWait != s.pacedWait || w == nil || w.LossPct != 0 || w.LatencyMS == nil || !w.spreadKnown {
		return 0, false
	}
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	if ms(w.maxMS-w.minMS) > wanSpreadLimit {
		return 0, false
	}
	rtt := s.Duration - s.pacedWait - ms((w.minMS+w.maxMS)/2)
	if rtt <= 0 {
		return 0, false
	}
	return rtt, true
}

// Degradation is one call that failed within a poll.
//
// Status is kept because it is the difference between "this device cannot do
// this" and "we were not granted it" — the distinction the capability model is
// built on, and one that is lost the moment a failure is flattened to a bool.
type Degradation struct {
	Object string
	Method string
	// Target identifies the fixed controller-side command behind a generic
	// file.exec call. It never comes from a router response and contains no
	// credentials; without it every missing optional utility collapses to the
	// same unactionable "file.exec" row.
	Target string
	Status ubus.Status
	// Cause is the failure domain, kept separately from the rendered error text
	// so an API/UI can distinguish an ACL or unsupported driver operation from a
	// malformed/transient exchange without parsing an English sentence.
	Cause DegradationCause
	Err   string

	// Permanent marks a failure that retrying cannot fix, so a caller can stop
	// asking rather than re-failing every interval forever.
	Permanent bool
}

// DegradationCause identifies who can plausibly fix a failed poll call.
type DegradationCause string

const (
	CausePermission  DegradationCause = "permission"
	CauseUnsupported DegradationCause = "unsupported"
	CauseDevice      DegradationCause = "device"
	CauseTransport   DegradationCause = "transport"
	CauseProtocol    DegradationCause = "protocol"
	CauseDecode      DegradationCause = "decode"
	CauseUnknown     DegradationCause = "unknown"
)

func (d Degradation) String() string {
	call := d.Object + "." + d.Method
	if d.Target != "" {
		call += " " + d.Target
	}
	return fmt.Sprintf("%s: %s", call, d.Err)
}

func degradationTarget(inv ubus.Invocation) string {
	if inv.Object != "file" || inv.Method != "exec" {
		return ""
	}
	args, ok := inv.Args.(map[string]any)
	if !ok {
		return ""
	}
	command, _ := args["command"].(string)
	return command
}

// Board is the firmware identity, re-read rarely because it changes only on
// upgrade — but re-read, because that is how an upgrade is noticed.
type Board struct {
	Model     string `json:"model"`
	BoardName string `json:"board_name"`
	Kernel    string `json:"kernel"`
	Hostname  string `json:"hostname"`
	Release   struct {
		Distribution string `json:"distribution"`
		Version      string `json:"version"`
		Revision     string `json:"revision"`
		Target       string `json:"target"`
		Description  string `json:"description"`
	} `json:"release"`
}

// Memory is what system.info reports, in bytes.
type Memory struct {
	Total     int64 `json:"total"`
	Free      int64 `json:"free"`
	Buffered  int64 `json:"buffered"`
	Cached    int64 `json:"cached"`
	Available int64 `json:"available"`
}

// Used reports memory in use, preferring the kernel's own "available" figure.
//
// free+buffered+cached overstates pressure badly on a router, where the page
// cache is most of RAM and is reclaimable. Older builds omit available, so the
// fallback stays.
func (m Memory) Used() int64 {
	if m.Available > 0 {
		return m.Total - m.Available
	}
	return m.Total - m.Free - m.Buffered - m.Cached
}

// Interface is one network device's counters, the input to throughput.
//
// Counters, not rates. Rates are computed on the controller from two samples,
// per DEVICE-BUDGET §4.3 — never ask the router to do arithmetic for us.
type Interface struct {
	Up      bool           `json:"up"`
	Carrier bool           `json:"carrier"`
	MTU     int            `json:"mtu"`
	MAC     string         `json:"macaddr"`
	Stats   InterfaceStats `json:"statistics"`

	// CarrierKnown is false when the reply omitted carrier or sent null;
	// Carrier then reads false without the router having said so.
	CarrierKnown bool `json:"-"`

	// SpeedMbps is netifd's "speed" ("1000F": system-linux.c
	// system_if_dump_info, snprintf "%d%c"), present only when the ethtool
	// read gave a valid, non-zero, known speed; nil otherwise. netifd prints
	// 'H' for DUPLEX_HALF and 'F' for anything else, DUPLEX_UNKNOWN included,
	// so only DuplexHalf is a duplex reading: 'F' says nothing.
	SpeedMbps  *int `json:"-"`
	DuplexHalf bool `json:"-"`

	// Bridge is netifd's own account of a bridge device, nil for any other
	// device; Auth is netifd's "auth" (802.1X on the port), printed only for
	// an active device that has it set. Both are configured state: what
	// netifd was told and applied, not a kernel reading (see NetifdBridge).
	Bridge *NetifdBridge `json:"-"`
	Auth   bool          `json:"-"`
}

// NetifdBridge is what network.device status prints for a bridge (netifd
// bridge.c bridge_dump_info, the same at the 23.05, 24.10 and 25.12 pins in
// phase-41/refs): its members, its "bridge-attributes" table and, when the
// configuration has bridge-vlan sections, "bridge-vlans".
//
// It is configuration as netifd holds it, not the kernel's VLAN table: a
// VLAN set by hand (`bridge vlan add`, a script), a member device's own
// "vlan" option and a VLAN range given by a hotplug are not printed. So it
// is labelled configured membership wherever it is shown.
type NetifdBridge struct {
	// Members are bridge-members; MembersMalformed says that array was there
	// but not a list of names (a null or non-string entry), so no member is
	// taken from it and membership is not known.
	Members          []string
	MembersMalformed bool
	// AttributesKnown says the reply carried bridge-attributes with a boolean
	// vlan_filtering; VLANFiltering is that value.
	AttributesKnown bool
	VLANFiltering   bool
	// VLANs are the bridge-vlans entries, in netifd's order; VLANsMalformed
	// says that array was there but not in netifd's form, so the bridge's
	// membership is not known.
	VLANs          []NetifdBridgeVLAN
	VLANsMalformed bool
}

// NetifdBridgeVLAN is one bridge-vlans entry (bridge.c bridge_dump_vlan).
type NetifdBridgeVLAN struct {
	ID    int
	Ports []NetifdVLANPort
}

// NetifdVLANPort is one "ports" string of a bridge-vlans entry, printed by
// bridge.c bridge_dump_port as the name, then ":" and "t" when tagged
// and/or "*" when it is the port's PVID.
type NetifdVLANPort struct {
	Name   string
	Tagged bool
	PVID   bool
}

// InterfaceStats keeps field presence beside each counter. OpenWrt versions
// and drivers may omit one direction; an omitted counter must not seed a zero
// baseline that later looks like traffic or a 32-bit wrap.
type InterfaceStats struct {
	RxBytes   int64 `json:"rx_bytes"`
	TxBytes   int64 `json:"tx_bytes"`
	RxPackets int64 `json:"rx_packets"`
	TxPackets int64 `json:"tx_packets"`
	RxErrors  int64 `json:"rx_errors"`
	TxErrors  int64 `json:"tx_errors"`

	RxBytesKnown   bool `json:"-"`
	TxBytesKnown   bool `json:"-"`
	RxPacketsKnown bool `json:"-"`
	TxPacketsKnown bool `json:"-"`
	RxErrorsKnown  bool `json:"-"`
	TxErrorsKnown  bool `json:"-"`
}

// Host is one thing seen on the LAN, merged from the two cheap sources.
//
// Measured on the reference device: luci-rpc.getHostHints costs 5.1 ms and
// getDHCPLeases 2.9 ms. Together they roughly double the baseline poll (8 ms to
// ~16 ms) and buy the entire client inventory, which is why they sit in the
// baseline tier rather than waiting for someone to open a screen — a client list
// that only exists while you are looking at it is not an inventory.
//
// Note what is NOT here: luci-rpc.getWirelessDevices, measured at 128.8 ms, as
// expensive as an entire focused poll. It belongs to adoption, never to a poll.
type Host struct {
	MAC   string   `json:"mac"`
	Name  string   `json:"name"`
	IPv4  []string `json:"ipv4"`
	IPv6  []string `json:"ipv6"`
	Lease int64    `json:"lease_expires"` // 0 when there is no DHCP lease
}

// Network is one logical interface's IPv4 subnet, as netifd reports it.
//
// This is what makes it possible to say whether a host the router can see is
// actually on the network the router serves. On a gateway, the ARP and
// neighbour tables the client inventory is built from cover EVERY interface —
// so a device with a WAN uplink lists its upstream network's hosts alongside
// its own clients, indistinguishably. Measured on the reference device: 8 of
// its 16 known hosts were neighbours on the uplink, not clients.
//
// Upstream is taken from the installed kernel main route, then matched to the
// logical interface's l3_device. It is never inferred from a name or from
// netifd candidate order.
type Network struct {
	Name     string `json:"name"`     // netifd's logical name: "lan", "wan"
	CIDR     string `json:"cidr"`     // "192.168.1.1/24"
	Upstream bool   `json:"upstream"` // carries the 0.0.0.0/0 route
	// Device is the netdev carrying the address (netifd's l3_device, else
	// device): for a WireGuard interface, the name `wg show interfaces`
	// lists. Kept for the tunnel map, never serialised.
	Device string `json:"-"`
}

// Scope reports which side of the router an address is on.
//
// Three-state, and the third value carries weight: an address in no known
// subnet has not been shown to be either local or upstream. That happens for
// real — a host seen in a neighbour table before it has an address, a static
// address outside every configured subnet, a device on a VLAN the controller
// has not read. Calling those "local" would put someone else's hardware in a
// list captioned "your devices"; calling them "upstream" would hide a device
// that genuinely belongs to the operator.
func (s *Snapshot) Scope(ip string) string {
	if ip == "" || len(s.Networks) == 0 {
		return ScopeUnknown
	}
	addr := net.ParseIP(ip)
	if addr == nil {
		return ScopeUnknown
	}
	bestPrefix := -1
	bestScope := ScopeUnknown
	for _, n := range s.Networks {
		_, subnet, err := net.ParseCIDR(n.CIDR)
		if err != nil || subnet == nil {
			continue
		}
		prefix, bits := subnet.Mask.Size()
		if bits == 0 || !subnet.Contains(addr) || prefix < bestPrefix {
			continue
		}
		scope := ScopeLocal
		if n.Upstream {
			scope = ScopeUpstream
		}
		if prefix > bestPrefix {
			bestPrefix, bestScope = prefix, scope
			continue
		}
		// Equal-specificity disagreement is not evidence of locality. Prefer
		// the known upstream route regardless of netifd candidate order.
		if scope == ScopeUpstream {
			bestScope = ScopeUpstream
		}
	}
	return bestScope
}

// Scope values, mirroring store's. Duplicated rather than imported because the
// collector does not depend on the store — the dependency runs one way.
const (
	ScopeLocal    = "local"
	ScopeUpstream = "upstream"
	ScopeUnknown  = "unknown"
)

// AP is one BSS as hostapd reports it — the cheap source.
//
// Measured: hostapd.<iface> costs ~1 ms against iwinfo's ~30 ms, which is why
// the baseline tier uses it. It is not a substitute for assoclist, which alone
// carries tx.retries, connected_time, signal_avg, noise and thr.
type AP struct {
	Iface   string
	SSID    string
	BSSID   string
	Channel int
	Freq    int
	// ClientsFreq is the frequency the same BSS's get_clients reply carried.
	// Both replies read the interface's current channel; disagreement within
	// one batch means the channel moved between them (radioEvidence).
	ClientsFreq int

	// Clients is nil when the call that would have counted them failed.
	//
	// Not zero. "We could not ask" and "nobody is connected" are different
	// answers, and a graph that draws the first as the second invents an outage.
	Clients *int

	// Airtime is the BSS load. Utilization is the 802.11 0–255 scale, NOT a
	// percentage — 172 is about 67%. Anything rendering it directly as a percent
	// is wrong.
	Airtime *Airtime

	// RRM and WNM are the OpenWrt hostapd counters get_status carries in its
	// "rrm" and "wnm" tables (OpenWrt patch 590-rrm-wnm-statistics). Nil when
	// the table or any of its fields is absent: a hostapd built without that
	// patch, or a version that renamed them, reads as "not reported", never as
	// zero.
	RRM *RRMCounters
	WNM *WNMCounters

	// Stations is every client hostapd reported on this BSS, keyed by MAC.
	//
	// From the same get_clients call that produces Clients, at the BASELINE
	// rate, so this costs nothing extra. It used to be discarded: the decoder
	// read the MAC-keyed map and kept `len()`, so the controller knew how MANY
	// clients an AP had and not WHICH, every sixty seconds, on every device.
	//
	// The clients grid showed "unknown" for connection, access point and signal
	// on a fleet where two devices were associated and hostapd was reporting
	// both of them with an RSSI. Only TX retries genuinely needs the focused
	// tier — hostapd does not report retries here, iwinfo.assoclist does.
	//
	// Nil when the call failed, for the same reason Clients is.
	Stations map[string]LiveStation
	// stationsUnverified records that get_clients listed a station without
	// its association flag: Stations holds only the flagged ones, Clients is
	// nil, and the listing is incomplete (LiveStations).
	stationsUnverified bool
}

// LiveStation is one associated client as hostapd described it at the baseline
// rate.
type LiveStation struct {
	// Iface is the BSS it is associated to.
	Iface string
	// Signal is RSSI in dBm, nil when hostapd did not report one. Absent and
	// zero are different: 0 dBm is a real, implausible reading and would draw
	// as a perfect signal.
	Signal *int
	// Authorized is hostapd's flag for a station allowed to pass traffic: the
	// handshake is done, or the network needs none. A client with a wrong
	// password is associated without it. False when hostapd did not say.
	Authorized bool
	// WDS marks a 4-address station: another access point's or bridge's
	// backhaul, which carries other devices' traffic and is not itself a
	// device someone uses.
	WDS bool
	// Band is "2g", "5g" or "6g": the band of the radio this BSS belongs to,
	// joined through IfaceRadios to the radio inventory of the same snapshot.
	// Empty when that join cannot be made honestly: the inventory was never
	// read or is stale, the interface maps to no radio, the radio's band is
	// unknown or contradictory, or hostapd's frequency for the BSS disagrees.
	Band string
	// BandUntil is when Band stops being current: the expiry of the inventory
	// entry it was read from. Band must not be served at or after it.
	BandUntil time.Time
}

// RadioClients is how many stations one radio's BSSes carry, keyed by the
// stable UCI wifi-device section. Band follows the same rules as
// LiveStation.Band and is empty when it cannot be established.
type RadioClients struct {
	Key     string
	Band    string
	Clients int
}

// LiveStationSet preserves every BSS that reported a MAC. A client can appear
// on two BSSes during a roam (or because a driver briefly reports stale
// association state); collapsing those sightings to one map value would make
// whichever AP happened to be iterated last look measured.
type LiveStationSet map[string][]LiveStation

// Airtime is hostapd's channel occupancy for one BSS.
type Airtime struct {
	Time        int64 `json:"time"`
	TimeBusy    int64 `json:"time_busy"`
	Utilization int   `json:"utilization"` // 0–255, not a percentage
}

// RRMCounters is hostapd's 802.11k activity count for one BSS since its
// counters started.
//
// NeighborReportTx is incremented only after hostapd's own gate on
// rrm_neighbor_report (hostapd_handle_nei_report_req returns early without
// it), so a count that GROWS proves the BSS answered neighbour report requests
// while that option was on. A count that stays put proves nothing either way:
// no client may have asked.
type RRMCounters struct {
	NeighborReportTx uint64
}

// WNMCounters is hostapd's BSS transition management frame count for one BSS.
//
// None of these proves 802.11v is on. Queries and responses are counted
// before hostapd checks bss_transition, and requests can be sent through ubus
// whatever the setting. They are activity, not configuration.
type WNMCounters struct {
	BSSTransitionQueryRx    uint64
	BSSTransitionRequestTx  uint64
	BSSTransitionResponseRx uint64
}

// ConfigFlag is one boolean UCI option as a configuration read-back gives it.
type ConfigFlag uint8

const (
	// FlagNotSet: the option is not in the section. UCI then falls back to the
	// wifi-scripts default, which this controller does not assume.
	FlagNotSet ConfigFlag = iota
	FlagOn
	FlagOff
	// FlagUnrecognised: present with a value that is not a UCI boolean.
	FlagUnrecognised
)

// RoamingConfig is one wifi-iface's roaming options as configured on the
// device: ieee80211r (r), ieee80211k (k) and bss_transition (v), with the
// identity the same entry reported, so the options are compared only against
// the network they belong to.
type RoamingConfig struct {
	FT  ConfigFlag
	RRM ConfigFlag
	BTM ConfigFlag
	// NeighborReport is the explicit rrm_neighbor_report. Not set means the
	// wifi scripts default it to ieee80211k.
	NeighborReport ConfigFlag
	// SSID is the configured SSID; empty when the reply carried none or not
	// as a string. It is configuration, not what is on the air.
	SSID string
	// Radio is the wifi-device the reply listed the section under.
	Radio string
	// Mode is the configured mode ("ap", "mesh", "sta"...); empty when absent.
	Mode string
	// Owned is true only when the reply carries the controller's ownership
	// marker exactly as the renderer writes it and an apply's prune tests it
	// (the string "1", render.Existing.OwnedIn). Any other spelling, a typed
	// value or no value is not proof an apply would remove the section.
	Owned bool
	// Ambiguous marks a section the reply listed under more than one radio:
	// which entry is the section is unknown, so none of it is used.
	Ambiguous bool
}

// UtilizationPercent converts the BSS-Load scale to a percentage, which is the
// only form a UI should ever show.
func (a Airtime) UtilizationPercent() float64 { return float64(a.Utilization) * 100 / 255 }

// Station is one associated client, from iwinfo.assoclist.
//
// Noise is deliberately absent. On mwlwifi the per-station value swings 37 dB
// between consecutive reads, so a per-sample SNR built from it flails visibly.
// Callers wanting SNR must smooth over several samples, which is a decision for
// whatever draws it, not something to bake in here.
type Station struct {
	Iface         string
	MAC           string `json:"mac"`
	Signal        int    `json:"signal"`
	SignalAvg     int    `json:"signal_avg"`
	Noise         int    `json:"noise"`
	InactiveMs    int64  `json:"inactive"`
	ConnectedTime int64  `json:"connected_time"`
	Thr           int64  `json:"thr"`
	RX            Rate   `json:"rx"`
	TX            Rate   `json:"tx"`

	// PresenceKnown distinguishes a decoded zero from a field the driver did
	// not report. Hand-built snapshots in tests predate this metadata.
	PresenceKnown  bool `json:"-"`
	SignalKnown    bool `json:"-"`
	SignalAvgKnown bool `json:"-"`
	TXQualityKnown bool `json:"-"`
}

// Rate is one direction of a station's PHY state.
//
// Units are iwinfo's: rate is kbit/s. hostapd's get_clients reports the same
// quantity 100× larger. Never mix the two sources in one series.
type Rate struct {
	Bytes   int64 `json:"bytes"`
	Packets int64 `json:"packets"`
	Rate    int64 `json:"rate"` // kbit/s
	MCS     int   `json:"mcs"`
	MHz     int   `json:"mhz"`
	ShortGI bool  `json:"short_gi"`
	Retries int64 `json:"retries"`
	Failed  int64 `json:"failed"`

	BytesKnown   bool `json:"-"`
	PacketsKnown bool `json:"-"`
	RateKnown    bool `json:"-"`
	RetriesKnown bool `json:"-"`
	FailedKnown  bool `json:"-"`
}

// Survey is one channel survey sample.
//
// ActiveTime and BusyTime are monotonic COUNTERS in milliseconds, not a ratio,
// and they do not share an epoch. Measured 2026-08-13 on the reference device:
// the 5 GHz radio reported active=24427 against busy=922104 — busy 37x larger —
// while both advanced sanely (active tracked the wall clock to 99%). Channel
// utilization is therefore the ratio of two DELTAS, and the ratio of the
// absolute values is meaningless.
//
// That is not a pedantic distinction. On 5 GHz the absolute ratio yields 1354%,
// which anyone would spot. On 2.4 GHz it yields 25.9% while the true figure was
// 73.3% — plausible, wrong by 3x, and nobody would question it. hostapd's
// independent BSS-load reading on the same radio said 70%, which is what
// settled it.
//
// So this type deliberately offers NO percentage method. Utilization is
// computed in internal/telemetry alongside the other counter-derived rates,
// where the previous reading is in hand.
//
// rx_time and tx_time are separately unusable on mwlwifi: they never advance,
// so the airtime split and interference are not computable — present but wrong,
// which no presence probe would have caught.
//
// RxTime and TxTime are unsigned for a concrete reason. mwlwifi does not merely
// leave them at zero, it leaves them uninitialised, and the values that come
// back exceed the range of a signed 64-bit integer. Decoding them as int64
// fails, and because one decode error discards the whole object, that would
// throw away the busy/active times in the same response — losing the only part
// of the survey that works, to a field documented as unusable.
type Survey struct {
	Iface      string
	MHz        int    `json:"mhz"`
	Noise      int    `json:"noise"`
	ActiveTime int64  `json:"active_time"`
	BusyTime   int64  `json:"busy_time"`
	RxTime     uint64 `json:"rx_time"`
	TxTime     uint64 `json:"tx_time"`

	PresenceKnown   bool `json:"-"`
	MHzKnown        bool `json:"-"`
	NoiseKnown      bool `json:"-"`
	ActiveTimeKnown bool `json:"-"`
	BusyTimeKnown   bool `json:"-"`
	RxTimeKnown     bool `json:"-"`
	TxTimeKnown     bool `json:"-"`
}

// NoiseDBm returns the survey noise floor in dBm.
//
// iwinfo.survey reports noise UNSIGNED here while iwinfo.info reports the same
// quantity signed: 161 means −95. Anything above 0 is a wrapped negative.
//
// Correctly decoded is not the same as trustworthy. Measured on mwlwifi
// 2026-08-13: the 2.4 GHz radio read −95 dBm and jumped to −70 dBm sporadically
// — a 25 dB spread over 12 samples — while the 5 GHz radio on the same driver
// held within 2 dB, and channel busy time did not explain the excursions
// (82% mean busy during them against 76% otherwise, with fully overlapping
// ranges). The collector reports the raw value and the capability probe records
// the instability as a quirk; smoothing belongs to whatever draws it. A single
// sample is not a noise floor.
func (s Survey) NoiseDBm() int {
	if s.Noise > 0 {
		return s.Noise - 256
	}
	return s.Noise
}
