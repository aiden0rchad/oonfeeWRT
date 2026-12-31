// Package capability answers "what can this device actually do?" — and, just as
// importantly, "what could we not find out?".
//
// The three-state model is the whole point. A feature is Present, Absent, or
// NotObservable, and collapsing the third into the second is how a controller
// deletes a screen from hardware that supports it. tools/probe.py did exactly
// that against the reference device and reported "no DSA" and "legacy iptables"
// for a router with a DSA switch and firewall4.
package capability

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/radio"
)

// State is what we learned about one capability.
type State int

const (
	// Unknown means we never looked.
	Unknown State = iota
	// Present means the device demonstrably has it.
	Present
	// Absent means the device demonstrably lacks it. Safe to hide the feature.
	Absent
	// NotObservable means the check itself was refused or unreachable — the ACL
	// blocked it, a binary was missing, a method was ungranted. NEVER render
	// this as Absent: it is a gap in our reach, not in the device.
	NotObservable
)

func (s State) String() string {
	switch s {
	case Present:
		return "present"
	case Absent:
		return "absent"
	case NotObservable:
		return "not-observable"
	}
	return "unknown"
}

// Buildable reports whether a UI feature gated on this capability may render.
// Only Present qualifies: Unknown and NotObservable mean we do not know, and
// showing a feature we cannot back with data is worse than omitting it.
func (s State) Buildable() bool { return s == Present }

// Decided reports whether the check produced an answer ABOUT THE DEVICE.
//
// Present and Absent are answers. Unknown and NotObservable are not, and the
// difference between those two is about us rather than about the device: one
// check was refused, the other never ran at all. Both must render as "we do not
// know".
//
// This exists because every gate in the tree switched on NotObservable alone
// and let Unknown fall through to the Absent branch — so a device whose record
// simply had no entry for a feature was told, in a complete sentence, that its
// hardware lacks it and which package to install to fix that. Buildable() has
// grouped the two correctly since the package was written; nothing else did.
//
// Unknown is not exotic. A capability record is JSON, and a record written
// before a Feature existed has no key for it, so EVERY device adopted before a
// feature was added reads Unknown for it — permanently, until re-probed. Any
// new Feature makes this reachable on the whole existing fleet at once.
func (s State) Decided() bool { return s == Present || s == Absent }

// Feature names a capability the UI gates on.
type Feature string

const (
	// FeatDSA gates DSA-specific VLAN and port configuration. It does not gate
	// the read-only Ports screen: legacy swconfig devices can expose useful
	// port state and counters too.
	FeatDSA Feature = "dsa"
	// FeatSwitchPorts gates the read-only Ports screen. It is present for DSA
	// user ports or for a legacy switch exposed by stock swconfig.
	FeatSwitchPorts Feature = "switch-port-stats"
	// FeatBridgeFDB gates MAC-to-bridge-port topology evidence. Prefer stock
	// BusyBox brctl; iproute2 bridge is an optional fallback.
	FeatBridgeFDB Feature = "bridge-fdb"
	// FeatFirewall4 selects the nftables zone model over legacy iptables.
	FeatFirewall4 Feature = "firewall4"
	// FeatBatching allows collapsing a poll into one request.
	FeatBatching Feature = "jsonrpc-batching"
	// FeatSurvey gates channel utilization (busy/active), the portable metric.
	FeatSurvey Feature = "iwinfo-survey"
	// FeatRadioScan means the controller credential is currently authorized to
	// call iwinfo.scan. It is checked through session.access without running a
	// scan: probing must not take a serving radio off-channel. The driver may
	// still reject a particular radio when an operator later requests a scan.
	FeatRadioScan Feature = "iwinfo-scan"
	// FeatAirtimeSplit gates Interference and the Airtime split, which need
	// rx_time/tx_time and are NOT computable where the driver leaves them
	// uninitialised.
	FeatAirtimeSplit Feature = "airtime-split"
	// FeatHostapdControl gates per-client actions (reconnect/block).
	FeatHostapdControl Feature = "hostapd-control"
	// FeatAccounting gates per-client bandwidth (needs nlbwmon).
	FeatAccounting Feature = "per-client-accounting"
	// FeatMesh gates 802.11s. Determined from which wpad build is installed —
	// see probeMesh, which records why no other source can answer it.
	FeatMesh Feature = "mesh-80211s"
	// FeatWirelessUplink gates joining the network over the air instead of a
	// cable — a 4-address (WDS) station link. Decided from whether a supplicant
	// is installed, because that is the half a package list can answer; whether
	// the RADIO will carry a 4addr station is a different question and one this
	// project has been burned by assuming before (§5q).
	FeatWirelessUplink Feature = "wireless-uplink"
	// FeatNeighborReport gates distributing 802.11k neighbour lists to this
	// device's APs. It needs `rrm_nr_get_own` and `rrm_nr_set` on the hostapd
	// object, which stock rpcd does not grant — so on a device adopted before
	// the ACL carried them this is NotObservable rather than Absent, and the
	// difference is the whole point: one says buy different hardware, the other
	// says re-adopt.
	FeatNeighborReport Feature = "neighbor-report"
	// FeatSteeringRead means the controller access grants the two read-only
	// usteer methods (local_info, remote_info), proved through session.access.
	// Present: granted; whether usteer is installed and running is the poll's
	// finding, not the probe's. NotObservable: the access predates the grant;
	// an acknowledged controller-access refresh adds it. Unknown: the check
	// itself failed. Absent is never recorded.
	FeatSteeringRead Feature = "usteer-status"
	// FeatThermalRead means the controller access grants the thermal-zone
	// read (Phase 32): listing /sys/devices/virtual/thermal and reading a
	// zone's temp and type,
	// proved through session.access on the file scope. Present: granted,
	// whether or not the board has a zone (the poll finds that).
	// NotObservable: the access predates the grant; an acknowledged
	// controller-access refresh adds it. Unknown: the check itself failed.
	FeatThermalRead Feature = "temperature-read"
	// FeatPreflightDirty gates the "unsaved changes on device" guard. Without
	// it the apply path cannot detect a human mid-edit in LuCI.
	FeatPreflightDirty Feature = "preflight-dirty-check"
)

