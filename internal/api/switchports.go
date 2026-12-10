package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// A switch drawn as its ports (Phase 28a, D17). The GET reads nothing from
// any device: the daemon holds the last port reads its polls took
// (collector/switchports.go), and this adds what the controller already
// stores: the owner's port order, the topology edges that name a port, and
// each port's recorded receive and transmit rates. The PUT saves the owner's
// port order on the controller; it is never sent to a router.

// SwitchPort is one port as the controller knows it.
type SwitchPort struct {
	// Key identifies the port in the owner's order: the interface name on a
	// DSA switch, "<switch>:<port number>" on a swconfig switch.
	Key string `json:"key"`
	// Name is the label drawn under the port: the interface name on DSA; on
	// swconfig the role and index board.json gives ("lan4", "wan"), or
	// "port <n>" when the board does not label it.
	Name string `json:"name"`
	// Interface is the Linux interface (DSA only); Switch and Number are the
	// swconfig switch and port number (swconfig only).
	Interface string `json:"interface,omitempty"`
	Switch    string `json:"switch,omitempty"`
	Number    *int   `json:"number,omitempty"`
	// Link is "up", "down" (no link), "disabled" (administratively down) or
	// "unknown"; LinkReason says why it is unknown.
	Link       string `json:"link"`
	LinkReason string `json:"link_reason,omitempty"`
	// FreshForSeconds is, for a known link state, how many more seconds it
	// stays within the staleness limit as of this answer; the browser turns
	// the port unknown when that runs out, whether or not a refresh answers.
	// A duration, not a time, so no clock difference can extend it.
	FreshForSeconds *int64 `json:"fresh_for_seconds,omitempty"`
	// SpeedMbps and Duplex ("full" or "half") are the negotiated speed and
	// duplex the router reported with the reading behind a link that is "up";
	// null when that reading did not carry them, and always null beside any
	// other link state. SpeedReason says, for an up port, why either is null.
	// They share the link state's freshness: FreshForSeconds ends them too.
	SpeedMbps   *int    `json:"speed_mbps"`
	Duplex      *string `json:"duplex"`
	SpeedReason string  `json:"speed_reason,omitempty"`
	// WAN marks the port the router uses as its WAN port.
	WAN bool `json:"wan"`
	// Bridge is the bridge the port is a member of (DSA), if any.
	Bridge string `json:"bridge,omitempty"`
	// RxBytes and TxBytes are the interface byte counters from the last
	// read; null when not reported (always on swconfig).
	RxBytes *uint64 `json:"rx_bytes"`
	TxBytes *uint64 `json:"tx_bytes"`

	// Rates are bytes per second, the newest five-minute average stored for
	// this interface in the last fifteen minutes; null when there is none.
	RxRate *float64 `json:"rx_rate"`
	TxRate *float64 `json:"tx_rate"`
	// Trend is the last 24 h of five-minute receive and transmit averages,
	// bytes per second; empty when nothing is recorded for the port.
	Trend []PortRatePoint `json:"trend"`
	// RateReason says why there is no rate: no series is recorded under this
	// port's name, or nothing in the last fifteen minutes.
	RateReason string `json:"rate_reason,omitempty"`

	// ConnectedTo is every current topology edge whose parent port is this
	// port on this device; ConnectedReason says why the list is not known.
	ConnectedTo     []PortNeighbour `json:"connected_to"`
	ConnectedReason string          `json:"connected_reason,omitempty"`
	// STPState is the bridge's spanning-tree state for the port from the
	// last `brctl showstp` read ("forwarding", "blocking", ...), shown only
	// beside a known link state.
	STPState string `json:"stp_state,omitempty"`
	// Upstream marks the port the device's default route leaves by, from
	// the topology's measured uplink edge.
	Upstream bool `json:"upstream,omitempty"`

	// The port alerts (Phase 29). AlertSetting is the owner's settings for
	// the port (revision 0: never saved). ExpectedSpeedMbps is the speed a
	// degraded-link rule expects: the owner's override ("owner"), else the
	// highest stored in the last seven days ("history"); null with neither.
	// Transitions is the link changes observed between consecutive reads in
	// the last hour, a floor; null with no reading in that hour. Faults are
	// the enabled port rules of this device the port is past now.
	AlertSetting        store.PortSetting `json:"alert_setting"`
	ExpectedSpeedMbps   *int              `json:"expected_speed_mbps"`
	ExpectedSpeedSource string            `json:"expected_speed_source,omitempty"`
	Transitions         *int              `json:"transitions"`
	Faults              []PortFault       `json:"faults"`

	// What the cable check (Phases 40 and 41) reads besides the above; not
	// sent. AdminUp says the current getNetworkDevices read gave IFF_UP=true
	// (flags.up), the only explicit "switched on" the controller has.
	// CarrierAt is the last read (netifd status or getNetworkDevices) that
	// reported carrier on the port since the controller started, Unix
	// milliseconds (0: none). VLANs is the port's configured VLAN membership
	// (nil on swconfig).
	// LastDown says the newest completed five-minute link bucket, within the
	// last read's freshness, held no link at all; LastDownUntil is when that
	// bucket stops being fresh, Unix milliseconds.
	// ReadAt is the read behind the port's known link state, Unix
	// milliseconds (0 while the link is unknown); LinkFromLuCI says that
	// read is the getNetworkDevices sample AdminUp comes from, not a newer
	// netifd status beside an older IFF_UP flag.
	ReadAt        int64      `json:"-"`
	LinkFromLuCI  bool       `json:"-"`
	AdminUp       bool       `json:"-"`
	CarrierAt     int64      `json:"-"`
	LastDown      bool       `json:"-"`
	LastDownUntil int64      `json:"-"`
	VLANs         *PortVLANs `json:"-"`
}

