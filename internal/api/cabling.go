package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// Proposed cabling (Phase 40, owner decision D40: off by default). Worked
// out only when the rack is read with ?proposals=1, from what the controller
// already holds (the current topology and its source states, pins, the rack,
// the held port reads and the site's networks); it writes nothing and
// contacts no router.
//
// It finds the measured cables between two racked devices whose parent port
// shows a physical fault at its last read, and proposes no move for any of
// them. A move to another port is only safe when both ports carry the same
// VLANs with the same untagged VLAN, and nothing the controller holds shows
// that: VLAN filtering configured inside a bridge leaves no device and no
// trace in the port, device or forwarding reads (a port can sit alone in its
// own VLAN). Rather than propose a move that could put a device on another
// network, each faulty cable is listed with why no move is proposed: the
// site's networks use VLANs ("site_vlans"), the parent's last device list
// shows a VLAN device on that bridge or could not tell ("device_vlans"), or
// neither, but the ports' VLANs still cannot be read ("vlans_unread"). No
// port is ever called free.
//
// Only a measured cable confirmed by the parent's latest successful LLDP read
// is used; an inferred, ambiguous or pinned link is listed as not considered.

// cablingView is the rack read's "proposals" field.
type cablingView struct {
	// At is when this was worked out, Unix milliseconds.
	At int64 `json:"at"`
	// ValidUntil is when the oldest reading behind it stops being current,
	// Unix milliseconds (At when nothing was judged): past it, read it again.
	ValidUntil int64 `json:"valid_until"`
	// LeftOut are measured cables with a port fault, each with why no move
	// is proposed.
	LeftOut []cablingLeftOut `json:"left_out"`
	// NotConsidered are links between two racked devices that are not judged,
	// with why: not measured, not a cable, or no port reading.
	NotConsidered []cablingNotConsidered `json:"not_considered"`
	// Checked counts the measured cables in the rack whose parent port was
	// read and judged; CheckedEdges are their link ids, faulty or not, so a
	// client can tell when its map has links this view did not judge.
	Checked      int     `json:"checked"`
	CheckedEdges []int64 `json:"checked_edges"`
	// Incomplete are judged cables whose reading lacked some checks: no fault
	// listed for them is a clean result only for the checks that were made.
	Incomplete []cablingIncomplete `json:"incomplete"`
}

// cablingIncomplete is a judged cable and the checks its reading could not
// make (see portUnread).
type cablingIncomplete struct {
	EdgeID   int64    `json:"edge_id"`
	ChildID  string   `json:"child_id"`
	ParentID string   `json:"parent_id"`
	Port     string   `json:"port"`
	Missing  []string `json:"missing"`
}

// cablingLeftOut is a measured cable with a port fault. Why is "site_vlans",
// "device_vlans" or "vlans_unread" (see the package comment above).
type cablingLeftOut struct {
	EdgeID   int64    `json:"edge_id"`
	ChildID  string   `json:"child_id"`
	ParentID string   `json:"parent_id"`
	Port     string   `json:"port"`
	Reasons  []string `json:"reasons"`
	Why      string   `json:"why"`
}

// cablingNotConsidered is a link between two racked devices that is not
// judged. Why is the confidence ("inferred", "ambiguous", "pinned"), or
// "not_wired", "no_port" (the link names no parent port), "shared_port"
// (another measured link, in the rack or not, names the same parent port),
// "not_recent" (not seen within the current-topology window),
// "lldp_unconfirmed" (the parent's latest LLDP read failed, is too old or
// did not see this peer on this port) or "ports_unread" (the parent's port
// reading is missing, stale, partial or does not list the port).
type cablingNotConsidered struct {
	EdgeID     int64  `json:"edge_id"`
	ChildID    string `json:"child_id"`
	ParentID   string `json:"parent_id"`
	Port       string `json:"port,omitempty"`
	Confidence string `json:"confidence"`
	Why        string `json:"why"`
}

