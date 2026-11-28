package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// The cable check (Phase 40, owner decision D40: off by default; moves since
// Phase 41). Worked out only when the rack is read with ?proposals=1, from
// what the controller already holds (the current topology and its source
// states, pins, the rack, the held port reads, the last 24 hours of links
// and link buckets for the parents it might advise on); it writes nothing
// and contacts no router.
//
// It finds the measured cables between two racked devices whose parent port
// shows a physical fault at its last read. For each, it proposes moving the
// cable to another port of the same parent only when every one of these
// holds for that port, and otherwise lists the cable with why not:
//
//   - Both ports are in the same bridge, and netifd reports that bridge as
//     filtering no VLAN with none configured, so every port in it carries
//     the same traffic. Membership is what netifd is configured to apply
//     (network.device status), not the kernel's VLAN table, and is labelled
//     so. A bridge that filters gives no move ("vlans_unknown"): netifd's
//     bridge-vlans leaves out VLANs set on a port's own device section and
//     those added while running, so equal entries do not prove equal ports.
//     "vlans_differ" is a free-looking port whose membership is not the same.
//   - Nothing says the other port is in use: its bridge's whole forwarding
//     table was read on the last topology cycle with every address on a
//     named port and none on this one (from that read itself), no bridge's
//     read and no stored link holds a wired address on a port it could not
//     name, no current, pinned or last-24-hour link names the port (a
//     recent Internet uplink counting as a link on its port), the history of the
//     parent's ports could be read and its port rules judged
//     ("usage_unknown"), and it is neither the WAN nor the upstream port.
//   - It is switched on with no link: the current port read gives IFF_UP=true
//     and no carrier, the newest completed link bucket agrees and is still
//     fresh, no link change was seen in the last hour, and no carrier was
//     recorded on it in the last 24 hours (link buckets, or a held netifd or
//     LuCI read). The latest LLDP sample names no neighbour on it. A port
//     switched off or in another bridge would need a setting
//     ("needs_setting"); none at all is "no_free_port".
//
// None of this proves nothing is plugged in: a cable to a switched-off
// device reads the same, so a move is advice to try, never a fact.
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
	// Moves are the proposed moves, one per faulty cable at most.
	Moves []cablingMove `json:"moves"`
	// LeftOut are measured cables with a port fault and no move, with why.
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