// PortVLANs is a port's VLAN membership as netifd is configured to apply it
// (network.device status: bridge-attributes and bridge-vlans), not a reading
// of the kernel's VLAN table. Known is false with Reason when it cannot be
// told; Unfiltered says the bridge filters no VLAN, so each of its ports
// carries the same traffic; otherwise Members (by ID) and PVID (0: none) are
// the port's entries.
type PortVLANs struct {
	Known      bool       `json:"known"`
	Reason     string     `json:"reason,omitempty"`
	Bridge     string     `json:"bridge,omitempty"`
	Unfiltered bool       `json:"unfiltered"`
	Members    []PortVLAN `json:"members"`
	PVID       int        `json:"pvid"`
	// HeldGen is the holding it was worked out from (SwitchPortsResult's
	// HeldGen); not sent.
	HeldGen uint64 `json:"-"`
}

// PortVLAN is one VLAN a port carries, tagged or untagged.
type PortVLAN struct {
	ID     int  `json:"id"`
	Tagged bool `json:"tagged"`
}

// SameVLANs says two ports' known configured memberships are the same: the
// same bridge, and either both unfiltered or exactly the same VLANs, each
// tagged or untagged alike, with the same PVID.
func SameVLANs(a, b *PortVLANs) bool {
	if a == nil || b == nil || !a.Known || !b.Known || a.Bridge == "" || a.Bridge != b.Bridge || a.Unfiltered != b.Unfiltered {
		return false
	}
	return a.Unfiltered || a.PVID == b.PVID && slices.Equal(a.Members, b.Members)
}

// PortFault is one enabled port rule a port is past now, in words.
type PortFault struct {
	RuleID    int64  `json:"rule_id"`
	RuleName  string `json:"rule_name"`
	Condition string `json:"condition"`
	// RuleState is the rule's state as last evaluated: "firing" once the
	// hold has passed, "pending" before.
	RuleState string `json:"rule_state"`
	Text      string `json:"text"`
}

// PortAlertRule is one port rule of the device, enabled or not.
type PortAlertRule struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Condition string `json:"condition"`
	Enabled   bool   `json:"enabled"`
	State     string `json:"state"`
}

// PortRatePoint is one five-minute bucket: Unix seconds, receive and
// transmit bytes per second (null when that direction has no bucket).
type PortRatePoint struct {
	TS int64    `json:"ts"`
	Rx *float64 `json:"rx"`
	Tx *float64 `json:"tx"`
}

// PortNeighbour is what a topology edge says is behind a port.
type PortNeighbour struct {
	Node string `json:"node"`
	// Kind is "device" (an adopted router), "client" or "other".
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	MAC        string `json:"mac,omitempty"`
	DeviceID   *int64 `json:"device_id,omitempty"`
	Confidence string `json:"confidence"`
}