// cablingInput is everything proposeCabling reads.
type cablingInput struct {
	At int64
	// Racked is the node of every adopted device with a slot in the rack.
	Racked map[string]bool
	// Edges are the current map's links (pins applied), as the rack draws them.
	Edges []model.TopologyEdge
	// Raw are the stored current links before presentation and pins: every
	// measured peer a port has, in the rack or not.
	Raw []model.TopologyEdge
	// LLDP is each device's latest LLDP source state, by device id.
	LLDP map[int64]model.TopologySourceObservation
	// Ports are the parents' port views (alerts added), by device id; nil or
	// absent when the device's ports could not be read.
	Ports map[int64]*SwitchPortsResult
	// SiteVLANs is true when an enabled site network has a VLAN above 1.
	SiteVLANs bool
	// MaxAge is the current-topology window, in milliseconds: a link or LLDP
	// read older than At - MaxAge is not current.
	MaxAge int64
}

// cablingCable says why a current link between two racked devices is not a
// measured cable, or "" when it is one.
func cablingCable(e model.TopologyEdge) string {
	switch {
	case e.Confidence != "measured":
		return e.Confidence
	case len(e.Ambiguities) > 0:
		return "ambiguous"
	case e.Medium != "wired":
		return "not_wired"
	case e.ParentDeviceID == nil || e.ParentPort == "":
		return "no_port"
	}
	return ""
}

// lldpConfirmed reports whether the parent's latest LLDP read succeeded
// within the window and saw this peer on this port. A link keeps its
// measured evidence when a later LLDP read fails while the forwarding table
// still sees the address, so the link's own freshness is not enough. If that
// later read saw a different peer on the port, the peer is another link on
// the same port and the cable is a shared_port instead.
func lldpConfirmed(e model.TopologyEdge, state model.TopologySourceObservation, since int64) bool {
	if state.State != model.TopologySourceObserved || state.ObservedAt <= since || e.LastSeen < state.ObservedAt {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Kind == "lldp_neighbor" && ev.Source == topology.SourceLLDP && ev.DeviceID != nil && *ev.DeviceID == *e.ParentDeviceID {
			if port, ok := ev.Detail["local_port"].(string); ok && port != e.ParentPort {
				continue
			}
			return true
		}
	}
	return false
}

// lldpReported says a link carries LLDP evidence from its parent.
func lldpReported(e model.TopologyEdge) bool {
	for _, ev := range e.Evidence {
		if ev.Kind == "lldp_neighbor" && ev.Source == topology.SourceLLDP && ev.DeviceID != nil && e.ParentDeviceID != nil &&
			*ev.DeviceID == *e.ParentDeviceID {
			return true
		}
	}
	return false
}