// Class is the DEVICE-BUDGET hardware class. The weakest class sets the budget,
// so this drives poll cadence rather than merely labelling the device.
type Class string

const (
	ClassA       Class = "A" // comfortable (mvebu, WRT3200ACM)
	ClassB       Class = "B" // modern efficient (MT7981/Filogic)
	ClassC       Class = "C" // constrained MIPS (measured QCA956X; MT7621 target)
	ClassUnknown Class = "?"
)

// Quirk is a field that is present, correctly typed, plausible in any single
// sample, and wrong.
//
// This is the category presence-probing cannot catch, and the reason capability
// gating keys on a driver/model list rather than on whether a key exists. All
// three entries below were measured on mwlwifi.
type Quirk struct {
	Source string // ubus object/method the field comes from
	Field  string
	Reason string
}

// Board identifies the device.
type Board struct {
	Model      string
	BoardName  string
	System     string
	Kernel     string
	Target     string
	Release    string
	RootFSType string
}

// Ports is the device's wired layer-2 layout, as its own board description
// reports it.
//
// Needed because a VLAN has to be tagged onto real ports, and the port names
// are hardware — `lan1..lan4` on this board, `lan1..lan8` or `eth0` on
// another. Reading it at adoption rather than at render time keeps the
// renderer a pure function: it is given the device's shape, it does not go and
// ask.
//
// An empty LAN list is a real state, not a failure: a device whose board file
// declares no switch ports (a pure AP on a single ethernet) can still carry a
// tagged VLAN on its uplink, and the renderer says what it could not do rather
// than inventing port names.
type Ports struct {
	// Bridge is the board JSON's LAN device used by the renderer. On DSA it is
	// normally br-lan; on swconfig it may be eth0.1 even though the runtime
	// Linux bridge (and its FDB) is still br-lan.
	Bridge string
	// BridgeDevices are runtime devices reported with devtype=bridge. They are
	// topology inputs, not UCI render targets.
	BridgeDevices []string
	// LAN are the switch port names, in board order.
	LAN []string
	// WAN is the uplink device name, when the board declares one.
	WAN string
}

// Radio is one configured UCI radio as the UI needs to know it. Multiple
// configured radios can share one PHY.
type Radio struct {
	// Section is the authoritative UCI wifi-device section reported as the
	// outer key of luci-rpc.getWirelessDevices. Empty means legacy or
	// unresolved evidence.
	Section   string
	Device    string // e.g. phy0-ap0
	Phy       string
	Channel   int
	Frequency int
	HWModes   []string
	Hardware  string
	// Band is the radio's CONFIGURED band, from luci-rpc.getWirelessDevices.
	//
	// Needed because Frequency comes from iwinfo and iwinfo only answers for a
	// radio that has an interface. A device with radios and no WLAN has no
	// frequency to report, and deciding "this device has no 5 GHz radio" from
	// that is how the controller used to refuse to configure hardware it could
	// see perfectly well.
	Band        string
	SurveyUsest State // channel utilization from busy/active

	// NoiseStable is whether this radio's noise floor survives re-reading.
	//
	// Per radio, not per device: on the reference WRT3200ACM the 5 GHz radio is
	// steady within a few dB while the 2.4 GHz radio swings 40+, on the same
	// driver. Gating device-wide would throw away a good reading to punish a
	// bad one.
	//
	// Absent means caught moving. Present means NOT caught moving in two
	// samples, which is weaker than "verified stable" and must not be read as
	// a guarantee.
	NoiseStable State
}