// PortOrderView is the owner's order, if one is saved.
type PortOrderView struct {
	// Custom is false when ports are in name order.
	Custom    bool   `json:"custom"`
	Revision  int64  `json:"revision"`
	ChangedAt *int64 `json:"changed_at"`
	ChangedBy string `json:"changed_by,omitempty"`
	// Missing is saved keys no port has now (a port renamed or gone); new
	// ports the order does not name are drawn after the ordered ones.
	Missing []string `json:"missing"`
	// Error is set when the saved order cannot be read; ports are then drawn
	// in name order and saving a new order replaces it.
	Error string `json:"error,omitempty"`
}

// SwitchPortsResult is one device's ports.
type SwitchPortsResult struct {
	DeviceID   int64  `json:"device_id"`
	DeviceName string `json:"device_name"`
	// DeviceMAC binds an order edit to the device the editor was opened on
	// (store.SetPortOrder); the device list shows it to the same accounts.
	DeviceMAC string `json:"device_mac"`
	// Kind is "dsa", "swconfig", or "" when there is no readable switch.
	Kind string `json:"kind"`
	// State is one of:
	//   - "ok": every port read answered and is current.
	//   - "partial": some ports are known and some are not; Reason says why.
	//   - "unreadable": no port read answered.
	//   - "stale": the newest read is older than StaleAfterSeconds.
	//   - "waiting": the reads are due and have not been taken yet.
	//   - "paused": polling of this device is paused.
	//   - "access_needed": the controller access refused the reads that find a switch.
	//   - "unknown": the controller cannot tell whether there is a switch.
	//   - "no_switch": the capability probe found no switch.
	//   - "no_switch_function": the device is not given the switch function.
	State  string `json:"state"`
	Reason string `json:"reason"`
	// ReadAt is the newest port read held, Unix seconds; null when none.
	ReadAt            *int64 `json:"read_at"`
	Paused            bool   `json:"paused"`
	IntervalSeconds   int    `json:"interval_seconds"`
	StaleAfterSeconds int    `json:"stale_after_seconds"`
	// Ports are in the owner's order when one is saved, else WAN first and
	// then name order (numbers compared as numbers).
	Ports []SwitchPort  `json:"ports"`
	Order PortOrderView `json:"order"`
	// PortAlertRules are the port rules of this device; AlertsReason says,
	// when set, why no port could be judged for them, and GhostReason why
	// no ghost can be decided.
	PortAlertRules []PortAlertRule `json:"port_alert_rules"`
	AlertsReason   string          `json:"alerts_reason,omitempty"`
	GhostReason    string          `json:"ghost_reason,omitempty"`
	// FDBCovered gives, for each bridge whose last topology cycle read its
	// whole forwarding table and could name the port of every address in it
	// (its showmacs and showstp both answered, with no conflicting port
	// map), the ports that cycle's showstp named: only those were covered.
	// FDBOccupied is, by bridge, each port that same read placed a learned
	// address on; FDBCoveredAt is that cycle, Unix milliseconds. Not sent:
	// the cable check reads them.
	FDBCovered   map[string]map[string]bool `json:"-"`
	FDBOccupied  map[string]map[string]bool `json:"-"`
	FDBCoveredAt int64                      `json:"-"`
	// FDBUnmapped says that cycle's read held a learned address on a port
	// number some bridge could not name, so it may be on any port. Not sent.
	FDBUnmapped bool `json:"-"`
	// FDBCleanSince is when the current unbroken run of topology cycles began
	// in which every bridge's forwarding table was read with every address on
	// a named port, Unix milliseconds; zero when the last cycle broke it or
	// none is held. Not sent.
	FDBCleanSince int64 `json:"-"`
	// FDBSeen is each port a forwarding-table read placed a learned address
	// on in the last 24 hours, as long as the held view goes back (see
	// FDBCleanSince). Not sent.
	FDBSeen map[string]bool `json:"-"`
	// HeldGen identifies the holding this report was built from: the polls
	// kept so far. Not sent.
	HeldGen uint64 `json:"-"`
	// LLDPSeen is, by local port, each remote MAC the last topology cycle's
	// successful LLDP read reported, and LLDPNeighbors how many distinct
	// neighbours (chassis and remote port) it reported there: one chassis
	// seen through two of its ports is two neighbours. LLDPAt is that cycle,
	// Unix milliseconds (zero when the last cycle's LLDP read did not
	// succeed). Not sent: the cable check reads them.
	LLDPSeen      map[string]map[string]bool `json:"-"`
	LLDPNeighbors map[string]int             `json:"-"`
	LLDPAt        int64                      `json:"-"`
}