// proposeCabling works out the view. It is pure: same input, same answer.
func proposeCabling(in cablingInput) cablingView {
	out := cablingView{At: in.At, ValidUntil: in.At, LeftOut: []cablingLeftOut{}, NotConsidered: []cablingNotConsidered{},
		CheckedEdges: []int64{}, Incomplete: []cablingIncomplete{}}
	edges := slices.Clone(in.Edges)
	slices.SortFunc(edges, func(a, b model.TopologyEdge) int { return cmp.Compare(a.ID, b.ID) })
	// A reading at or before this is not current (exclusive, so a judged
	// cable always leaves the view valid for some time after At).
	since := in.At - in.MaxAge
	// Two peers on one parent port cannot both be a direct cable, so neither
	// is judged. Every current measured peer counts, in the rack or not,
	// hidden by pins or not, and so does any peer the parent's LLDP read
	// reported there whatever its confidence (an address that resolves to two
	// devices is ambiguous, yet still a second neighbour on that port).
	peers := map[[2]string]map[string]bool{}
	for _, set := range [][]model.TopologyEdge{in.Raw, edges} {
		for _, e := range set {
			if e.LastSeen <= since || e.ParentPort == "" || cablingCable(e) != "" && !lldpReported(e) {
				continue
			}
			key := [2]string{e.ParentNode, e.ParentPort}
			if peers[key] == nil {
				peers[key] = map[string]bool{}
			}
			peers[key][e.ChildNode] = true
		}
	}
	valid := int64(0)
	expire := func(at int64) {
		if valid == 0 || at < valid {
			valid = at
		}
	}
	for _, e := range edges {
		if !in.Racked[e.ChildNode] || !in.Racked[e.ParentNode] {
			continue
		}
		skip := func(why string) {
			out.NotConsidered = append(out.NotConsidered, cablingNotConsidered{EdgeID: e.ID, ChildID: e.ChildNode,
				ParentID: e.ParentNode, Port: e.ParentPort, Confidence: e.Confidence, Why: why})
		}
		if why := cablingCable(e); why != "" {
			skip(why)
			continue
		}
		if len(peers[[2]string{e.ParentNode, e.ParentPort}]) > 1 {
			skip("shared_port")
			continue
		}
		if e.LastSeen <= since {
			skip("not_recent")
			continue
		}
		pid := *e.ParentDeviceID
		state := in.LLDP[pid]
		if !lldpConfirmed(e, state, since) {
			skip("lldp_unconfirmed")
			continue
		}
		res := in.Ports[pid]
		cur := cablingPort(res, e.ParentPort)
		if cur == nil || !portFresh(*cur) || cur.Link == "unknown" {
			skip("ports_unread")
			continue
		}
		out.Checked++
		out.CheckedEdges = append(out.CheckedEdges, e.ID)
		expire(state.ObservedAt + in.MaxAge)
		expire(in.At + *cur.FreshForSeconds*1000)
		if missing := portUnread(*cur, res); len(missing) > 0 {
			out.Incomplete = append(out.Incomplete, cablingIncomplete{EdgeID: e.ID, ChildID: e.ChildNode, ParentID: e.ParentNode,
				Port: e.ParentPort, Missing: missing})
		}
		reasons := portFaultWords(*cur)
		if len(reasons) == 0 {
			continue
		}
		why := "vlans_unread"
		switch {
		case in.SiteVLANs:
			why = "site_vlans"
		case !res.VLANsRead || cur.Bridge != "" && res.BridgeVLANs[cur.Bridge]:
			why = "device_vlans"
		}
		out.LeftOut = append(out.LeftOut, cablingLeftOut{EdgeID: e.ID, ChildID: e.ChildNode, ParentID: e.ParentNode,
			Port: e.ParentPort, Reasons: reasons, Why: why})
	}
	if valid > 0 {
		out.ValidUntil = valid
	}
	return out
}

// portUnread names the fault checks a port's last reading could not make:
// "duplex", "speed" or "expected speed" on a port that is up, and "port
// rules" when the alert state could not be read.
func portUnread(p SwitchPort, res *SwitchPortsResult) []string {
	var out []string
	if p.Link == "up" {
		if p.Duplex == nil {
			out = append(out, "duplex")
		}
		if p.SpeedMbps == nil {
			out = append(out, "speed")
		} else if p.ExpectedSpeedMbps == nil {
			out = append(out, "expected speed")
		}
	}
	if res.AlertsReason != "" {
		out = append(out, "port rules")
	}
	return out
}

// cablingPort is the parent's port a link names, from a complete, current DSA
// reading: a partial one may have left out the very port that is in use.
func cablingPort(res *SwitchPortsResult, iface string) *SwitchPort {
	if res == nil || res.Kind != "dsa" || res.Paused || res.State != "ok" {
		return nil
	}
	for i := range res.Ports {
		if res.Ports[i].Interface == iface {
			return &res.Ports[i]
		}
	}
	return nil
}

func portFresh(p SwitchPort) bool { return p.FreshForSeconds != nil && *p.FreshForSeconds > 0 }