// Registry is the answer for one device. It is persisted per device and is what
// every screen consults before rendering.
type Registry struct {
	Board    Board
	Class    Class
	Features map[Feature]State
	Quirks   []Quirk
	Radios   []Radio
	// RadioInventory distinguishes a proved zero from an unreadable inventory.
	RadioInventory State
	Ports          Ports

	// Binaries reachable through the ACL's file.exec grants. Absent entries may
	// mean "not installed" OR "not granted" — Notes records which.
	Binaries map[string]string

	// Notes carries anything the operator should read, including every reason a
	// check came back NotObservable.
	Notes []string
}

// UnmarshalJSON drops the WDS per-station interfaces that earlier probes stored
// as radios (#49), so a device is not refused Preview until it is probed again,
// and that probe does not report a radio as lost.
func (r *Registry) UnmarshalJSON(b []byte) error {
	type plain Registry
	if err := json.Unmarshal(b, (*plain)(r)); err != nil {
		return err
	}
	all := r.Radios
	r.Radios = slices.DeleteFunc(slices.Clone(all), func(e Radio) bool {
		parent := radio.WDSStationParent(e.Device)
		return e.Section == "" && parent != "" && slices.ContainsFunc(all, func(o Radio) bool {
			return o.Device == parent || o.Section != "" && o.Phy != "" && o.Phy == e.Phy
		})
	})
	return nil
}

// NewRegistry returns an empty registry with all features Unknown.
func NewRegistry() *Registry {
	return &Registry{
		Features: map[Feature]State{},
		Binaries: map[string]string{},
	}
}

// Set records a capability state.
func (r *Registry) Set(f Feature, s State) { r.Features[f] = s }

// State returns a feature's state, defaulting to Unknown.
func (r *Registry) State(f Feature) State { return r.Features[f] }

// Can is the question every screen asks. It is deliberately strict: anything
// other than Present is a no.
func (r *Registry) Can(f Feature) bool { return r.Features[f].Buildable() }

// Switch port sources (Phase 28a): where the read-only Ports view reads a
// switch's ports from.
const (
	SwitchPortsDSA      = "dsa"
	SwitchPortsSwconfig = "swconfig"
	// SwitchPortsUnknown: the probe could not tell whether there is a
	// switch (a refused read, or a record from before the check existed).
	SwitchPortsUnknown = "unknown"
)

// SwitchPortSource says how this device's switch ports can be read: DSA user
// ports when the probe saw any, else a swconfig switch; "" when the probe
// proved there is neither.
func (r *Registry) SwitchPortSource() string {
	switch r.State(FeatSwitchPorts) {
	case Present:
		if r.State(FeatDSA) == Present {
			return SwitchPortsDSA
		}
		return SwitchPortsSwconfig
	case Absent:
		return ""
	}
	return SwitchPortsUnknown
}

// Note records an operator-facing observation.
func (r *Registry) Note(format string, args ...any) {
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
}

// AddQuirk records an untrustworthy field, and marks any feature that depends
// on it as Absent — the field exists, so it is not NotObservable; it is
// unusable, which for the UI is the same as missing.
func (r *Registry) AddQuirk(q Quirk) {
	for _, existing := range r.Quirks {
		if existing.Source == q.Source && existing.Field == q.Field {
			return
		}
	}
	r.Quirks = append(r.Quirks, q)
}

// HasQuirk reports whether a given source/field is known-untrustworthy here.
func (r *Registry) HasQuirk(source, field string) bool {
	for _, q := range r.Quirks {
		if q.Source == source && q.Field == field {
			return true
		}
	}
	return false
}

// Unobservable lists features whose checks we could not run, so adoption can
// tell the operator what a wider ACL would buy them.
func (r *Registry) Unobservable() []Feature {
	var out []Feature
	for f, s := range r.Features {
		if s == NotObservable {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Summary is a one-line human description, for logs and the device detail pane.
func (r *Registry) Summary() string {
	var present, absent, unobs []string
	keys := make([]Feature, 0, len(r.Features))
	for f := range r.Features {
		keys = append(keys, f)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, f := range keys {
		switch r.Features[f] {
		case Present:
			present = append(present, string(f))
		case Absent:
			absent = append(absent, string(f))
		case NotObservable:
			unobs = append(unobs, string(f))
		}
	}
	s := fmt.Sprintf("class %s %s", r.Class, r.Board.Model)
	if len(present) > 0 {
		s += "; has: " + strings.Join(present, ",")
	}
	if len(absent) > 0 {
		s += "; lacks: " + strings.Join(absent, ",")
	}
	if len(unobs) > 0 {
		s += "; UNOBSERVABLE: " + strings.Join(unobs, ",")
	}
	if len(r.Quirks) > 0 {
		s += fmt.Sprintf("; %d quirk(s)", len(r.Quirks))
	}
	return s
}