// ErrNoSuchDevice is what a SwitchPorts hook returns for an unknown device.
var ErrNoSuchDevice = errors.New("no such device")

// DeviceSwitchPorts is the device view's switch_ports: "dsa" or "swconfig"
// when the stored probe found a readable switch, "unknown" when it could not
// tell (a refused read, an unreadable record, or one from before the check),
// and "" when the device is not adopted, is not given the switch function,
// or the probe found no switch. "" means no Ports tab.
func DeviceSwitchPorts(d *store.Device) string {
	if !d.Adopted() || !model.DeviceFunctionsOf(d.Functions, d.Role).Switches() {
		return ""
	}
	if d.CapsJSON == "" || d.CapsJSON == "{}" {
		return capability.SwitchPortsUnknown
	}
	var caps capability.Registry
	if json.Unmarshal([]byte(d.CapsJSON), &caps) != nil {
		return capability.SwitchPortsUnknown
	}
	return caps.SwitchPortSource()
}

func (s *Server) handleSwitchPorts(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	res, ok := s.switchPorts(w, r, id)
	if !ok {
		return
	}
	if len(res.Ports) > 0 {
		s.addPortOrder(r.Context(), res)
		if !sessionHasRole(r.Context(), store.RoleAdmin) {
			// The audit event that names the account is admin-only; so is this.
			res.Order.ChangedBy = ""
		}
		// One topology read serves both what is connected and the ghost rules.
		snap := &fdbSnapshot{}
		if err := s.addPortNeighbours(r.Context(), res, snap); err != nil {
			for i := range res.Ports {
				res.Ports[i].ConnectedReason = "Connected devices are unknown because the controller could not read its own topology record."
			}
		}
		s.addPortRates(r.Context(), res)
		s.addPortAlerts(r.Context(), res, snap)
		if !sessionHasRole(r.Context(), store.RoleAdmin) {
			for i := range res.Ports {
				res.Ports[i].AlertSetting.ChangedBy = ""
			}
		}
	} else {
		res.PortAlertRules = []PortAlertRule{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) switchPorts(w http.ResponseWriter, r *http.Request, id int64) (*SwitchPortsResult, bool) {
	if s.SwitchPorts == nil {
		writeErr(w, http.StatusServiceUnavailable,
			"this controller has no fleet attached, so there are no switch ports to report")
		return nil, false
	}
	res, err := s.SwitchPorts(r.Context(), id)
	if errors.Is(err, ErrNoSuchDevice) {
		writeErr(w, http.StatusNotFound, "no such device")
		return nil, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	if res.Ports == nil {
		res.Ports = []SwitchPort{}
	}
	res.Order.Missing = []string{}
	return res, true
}

// addPortOrder applies the owner's order. Ports it names come first in its
// order; ports it does not name follow in the default order, so a port that
// appears later is never hidden.
func (s *Server) addPortOrder(ctx context.Context, res *SwitchPortsResult) {
	saved, err := s.Store.PortOrder(ctx, res.DeviceID)
	res.Order.Revision, res.Order.ChangedAt, res.Order.ChangedBy = saved.Revision, saved.ChangedAt, saved.ChangedBy
	if err != nil {
		res.Order.Error = "The saved port order cannot be read, so ports are in name order. Saving an order replaces it."
		return
	}
	if len(saved.Keys) == 0 {
		return
	}
	res.Order.Custom = true
	rank := make(map[string]int, len(saved.Keys))
	for i, k := range saved.Keys {
		rank[k] = i
	}
	present := map[string]bool{}
	for _, p := range res.Ports {
		present[p.Key] = true
	}
	for _, k := range saved.Keys {
		if !present[k] {
			res.Order.Missing = append(res.Order.Missing, k)
		}
	}
	slices.SortStableFunc(res.Ports, func(a, b SwitchPort) int {
		ra, oka := rank[a.Key]
		rb, okb := rank[b.Key]
		switch {
		case oka && okb:
			return ra - rb
		case oka:
			return -1
		case okb:
			return 1
		}
		return 0
	})
}

// addPortNeighbours names what the current topology puts behind each port.
// Topology names a DSA port by its interface; a swconfig port has no
// interface of its own (the switch reaches the CPU through one VLAN device
// per VLAN), so no edge can name it.
func (s *Server) addPortNeighbours(ctx context.Context, res *SwitchPortsResult, snap *fdbSnapshot) error {
	if res.Kind != "dsa" {
		for i := range res.Ports {
			res.Ports[i].ConnectedTo = []PortNeighbour{}
			res.Ports[i].ConnectedReason = "A swconfig switch port has no interface of its own, so the topology " +
				"cannot say what is behind it."
		}
		return nil
	}
	for i := range res.Ports {
		res.Ports[i].ConnectedTo = []PortNeighbour{}
	}
	edges, sources, err := snap.load(ctx, s.Store)
	if err != nil {
		return err
	}
	// "Nothing behind this port" needs a recent read of the bridge forwarding
	// table; otherwise the topology simply does not know, and an edge it still
	// holds is what was last seen, not what is there now.
	now := s.now()
	// Two topology cycles (15 minutes each) and the longest backed-off poll, as the daemon allows spanning-tree state.
	const topologyFresh = 40 * time.Minute
	fdbKnown := false
	fdbReason := "this switch hasn't been checked for them yet"
	for _, src := range sources {
		if src.DeviceID != res.DeviceID || src.Source != topology.SourceBridgeFDB {
			continue
		}
		switch {
		case src.State != model.TopologySourceObserved && src.State != model.TopologySourceEmpty:
			fdbReason = "the last check failed"
		case now.Sub(time.UnixMilli(src.ObservedAt)) > topologyFresh:
			fdbReason = "the last check is too old"
		default:
			fdbKnown = true
		}
	}
	if !fdbKnown {
		for i := range res.Ports {
			res.Ports[i].ConnectedReason = "Connected devices are unknown because " + fdbReason + "."
		}
	}
	byPort := map[string][]model.TopologyEdge{}
	var clientMACs []string
	self := topology.DeviceNodeFor(res.DeviceMAC)
	for _, e := range edges {
		// The device's own default route: the port that leads towards the
		// internet (design 4.7's upward mark). Edges between managed devices
		// name only the parent's port, so a switch below a gateway has none.
		if e.ChildNode == self && e.ParentNode == topology.InternetNode && e.Medium == "uplink" && e.ParentPort != "" &&
			now.Sub(time.UnixMilli(e.LastSeen)) <= topologyFresh {
			for i := range res.Ports {
				if res.Ports[i].Interface == e.ParentPort {
					res.Ports[i].Upstream = true
				}
			}
		}
		if e.ParentDeviceID == nil || *e.ParentDeviceID != res.DeviceID || e.ParentPort == "" {
			continue
		}
		byPort[e.ParentPort] = append(byPort[e.ParentPort], e)
		if strings.HasPrefix(e.ChildNode, "client:") {
			clientMACs = append(clientMACs, strings.TrimPrefix(e.ChildNode, "client:"))
		}
	}
	if len(byPort) == 0 {
		return nil
	}
	devices, err := s.Store.Devices(ctx)
	if err != nil {
		return err
	}
	deviceByMAC := map[string]*store.Device{}
	for _, d := range devices {
		deviceByMAC[strings.ToLower(d.MAC)] = d
	}
	names := s.clientNames(ctx, clientMACs)
	for i := range res.Ports {
		p := &res.Ports[i]
		for _, e := range byPort[p.Interface] {
			n := PortNeighbour{Node: e.ChildNode, Kind: "other", Label: e.ChildNode, MAC: e.ChildMAC,
				Confidence: e.Confidence}
			switch {
			case strings.HasPrefix(e.ChildNode, "device:"):
				mac := strings.ToLower(strings.TrimPrefix(e.ChildNode, "device:"))
				n.Kind, n.MAC, n.Label = "device", mac, mac
				if d := deviceByMAC[mac]; d != nil {
					id := d.ID
					n.DeviceID, n.Label = &id, d.Name
				}
			case strings.HasPrefix(e.ChildNode, "client:"):
				mac := strings.ToLower(strings.TrimPrefix(e.ChildNode, "client:"))
				n.Kind, n.MAC, n.Label = "client", mac, mac
				if name := names[mac]; name != "" {
					n.Label = name
				}
			}
			p.ConnectedTo = append(p.ConnectedTo, n)
		}
		if len(p.ConnectedTo) > 0 && !fdbKnown {
			p.ConnectedReason = "Last seen earlier, but " + fdbReason + ", so this may have changed."
		}
		slices.SortFunc(p.ConnectedTo, func(a, b PortNeighbour) int { return strings.Compare(a.Label, b.Label) })
	}
	return nil
}

// portRateWindow is how recent a five-minute average must be to be shown as
// the port's current rate: three buckets.
const portRateWindow = 15 * time.Minute

// addPortRates reads each DSA port's recorded receive and transmit series.
// They exist for the ports netifd reports in network.device status (the
// ports its configuration names), keyed by interface name.
func (s *Server) addPortRates(ctx context.Context, res *SwitchPortsResult) {
	for i := range res.Ports {
		res.Ports[i].Trend = []PortRatePoint{}
	}
	if res.Kind != "dsa" {
		for i := range res.Ports {
			res.Ports[i].RateReason = "swconfig does not report a port's traffic in a form the controller reads."
		}
		return
	}
	// Each direction is stored on its own, so a port may have one series without the other.
	rxKeys, errRx := s.Store.SeriesKeys(ctx, res.DeviceID, string(telemetry.KindIfaceRx))
	txKeys, errTx := s.Store.SeriesKeys(ctx, res.DeviceID, string(telemetry.KindIfaceTx))
	if errRx != nil || errTx != nil {
		for i := range res.Ports {
			res.Ports[i].RateReason = "The recorded rates could not be read."
		}
		return
	}
	keys := append(rxKeys, txKeys...)
	now := s.now()
	from := now.Add(-24 * time.Hour)
	for i := range res.Ports {
		p := &res.Ports[i]
		if !slices.Contains(keys, p.Interface) {
			// netifd lists, and so counts, only ports its configuration names; a bridged port is one of those.
			if p.Bridge == "" {
				p.RateReason = "No rate is recorded for this port: the router reports traffic only for the ports " +
					"its network configuration uses."
			} else {
				p.RateReason = "No rate is recorded for this port: the router has not reported its traffic yet."
			}
			continue
		}
		rx, errRx := s.Store.QuerySeries(ctx, res.DeviceID, string(telemetry.KindIfaceRx), p.Interface, from, now, false)
		tx, errTx := s.Store.QuerySeries(ctx, res.DeviceID, string(telemetry.KindIfaceTx), p.Interface, from, now, false)
		if errRx != nil || errTx != nil {
			p.RateReason = "The recorded rates could not be read."
			continue
		}
		byTS := map[int64]*PortRatePoint{}
		var order []int64
		at := func(ts int64) *PortRatePoint {
			if pt := byTS[ts]; pt != nil {
				return pt
			}
			pt := &PortRatePoint{TS: ts}
			byTS[ts] = pt
			order = append(order, ts)
			return pt
		}
		for _, pt := range rx.Points {
			v := pt.Avg
			at(pt.TS).Rx = &v
		}
		for _, pt := range tx.Points {
			v := pt.Avg
			at(pt.TS).Tx = &v
		}
		slices.Sort(order)
		for _, ts := range order {
			p.Trend = append(p.Trend, *byTS[ts])
		}
		cutoff := now.Add(-portRateWindow).Unix()
		if n := len(rx.Points); n > 0 && rx.Points[n-1].TS >= cutoff {
			v := rx.Points[n-1].Avg
			p.RxRate = &v
		}
		if n := len(tx.Points); n > 0 && tx.Points[n-1].TS >= cutoff {
			v := tx.Points[n-1].Avg
			p.TxRate = &v
		}
		if p.RxRate == nil && p.TxRate == nil {
			p.RateReason = "No rate recorded in the last " + strconv.Itoa(int(portRateWindow/time.Minute)) + " minutes."
		}
	}
}

// handleSetPortOrder saves the owner's port order, or clears it with an
// empty list. Controller-side only: no router is contacted. The order must
// name every port the controller currently knows, once each.
func (s *Server) handleSetPortOrder(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Order    *[]string `json:"order"`
		Revision *int64    `json:"revision"`
		// Device is the device_mac the editor was opened with: an ID that now
		// names another device is refused rather than given the old draft.
		Device *string `json:"device"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Order == nil || body.Revision == nil || body.Device == nil {
		writeErr(w, http.StatusBadRequest, "order, revision and device are required")
		return
	}
	res, ok := s.switchPorts(w, r, id)
	if !ok {
		return
	}
	order := *body.Order
	if len(order) > 0 {
		if len(res.Ports) == 0 {
			writeErr(w, http.StatusConflict, "no ports have been read from this device yet, so there is nothing to order")
			return
		}
		want := make([]string, 0, len(res.Ports))
		for _, p := range res.Ports {
			want = append(want, p.Key)
		}
		got := slices.Clone(order)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			writeErr(w, http.StatusBadRequest, "the order must name every port of this device exactly once; "+
				"the ports may have changed since the editor was opened, so reload and try again")
			return
		}
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	saved, changed, err := s.Store.SetPortOrder(r.Context(), accountActor(sess, r), id, *body.Device, *body.Revision, order)
	switch {
	case errors.Is(err, store.ErrPortOrderChanged):
		writeErr(w, http.StatusConflict, "the port order was changed since this editor was opened; nothing was "+
			"changed. Review the current order and try again")
		return
	case errors.Is(err, store.ErrPortOrderDeviceReplaced):
		writeErr(w, http.StatusConflict, "this device was removed and another took its place since the editor was "+
			"opened; nothing was changed")
		return
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "no such device")
		return
	case errors.Is(err, store.ErrAccountActorInactive):
		writeErr(w, http.StatusForbidden, "only an enabled account can change the port order")
		return
	case err != nil:
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"changed": changed, "order": nonNilStrings(saved.Keys), "revision": saved.Revision,
	})
}

// handleSetPortSetting saves one port's alert settings: an expected-speed
// override, "nothing should be connected here", and the ghost opt-out.
// Owner only, as the alert rules are, since each changes what a rule
// decides. Controller-side only: no router is contacted. The port must be
// one the controller currently reads.
func (s *Server) handleSetPortSetting(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	key := r.PathValue("key")
	var body struct {
		store.PortSettingInput
		Revision *int64 `json:"revision"`
		// Device is the device_mac the editor was opened with.
		Device *string `json:"device"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Revision == nil || body.Device == nil {
		writeErr(w, http.StatusBadRequest, "revision and device are required")
		return
	}
	res, ok := s.switchPorts(w, r, id)
	if !ok {
		return
	}
	if !slices.ContainsFunc(res.Ports, func(p SwitchPort) bool { return p.Key == key }) {
		writeErr(w, http.StatusConflict, "this device has no port "+strconv.Quote(key)+" now; reload and try again")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	saved, changed, err := s.Store.SetPortSetting(r.Context(), accountActor(sess, r), id, *body.Device, key,
		*body.Revision, body.PortSettingInput)
	switch {
	case errors.Is(err, store.ErrPortSettingChanged):
		writeErr(w, http.StatusConflict, "this port's settings were changed since this editor was opened; nothing "+
			"was changed. Review the current settings and try again")
		return
	case errors.Is(err, store.ErrPortOrderDeviceReplaced):
		writeErr(w, http.StatusConflict, "this device was removed and another took its place since the editor was "+
			"opened; nothing was changed")
		return
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "no such device")
		return
	case errors.Is(err, store.ErrAccountActorInactive):
		writeErr(w, http.StatusForbidden, "only an enabled account can change a port's settings")
		return
	case errors.Is(err, store.ErrAccountActorForbidden):
		writeErr(w, http.StatusForbidden, "only the owner can change a port's settings")
		return
	case err != nil:
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": changed, "setting": saved})
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