// cablingMove is one suggested move of a cable to another port on the same
// parent device, in the same bridge, with the same configured VLANs.
type cablingMove struct {
	ID             string `json:"id"`
	EdgeID         int64  `json:"edge_id"`
	ChildID        string `json:"child_id"`
	ParentID       string `json:"parent_id"`
	ParentDeviceID int64  `json:"parent_device_id"`
	FromPort       string `json:"from_port"`
	ToPort         string `json:"to_port"`
	// Reasons are the faults on FromPort, in words.
	Reasons []string `json:"reasons"`
	// VLANs is the configured membership both ports share.
	VLANs PortVLANs `json:"vlans"`
	// PortReadAt is the parent's newest port read, Unix seconds;
	// ToPortReadAt is the read behind ToPort's link state, Unix seconds.
	PortReadAt   *int64 `json:"port_read_at"`
	ToPortReadAt int64  `json:"to_port_read_at"`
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

// cablingLeftOut is a measured cable with a port fault and no move. Why is
// "vlans_unknown" (Detail says why the faulty port's configured VLANs are
// not known), "usage_unknown" (Detail says what could not be read),
// "vlans_differ", "needs_setting" or "no_free_port" (see the comment at the
// top of this file).
type cablingLeftOut struct {
	EdgeID   int64    `json:"edge_id"`
	ChildID  string   `json:"child_id"`
	ParentID string   `json:"parent_id"`
	Port     string   `json:"port"`
	Reasons  []string `json:"reasons"`
	Why      string   `json:"why"`
	Detail   string   `json:"detail,omitempty"`
}

// cablingNotConsidered is a link between two racked devices that is not
// judged. Why is the confidence ("inferred", "ambiguous", "pinned"), or
// "not_wired", "no_port" (the link names no parent port), "shared_port"
// (more than one measured or LLDP-reported peer on the same parent port, in
// the rack or not, or more than one neighbour in the parent's LLDP read there),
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
	// Pins are the owner's pins: each names a port whether or not the
	// routers have seen it.
	Pins []model.TopologyPin
	// LLDP is each device's latest LLDP source state, by device id.
	LLDP map[int64]model.TopologySourceObservation
	// Ports are the parents' port views (neighbours and alerts added), by
	// device id; nil or absent when the device's ports could not be read.
	Ports map[int64]*SwitchPortsResult
	// History is, by parent node, every port a link named in the last 24
	// hours; read only for parents with a faulty port, and a parent absent
	// from HistoryRead was not read. CarrierSeen is, by parent device id,
	// each port a link bucket in the last 24 hours saw carrier on; a parent
	// absent from it was not read.
	History     map[string]map[string]bool
	HistoryRead map[string]bool
	CarrierSeen map[int64]map[string]bool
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
// still sees the address, so neither the link's own freshness nor its
// evidence is enough: the remote MAC its LLDP evidence names must be in the
// sample the parent's last topology cycle held for that port (res.LLDPSeen).
func lldpConfirmed(e model.TopologyEdge, state model.TopologySourceObservation, res *SwitchPortsResult, since int64) bool {
	if state.State != model.TopologySourceObserved || state.ObservedAt <= since || e.LastSeen < state.ObservedAt ||
		res.LLDPAt <= since {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Kind == "lldp_neighbor" && ev.Source == topology.SourceLLDP && ev.DeviceID != nil && *ev.DeviceID == *e.ParentDeviceID {
			if port, ok := ev.Detail["local_port"].(string); ok && port != e.ParentPort {
				continue
			}
			if mac, ok := ev.Detail["remote_mac"].(string); ok && res.LLDPSeen[e.ParentPort][mac] {
				return true
			}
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
	out := cablingView{At: in.At, ValidUntil: in.At, Moves: []cablingMove{}, LeftOut: []cablingLeftOut{},
		NotConsidered: []cablingNotConsidered{}, CheckedEdges: []int64{}, Incomplete: []cablingIncomplete{}}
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
	used, unnamed := cablingUsage(in)
	valid := int64(0)
	expire := func(at int64) {
		if valid == 0 || at < valid {
			valid = at
		}
	}
	taken := map[string]map[string]bool{}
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
		res := in.Ports[pid]
		if res == nil {
			skip("ports_unread")
			continue
		}
		if !lldpConfirmed(e, state, res, since) {
			skip("lldp_unconfirmed")
			continue
		}
		// The same LLDP read named another neighbour on this port (another
		// chassis, or another port of the same one): whatever the map made of
		// it, two peers there cannot both be this cable.
		if len(res.LLDPSeen[e.ParentPort]) > 1 || res.LLDPNeighbors[e.ParentPort] > 1 {
			skip("shared_port")
			continue
		}
		cur := cablingPort(res, e.ParentPort)
		if cur == nil || !portFresh(*cur) || cur.Link == "unknown" {
			skip("ports_unread")
			continue
		}
		out.Checked++
		out.CheckedEdges = append(out.CheckedEdges, e.ID)
		expire(state.ObservedAt + in.MaxAge)
		expire(res.LLDPAt + in.MaxAge)
		expire(in.At + *cur.FreshForSeconds*1000)
		if missing := portUnread(*cur, res); len(missing) > 0 {
			out.Incomplete = append(out.Incomplete, cablingIncomplete{EdgeID: e.ID, ChildID: e.ChildNode, ParentID: e.ParentNode,
				Port: e.ParentPort, Missing: missing})
		}
		reasons := portFaultWords(*cur)
		if len(reasons) == 0 {
			continue
		}
		leave := func(why, detail string) {
			out.LeftOut = append(out.LeftOut, cablingLeftOut{EdgeID: e.ID, ChildID: e.ChildNode, ParentID: e.ParentNode,
				Port: e.ParentPort, Reasons: reasons, Why: why, Detail: detail})
		}
		if cur.VLANs == nil || !cur.VLANs.Known {
			detail := "The port's VLANs were not read."
			if cur.VLANs != nil && cur.VLANs.Reason != "" {
				detail = cur.VLANs.Reason
			}
			leave("vlans_unknown", detail)
			continue
		}
		if cur.VLANs.Bridge != cur.Bridge {
			leave("vlans_unknown", "The VLAN reading names the bridge "+cmp.Or(cur.VLANs.Bridge, "(none)")+
				" and the port reading "+cmp.Or(cur.Bridge, "(none)")+", so they are not one reading.")
			continue
		}
		if !cur.VLANs.Unfiltered {
			// netifd's bridge-vlans leaves out VLANs set on a port's own
			// device section and those added while running (bridge.c
			// bridge_member_add_extra_vlans, bridge_hotplug_set_member_vlans),
			// so on a bridge that filters, two equal entries do not prove two
			// equal ports. A bridge that filters no VLAN applies none of them.
			leave("vlans_unknown", cur.VLANs.Bridge+" filters VLANs, and netifd's status of such a bridge does not show "+
				"VLANs set on a port's own device or added while it runs, so two ports cannot be shown to match.")
			continue
		}
		if why := usageUnknown(in, res, cur, e.ParentNode, unnamed); why != "" {
			leave("usage_unknown", why)
			continue
		}
		var free *SwitchPort
		vlansDiffer, needsSetting := false, false
		// lent is a port that would have been free but an earlier move in
		// this response already goes there.
		lent := ""
		for i := range res.Ports {
			p := &res.Ports[i]
			if p.Interface == "" || p.Interface == cur.Interface || used[e.ParentNode][p.Interface] ||
				res.FDBOccupied[cur.Bridge][p.Interface] || res.FDBSeen[p.Interface] || len(res.LLDPSeen[p.Interface]) > 0 || !emptyPort(*p, in, pid) {
				continue
			}
			switch {
			case p.Link == "disabled" || p.Link == "down" && p.AdminUp && p.LastDown && p.Bridge != cur.Bridge:
				needsSetting = true
			case p.Link != "down" || !p.AdminUp || !p.LinkFromLuCI || !p.LastDown || p.LastDownUntil <= in.At || p.ReadAt == 0:
				// Admin state unknown or not from the same sample as the link state, or the newest bucket does not
				// agree or is no longer fresh: not free.
			case !res.FDBCovered[cur.Bridge][p.Interface]:
				// The last forwarding-table read of the bridge did not name the port (it joined since): not known
				// to be empty.
			case !SameVLANs(cur.VLANs, p.VLANs):
				vlansDiffer = true
			case taken[e.ParentNode][p.Interface]:
				lent = cmp.Or(lent, p.Interface)
			case free == nil:
				free = p
			}
		}
		switch {
		case free != nil:
			if taken[e.ParentNode] == nil {
				taken[e.ParentNode] = map[string]bool{}
			}
			taken[e.ParentNode][free.Interface] = true
			expire(in.At + *free.FreshForSeconds*1000)
			expire(free.LastDownUntil)
			expire(res.FDBCoveredAt + in.MaxAge)
			out.Moves = append(out.Moves, cablingMove{
				ID: fmt.Sprintf("move:%d", e.ID), EdgeID: e.ID, ChildID: e.ChildNode, ParentID: e.ParentNode,
				ParentDeviceID: pid, FromPort: cur.Interface, ToPort: free.Interface, Reasons: reasons,
				VLANs: *cur.VLANs, PortReadAt: res.ReadAt, ToPortReadAt: free.ReadAt / 1000,
			})
		case lent != "":
			// The detail names the move that took the port, by its port pair.
			for _, m := range out.Moves {
				if m.ParentID == e.ParentNode && m.ToPort == lent {
					leave("no_free_port", "The eligible port "+lent+" is already the suggested destination for the cable on "+m.FromPort+".")
					break
				}
			}
		case vlansDiffer:
			leave("vlans_differ", "")
		case needsSetting:
			leave("needs_setting", "")
		default:
			leave("no_free_port", "")
		}
	}
	if valid > 0 {
		out.ValidUntil = valid
	}
	return out
}

// cablingUsage is, by parent node, every port a current, pinned or
// last-24-hour link names (never offered as free), and the parent nodes
// whose current links place a wired address on a port they could not name
// (which may be any of that device's ports).
func cablingUsage(in cablingInput) (used map[string]map[string]bool, unnamed map[string]bool) {
	used, unnamed = map[string]map[string]bool{}, map[string]bool{}
	use := func(parent, port string) {
		if port == "" {
			return
		}
		if used[parent] == nil {
			used[parent] = map[string]bool{}
		}
		used[parent][port] = true
	}
	for _, set := range [][]model.TopologyEdge{in.Raw, in.Edges} {
		for _, e := range set {
			if e.ParentNode == topology.InternetNode {
				// An uplink's parent_port is its child's own WAN-side port.
				use(e.ChildNode, e.ParentPort)
				continue
			}
			use(e.ParentNode, e.ParentPort)
		}
	}
	for _, p := range in.Pins {
		use(p.ParentNode, p.ParentPort)
	}
	for parent, ports := range in.History {
		for port := range ports {
			if port == "" {
				// A wired link in the last 24 hours on a port the forwarding
				// table could not name: it may have been on any port.
				unnamed[parent] = true
				continue
			}
			use(parent, port)
		}
	}
	for _, e := range in.Raw {
		if e.ParentPort == "" && e.Medium != "wireless" && strings.HasPrefix(e.ParentNode, "device:") {
			unnamed[e.ParentNode] = true
		}
	}
	return used, unnamed
}

// usageUnknown says why no port of the faulty port's bridge can be called
// free, or "" when the usage reads cover it.
func usageUnknown(in cablingInput, res *SwitchPortsResult, cur *SwitchPort, parent string, unnamed map[string]bool) string {
	switch {
	case !in.HistoryRead[parent]:
		return "The last 24 hours of links on this device could not be read."
	case in.CarrierSeen[res.DeviceID] == nil:
		return "The last 24 hours of link readings on this device could not be read."
	case res.AlertsReason != "":
		return "The port rules could not be judged (" + res.AlertsReason + "), so a port's faults are not known."
	case unnamed[parent] || res.FDBUnmapped:
		return "The forwarding table holds, or held in the last 24 hours, an address on a port it could not name, which may be any port."
	case res.FDBCleanSince == 0 || res.FDBCleanSince > in.At-maxTopologyLastKnownAge.Milliseconds():
		// An address the forwarding table could not place is never written to
		// the link history, so that history covers the day only when every
		// read in it placed every address.
		return "The forwarding table has not been read, with every address on a named port, for the whole of the last 24 " +
			"hours (since the controller started, a read failed or an address could not be placed), so a port used in that time may not be on record."
	case cur.Bridge == "" || res.FDBCovered[cur.Bridge] == nil || res.FDBCoveredAt+in.MaxAge <= in.At:
		return "The last forwarding-table read did not cover the whole bridge " + cmp.Or(cur.Bridge, "(none)") + "."
	case !res.FDBCovered[cur.Bridge][cur.Interface]:
		return "The last forwarding-table read of " + cur.Bridge + " did not include " + cur.Interface + "."
	}
	return ""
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

// emptyPort is what "free" rests on apart from the link and admin state,
// bridge and VLANs: a fresh reading, not the WAN port, a current
// forwarding-table read that holds no address on it, no link change in the
// last hour, no port rule past its threshold, not marked by the owner as one
// to keep empty, and no carrier recorded on it in the last 24 hours, by the
// link buckets or by a held netifd or LuCI read.
func emptyPort(p SwitchPort, in cablingInput, pid int64) bool {
	seen, read := in.CarrierSeen[pid]
	return portFresh(p) && !p.WAN && !p.Upstream && p.ConnectedReason == "" && len(p.ConnectedTo) == 0 &&
		p.Transitions != nil && *p.Transitions == 0 && len(p.Faults) == 0 && !p.AlertSetting.ExpectEmpty &&
		read && !seen[p.Key] && (p.CarrierAt == 0 || p.CarrierAt <= in.At-maxTopologyLastKnownAge.Milliseconds())
}

// portUnread names the fault checks a port's last reading could not make:
// "duplex", "speed" or "expected speed" on a port that is up, speed and
// duplex on one that is not (a recent LLDP read can still place a cable on
// a port a newer read finds down or disabled, and no fault there is then
// known), and "port rules" when the alert state could not be read.
func portUnread(p SwitchPort, res *SwitchPortsResult) []string {
	var out []string
	if p.Link != "up" {
		out = append(out, "speed and duplex (the port read "+p.Link+")")
	} else {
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
// view. It reads the controller's database and held port reads only; the
// 24-hour reads are made only for parents with a port fault now.
func (s *Server) rackCabling(ctx context.Context, rack *store.Rack) (cablingView, error) {
	at := s.now().UnixMilli()
	in := cablingInput{At: at, Racked: map[string]bool{}, LLDP: map[int64]model.TopologySourceObservation{},
		Ports: map[int64]*SwitchPortsResult{}, History: map[string]map[string]bool{}, HistoryRead: map[string]bool{},
		CarrierSeen: map[int64]map[string]bool{}, MaxAge: maxCurrentTopologySourceAge.Milliseconds()}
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
	if in.Pins, err = s.Store.TopologyPins(ctx); err != nil {
		return cablingView{}, err
	}
	in.Raw = raw
	for _, st := range states {
		if st.Source == topology.SourceLLDP {
			in.LLDP[st.DeviceID] = st
		}
	}
	in.Edges, _ = topology.ApplyPins(topology.CurrentPresentationEdges(raw, states, at, in.MaxAge), in.Pins,
		topology.RecentlyReported(at, in.MaxAge))
	// The port views of the parents of measured cables in the rack only.
	parentNode := map[int64]string{}
	for _, e := range in.Edges {
		if !in.Racked[e.ChildNode] || !in.Racked[e.ParentNode] || cablingCable(e) != "" {
			continue
		}
		id := *e.ParentDeviceID
		if _, seen := in.Ports[id]; seen {
			continue
		}
		in.Ports[id] = s.cablingSwitchPorts(ctx, id, snap)
		parentNode[id] = e.ParentNode
	}
	// The 24-hour reads, for the parents with a port fault now: their used
	// ports (distinct pairs, one query) and their link buckets.
	from := at - maxTopologyLastKnownAge.Milliseconds()
	var nodes []string
	for id, res := range in.Ports {
		if res == nil || !slices.ContainsFunc(res.Ports, func(p SwitchPort) bool { return len(portFaultWords(p)) > 0 }) {
			continue
		}
		nodes = append(nodes, parentNode[id])
		// Widened by a bucket at each end, so a five-minute bucket that
		// straddles the 24-hour cutoff, or the newest one, still vetoes.
		bucket := (5 * time.Minute).Milliseconds()
		if seen, err := s.Store.SeriesMaxima(ctx, id, string(telemetry.KindPortCarrier), from-bucket, at+bucket); err == nil {
			in.CarrierSeen[id] = map[string]bool{}
			for key, max := range seen {
				if max >= 1 {
					in.CarrierSeen[id][key] = true
				}
			}
		}
	}
	if len(nodes) > 0 {
		slices.Sort(nodes)
		if used, err := s.Store.TopologyPortsUsedBetween(ctx, nodes, topology.InternetNode, from, at); err == nil {
			in.History = used
			for _, node := range nodes {
				in.HistoryRead[node] = true
			}
		}
	}
	return proposeCabling(in), nil
}

// cablingSwitchPorts is one device's held port view with what the check
// reads: what is behind each port, the port alerts and each port's
// configured VLANs (not the owner's order or the rates). nil when there is
// none to give. A port whose VLANs could not be read has none, which the
// check takes as not known; so does every port when a poll was kept between
// the port view and the VLAN read, which would otherwise join two holdings.
func (s *Server) cablingSwitchPorts(ctx context.Context, id int64, snap *fdbSnapshot) *SwitchPortsResult {
	if s.SwitchPorts == nil {
		return nil
	}
	res, err := s.SwitchPorts(ctx, id)
	if err != nil || res == nil || len(res.Ports) == 0 {
		return nil
	}
	if err := s.addPortNeighbours(ctx, res, snap); err != nil {
		return nil
	}
	s.addPortAlerts(ctx, res, snap)
	if s.PortVLANs != nil && res.Kind == "dsa" {
		if vlans, err := s.PortVLANs(ctx, id); err == nil {
			for i := range res.Ports {
				if v := vlans[res.Ports[i].Interface]; v != nil && v.HeldGen == res.HeldGen {
					res.Ports[i].VLANs = v
				}
			}
		}
	}
	return res
}