// portFaultWords are the physical faults the last reading shows on a port a
// measured cable uses: half duplex, a speed below the expected one, or a
// flapping rule past its threshold.
func portFaultWords(p SwitchPort) []string {
	var out []string
	if p.Link == "up" && p.Duplex != nil && *p.Duplex == "half" {
		out = append(out, p.Interface+" negotiated half duplex at the last read.")
	}
	if p.Link == "up" && p.SpeedMbps != nil && p.ExpectedSpeedMbps != nil && *p.SpeedMbps < *p.ExpectedSpeedMbps {
		source := "the highest in the last 7 days"
		if p.ExpectedSpeedSource == "owner" {
			source = "the owner's setting"
		}
		out = append(out, fmt.Sprintf("%s negotiated %s at the last read; expected %s (%s).",
			p.Interface, mbpsWords(*p.SpeedMbps), mbpsWords(*p.ExpectedSpeedMbps), source))
	}
	for _, f := range p.Faults {
		if f.Condition == "port_flapping" && f.RuleState == "firing" {
			out = append(out, fmt.Sprintf("Port rule %q is firing: %s.", f.RuleName, strings.TrimSuffix(f.Text, ".")))
		}
	}
	return out
}

func mbpsWords(mbps int) string {
	if mbps >= 1000 && mbps%100 == 0 {
		g := fmt.Sprintf("%.1f", float64(mbps)/1000)
		return strings.TrimSuffix(g, ".0") + " Gb/s"
	}
	return fmt.Sprintf("%d Mb/s", mbps)
}

// rackCabling gathers cablingInput for the stored rack and works out the
// view. It reads the controller's database and held port reads only.
func (s *Server) rackCabling(ctx context.Context, rack *store.Rack) (cablingView, error) {
	at := s.now().UnixMilli()
	in := cablingInput{At: at, Racked: map[string]bool{}, LLDP: map[int64]model.TopologySourceObservation{},
		Ports: map[int64]*SwitchPortsResult{}, MaxAge: maxCurrentTopologySourceAge.Milliseconds()}
	if rack == nil {
		return proposeCabling(in), nil
	}
	devices, err := s.Store.Devices(ctx)
	if err != nil {
		return cablingView{}, err
	}
	slotted := map[string]bool{}
	for _, slot := range rack.Slots {
		slotted[slot.NodeID] = true
	}
	for _, d := range devices {
		if node := topology.DeviceNodeFor(d.MAC); d.Adopted() && slotted[node] {
			in.Racked[node] = true
		}
	}
	// One topology read serves the map's links here and every port view below.
	snap := &fdbSnapshot{}
	raw, states, err := snap.load(ctx, s.Store)
	if err != nil {
		return cablingView{}, err
	}
	pins, err := s.Store.TopologyPins(ctx)
	if err != nil {
		return cablingView{}, err
	}
	in.Raw = raw
	for _, st := range states {
		if st.Source == topology.SourceLLDP {
			in.LLDP[st.DeviceID] = st
		}
	}
	in.Edges, _ = topology.ApplyPins(topology.CurrentPresentationEdges(raw, states, at, in.MaxAge), pins,
		topology.RecentlyReported(at, in.MaxAge))
	in.SiteVLANs, err = s.Store.SiteHasVLANNetwork(ctx)
	if err != nil {
		return cablingView{}, err
	}
	// The port views of the parents of measured cables in the rack only.
	for _, e := range in.Edges {
		if !in.Racked[e.ChildNode] || !in.Racked[e.ParentNode] || cablingCable(e) != "" {
			continue
		}
		id := *e.ParentDeviceID
		if _, seen := in.Ports[id]; seen {
			continue
		}
		in.Ports[id] = s.cablingSwitchPorts(ctx, id, snap)
	}
	return proposeCabling(in), nil
}

// cablingSwitchPorts is one device's held port view with the port alerts the
// fault rules read (not the owner's order, the rates or what is behind each
// port). nil when there is none to give.
func (s *Server) cablingSwitchPorts(ctx context.Context, id int64, snap *fdbSnapshot) *SwitchPortsResult {
	if s.SwitchPorts == nil {
		return nil
	}
	res, err := s.SwitchPorts(ctx, id)
	if err != nil || res == nil || len(res.Ports) == 0 {
		return nil
	}
	s.addPortAlerts(ctx, res, snap)
	return res
}
