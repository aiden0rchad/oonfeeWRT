package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

const (
	cabCore  = "device:02:00:00:00:40:01"
	cabAnnex = "device:02:00:00:00:40:02"
	cabAP    = "device:02:00:00:00:40:03"
	cabOut   = "device:02:00:00:00:40:09"
	cabAt    = int64(10_000_000)
	cabAge   = int64(31 * 60_000)
)

func cabPort(iface, link string, edit ...func(*SwitchPort)) SwitchPort {
	fresh, none := int64(600), 0
	p := SwitchPort{Key: iface, Name: iface, Interface: iface, Link: link, Bridge: "br-lan", FreshForSeconds: &fresh, Faults: []PortFault{},
		ConnectedTo: []PortNeighbour{}, Transitions: &none, AdminUp: link != "disabled", LastDown: link == "down",
		VLANs: &PortVLANs{Known: true, Bridge: "br-lan", Unfiltered: true, Members: []PortVLAN{}}}
	if p.LastDown {
		p.LastDownUntil = cabAt + 3_600_000
	}
	if link != "unknown" {
		p.ReadAt, p.LinkFromLuCI = cabAt-60_000, true
	}
	if link == "up" {
		full, gig := "full", 1000
		p.Duplex, p.SpeedMbps, p.ExpectedSpeedMbps, p.ExpectedSpeedSource = &full, &gig, &gig, "history"
	}
	for _, e := range edit {
		e(&p)
	}
	return p
}

// cabEdge is a link the parent (device 1) reported by LLDP at cabAt, the
// child's address seen on the port.
func cabEdge(id int64, parent, child, port, confidence string) model.TopologyEdge {
	pid := int64(1)
	return model.TopologyEdge{ID: id, ChildNode: child, ParentNode: parent, ParentDeviceID: &pid, ParentPort: port,
		Medium: "wired", Confidence: confidence, Ambiguities: []string{}, LastSeen: cabAt,
		Evidence: []model.TopologyEvidence{{Kind: "lldp_neighbor", Source: topology.SourceLLDP, DeviceID: &pid,
			Detail: map[string]any{"local_port": port, "remote_mac": strings.TrimPrefix(child, "device:")}}}}
}

func halfDuplex(p *SwitchPort) { half := "half"; p.Duplex = &half }

// cabInput holds the parent's last LLDP read as seeing each given link's
// child on its port.
func cabInput(edges []model.TopologyEdge, ports ...SwitchPort) cablingInput {
	read := int64(1_795_000_000)
	seen := map[string]map[string]bool{}
	for _, e := range edges {
		if seen[e.ParentPort] == nil {
			seen[e.ParentPort] = map[string]bool{}
		}
		seen[e.ParentPort][strings.TrimPrefix(e.ChildNode, "device:")] = true
	}
	covered := map[string]bool{}
	for _, p := range ports {
		covered[p.Interface] = true
	}
	return cablingInput{At: cabAt, MaxAge: cabAge, Racked: map[string]bool{cabCore: true, cabAnnex: true, cabAP: true}, Edges: edges,
		LLDP: map[int64]model.TopologySourceObservation{1: {DeviceID: 1, Source: topology.SourceLLDP, State: model.TopologySourceObserved, ObservedAt: cabAt}},
		Ports: map[int64]*SwitchPortsResult{1: {DeviceID: 1, Kind: "dsa", State: "ok", ReadAt: &read, Ports: ports,
			FDBCovered: map[string]map[string]bool{"br-lan": covered}, FDBCoveredAt: cabAt, FDBCleanSince: cabAt - 25*3_600_000,
			LLDPSeen: seen, LLDPAt: cabAt}},
		History: map[string]map[string]bool{}, HistoryRead: map[string]bool{cabCore: true}, CarrierSeen: map[int64]map[string]bool{1: {}}}
}

func cabLeft(v cablingView) []string {
	var out []string
	for _, l := range v.LeftOut {
		out = append(out, l.Port+" "+l.Why)
	}
	return out
}

func cabMoves(v cablingView) []string {
	var out []string
	for _, m := range v.Moves {
		out = append(out, m.FromPort+">"+m.ToPort)
	}
	return out
}

func cabWhys(items []cablingNotConsidered) []string {
	var out []string
	for _, n := range items {
		out = append(out, n.Why)
	}
	return out
}

// A measured cable whose port shows a fault is moved to a free-looking port of the same parent only when that port
// has the same configured VLANs, sits in the same bridge, is switched on with no link (and the newest bucket agrees),
// and nothing says it is in use. A healthy port is judged and gets nothing. The view expires with the oldest reading
// behind it, the destination's and the forwarding-table read's included.
func TestCableCheckMovesOnlyToAPortWithTheSameConfiguredVLANs(t *testing.T) {
	slow := func(p *SwitchPort) { hundred := 100; p.SpeedMbps = &hundred; p.ExpectedSpeedSource = "owner" }
	flapping := func(p *SwitchPort) {
		p.Faults = []PortFault{{RuleName: "Core flapping", Condition: "port_flapping", RuleState: "firing", Text: "lan2: at least 6 link changes seen between polls"}}
	}
	edges := []model.TopologyEdge{cabEdge(1, cabCore, cabAnnex, "lan1", "measured"), cabEdge(2, cabCore, cabAP, "lan2", "measured")}
	in := cabInput(edges, cabPort("lan1", "up", slow, halfDuplex), cabPort("lan2", "up", flapping), cabPort("lan3", "down"))
	in.LLDP[1] = model.TopologySourceObservation{State: model.TopologySourceObserved, ObservedAt: cabAt - 60_000}
	stale := int64(120)
	in.Ports[1].Ports[2].FreshForSeconds = &stale
	got := proposeCabling(in)
	// One free port, two faulty cables: the first takes it and the second is told there is none left.
	if got.Checked != 2 || !slices.Equal(cabMoves(got), []string{"lan1>lan3"}) || !slices.Equal(cabLeft(got), []string{"lan2 no_free_port"}) {
		t.Fatalf("got %+v", got)
	}
	if m := got.Moves[0]; !m.VLANs.Unfiltered || m.ChildID != cabAnnex || !slices.Equal(m.Reasons, []string{
		"lan1 negotiated half duplex at the last read.",
		"lan1 negotiated 100 Mb/s at the last read; expected 1 Gb/s (the owner's setting).",
	}) {
		t.Fatalf("move = %+v", m)
	}
	if got.LeftOut[0].Reasons[0] != `Port rule "Core flapping" is firing: lan2: at least 6 link changes seen between polls.` {
		t.Fatalf("lan2 = %+v", got.LeftOut[0])
	}
	// lan3's read stays current for 120 s.
	if got.ValidUntil != cabAt+120_000 {
		t.Fatalf("valid until %d", got.ValidUntil)
	}
	// The destination's newest down bucket stops being fresh first: the view ends with it.
	in.Ports[1].Ports[2].LastDownUntil = cabAt + 60_000
	if got := proposeCabling(in); got.ValidUntil != cabAt+60_000 {
		t.Fatalf("valid until %d with the bucket ending first", got.ValidUntil)
	}

	filtered := func(pvid int, members ...PortVLAN) func(*SwitchPort) {
		return func(p *SwitchPort) {
			p.VLANs = &PortVLANs{Known: true, Bridge: "br-lan", Members: members, PVID: pvid}
		}
	}
	lan := []PortVLAN{{ID: 1}, {ID: 10, Tagged: true}}
	for name, tc := range map[string]struct {
		edit func(*cablingInput)
		want string
	}{
		// On a bridge that filters, netifd's bridge-vlans does not show every VLAN a port has, so equal entries are
		// never taken as equal ports.
		"same filtered VLANs": {func(in *cablingInput) {
			filtered(1, lan...)(&in.Ports[1].Ports[0])
			filtered(1, lan...)(&in.Ports[1].Ports[1])
		}, "vlans_unknown"},
		"other tagged VLANs": {func(in *cablingInput) {
			filtered(1, lan...)(&in.Ports[1].Ports[0])
			filtered(1, PortVLAN{ID: 1}, PortVLAN{ID: 20, Tagged: true})(&in.Ports[1].Ports[1])
		}, "vlans_unknown"},
		"filtered against unfiltered": {func(in *cablingInput) { filtered(1, lan...)(&in.Ports[1].Ports[1]) }, "vlans_differ"},
		"destination unknown":         {func(in *cablingInput) { in.Ports[1].Ports[1].VLANs = &PortVLANs{Bridge: "br-lan", Reason: "x"} }, "vlans_differ"},
		"faulty port unknown": {func(in *cablingInput) {
			in.Ports[1].Ports[0].VLANs = &PortVLANs{Bridge: "br-lan", Reason: "netifd's device status was not read on the last poll."}
		}, "vlans_unknown"},
		"history unread":   {func(in *cablingInput) { in.HistoryRead = map[string]bool{} }, "usage_unknown"},
		"buckets unread":   {func(in *cablingInput) { in.CarrierSeen = map[int64]map[string]bool{} }, "usage_unknown"},
		"bridge uncovered": {func(in *cablingInput) { delete(in.Ports[1].FDBCovered, "br-lan") }, "usage_unknown"},
		"other bridge only covered": {func(in *cablingInput) {
			in.Ports[1].FDBCovered = map[string]map[string]bool{"br-guest": {"lan1": true, "lan3": true}}
		}, "usage_unknown"},
		// The faulty port, or the free-looking one, joined the bridge after the last forwarding-table read.
		"faulty port not in the fdb read": {func(in *cablingInput) { delete(in.Ports[1].FDBCovered["br-lan"], "lan1") }, "usage_unknown"},
		"free port not in the fdb read":   {func(in *cablingInput) { delete(in.Ports[1].FDBCovered["br-lan"], "lan3") }, "no_free_port"},
		"coverage old":                    {func(in *cablingInput) { in.Ports[1].FDBCoveredAt = cabAt - cabAge }, "usage_unknown"},
		"rules unread":                    {func(in *cablingInput) { in.Ports[1].AlertsReason = "The stored port readings could not be read" }, "usage_unknown"},
		"in the fdb read": {func(in *cablingInput) {
			in.Ports[1].FDBOccupied = map[string]map[string]bool{"br-lan": {"lan3": true}}
		}, "no_free_port"},
		"upstream": {func(in *cablingInput) { in.Ports[1].Ports[1].Upstream = true }, "no_free_port"},
		"unnamed address": {func(in *cablingInput) {
			in.Raw = []model.TopologyEdge{{ChildNode: "client:02:00:00:00:00:99", ParentNode: cabCore, Medium: "wired", LastSeen: cabAt}}
		}, "usage_unknown"},
		"admin unknown": {func(in *cablingInput) { in.Ports[1].Ports[1].AdminUp = false }, "no_free_port"},
		"bucket up":     {func(in *cablingInput) { in.Ports[1].Ports[1].LastDown = false }, "no_free_port"},
		// A netifd status newer than the IFF_UP flag: the port may have been switched off in between.
		"link newer than admin flag": {func(in *cablingInput) { in.Ports[1].Ports[1].LinkFromLuCI = false }, "no_free_port"},
		"carrier in the day":         {func(in *cablingInput) { in.CarrierSeen[1] = map[string]bool{"lan3": true} }, "no_free_port"},
		"netifd carrier":             {func(in *cablingInput) { in.Ports[1].Ports[1].CarrierAt = cabAt - 3_600_000 }, "no_free_port"},
		"old netifd carrier": {func(in *cablingInput) {
			in.Ports[1].Ports[1].CarrierAt = cabAt - maxTopologyLastKnownAge.Milliseconds()
		}, "move"},
		"no hour of buckets": {func(in *cablingInput) { in.Ports[1].Ports[1].Transitions = nil }, "no_free_port"},
		"link last day":      {func(in *cablingInput) { in.History = map[string]map[string]bool{cabCore: {"lan3": true}} }, "no_free_port"},
		"pinned":             {func(in *cablingInput) { in.Pins = []model.TopologyPin{{ParentNode: cabCore, ParentPort: "lan3"}} }, "no_free_port"},
		"something behind": {func(in *cablingInput) {
			in.Ports[1].Ports[1].ConnectedTo = []PortNeighbour{{Node: "client:02:00:00:00:00:98"}}
		}, "no_free_port"},
		"fdb unknown": {func(in *cablingInput) { in.Ports[1].Ports[1].ConnectedReason = "unknown" }, "no_free_port"},
		"keep empty":  {func(in *cablingInput) { in.Ports[1].Ports[1].AlertSetting.ExpectEmpty = true }, "no_free_port"},
		"wan":         {func(in *cablingInput) { in.Ports[1].Ports[1].WAN = true }, "no_free_port"},
		"disabled":    {func(in *cablingInput) { in.Ports[1].Ports[1].Link, in.Ports[1].Ports[1].AdminUp = "disabled", false }, "needs_setting"},
		"other bridge": {func(in *cablingInput) {
			in.Ports[1].Ports[1].Bridge = "br-guest"
			in.Ports[1].Ports[1].VLANs.Bridge = "br-guest"
		}, "needs_setting"},
		// Port and VLAN readings that name different bridges are two holdings, not one reading.
		"vlans from another holding": {func(in *cablingInput) { in.Ports[1].Ports[0].VLANs.Bridge = "br-guest" }, "vlans_unknown"},
		// Any bridge's read with an address on an unnamed port: that address may be on the destination.
		"unmapped address in the held read": {func(in *cablingInput) { in.Ports[1].FDBUnmapped = true }, "usage_unknown"},
		// The forwarding table has not been read, every address placed, for the whole day (a restart, a failed read or
		// an unplaced address since): an address it could not place is never in the link history.
		"fdb run under a day": {func(in *cablingInput) { in.Ports[1].FDBCleanSince = cabAt - 23*3_600_000 }, "usage_unknown"},
		"fdb run broken":      {func(in *cablingInput) { in.Ports[1].FDBCleanSince = 0 }, "usage_unknown"},
		// A link in the last 24 hours on a port the forwarding table could not name: it may have been the destination.
		"unnamed link in the day": {func(in *cablingInput) { in.History[cabCore] = map[string]bool{"": true} }, "usage_unknown"},
		// The latest LLDP sample saw a neighbour on the destination before any link to it was stored.
		"lldp neighbour on destination": {func(in *cablingInput) {
			in.Ports[1].LLDPSeen["lan3"] = map[string]bool{"02:00:00:00:00:97": true}
		}, "no_free_port"},
		"down bucket no longer fresh": {func(in *cablingInput) { in.Ports[1].Ports[1].LastDownUntil = cabAt }, "no_free_port"},
		// A closed Internet uplink of the parent within the day, stored under the synthetic node, names its port.
		"recent uplink": {func(in *cablingInput) {
			in.Raw = append(in.Raw, model.TopologyEdge{ChildNode: cabCore, ParentNode: topology.InternetNode, ParentPort: "lan3",
				Medium: "uplink", LastSeen: cabAt - 3_600_000})
		}, "no_free_port"},
	} {
		in := cabInput(edges[:1], cabPort("lan1", "up", halfDuplex), cabPort("lan3", "down"))
		tc.edit(&in)
		got := proposeCabling(in)
		if tc.want == "move" {
			if !slices.Equal(cabMoves(got), []string{"lan1>lan3"}) {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got.Moves) != 0 || !slices.Equal(cabLeft(got), []string{"lan1 " + tc.want}) {
			t.Errorf("%s: want %s, got %+v", name, tc.want, got)
		}
		if name == "faulty port unknown" && got.LeftOut[0].Detail != "netifd's device status was not read on the last poll." {
			t.Errorf("%s: detail %q", name, got.LeftOut[0].Detail)
		}
	}

	in = cabInput(edges[:1], cabPort("lan1", "up"), cabPort("lan3", "down"))
	if got := proposeCabling(in); got.Checked != 1 || len(got.LeftOut)+len(got.Moves) != 0 || len(got.Incomplete) != 0 || !slices.Equal(got.CheckedEdges, []int64{1}) {
		t.Fatalf("healthy: %+v", got)
	}
	// A port read with no speed or duplex, or no alert state, is judged on what it has and says what it lacked.
	in = cabInput(edges[:1], cabPort("lan1", "up", func(p *SwitchPort) { p.Duplex, p.SpeedMbps = nil, nil }))
	in.Ports[1].AlertsReason = "the alert rules could not be read"
	if got := proposeCabling(in); got.Checked != 1 || len(got.LeftOut) != 0 || len(got.Incomplete) != 1 ||
		!slices.Equal(got.Incomplete[0].Missing, []string{"duplex", "speed", "port rules"}) {
		t.Fatalf("incomplete: %+v", got)
	}
	if got := proposeCabling(cabInput(nil)); got.ValidUntil != cabAt || got.Checked != 0 {
		t.Fatalf("nothing judged: %+v", got)
	}
	// At exactly the window's edge the LLDP read is no longer current, so nothing is judged with no time left.
	in = cabInput(edges[:1], cabPort("lan1", "up", halfDuplex))
	in.LLDP[1] = model.TopologySourceObservation{State: model.TopologySourceObserved, ObservedAt: cabAt - cabAge}
	in.Edges[0].LastSeen = cabAt - cabAge
	if got := proposeCabling(in); got.Checked != 0 {
		t.Fatalf("at the edge: %+v", got)
	}
}

// An inferred, ambiguous or pinned link, a measured one marked with an ambiguity or not a cable, one leaving the rack,
// one whose port has another measured peer (even outside the rack), one not seen lately, one the parent's latest LLDP
// read does not confirm, and one with no complete fresh port read are never judged, however faulty the port.
func TestProposedCablingJudgesOnlyConfirmedMeasuredCablesInTheRack(t *testing.T) {
	ambiguousMeasured := cabEdge(4, cabCore, cabAP, "lan4", "measured")
	ambiguousMeasured.Ambiguities = []string{"also on lan9"}
	wireless := cabEdge(5, cabCore, cabAP, "lan5", "measured")
	wireless.Medium = "wireless"
	in := cabInput([]model.TopologyEdge{
		cabEdge(1, cabCore, cabAnnex, "lan1", "inferred"), cabEdge(2, cabCore, cabAnnex, "lan2", "ambiguous"),
		cabEdge(3, cabCore, cabAP, "lan3", topology.ConfidencePinned), ambiguousMeasured, wireless,
		cabEdge(6, cabCore, cabOut, "lan6", "measured"),
	}, cabPort("lan1", "up", halfDuplex), cabPort("lan2", "up", halfDuplex), cabPort("lan3", "up", halfDuplex),
		cabPort("lan4", "up", halfDuplex), cabPort("lan5", "up", halfDuplex), cabPort("lan6", "up", halfDuplex))
	got := proposeCabling(in)
	if len(got.LeftOut) != 0 || got.Checked != 0 {
		t.Fatalf("got %+v", got)
	}
	if want := []string{"inferred", "ambiguous", "pinned", "ambiguous", "not_wired"}; !slices.Equal(cabWhys(got.NotConsidered), want) {
		t.Fatalf("not considered = %v, want %v", cabWhys(got.NotConsidered), want)
	}

	one := []model.TopologyEdge{cabEdge(1, cabCore, cabAnnex, "lan1", "measured")}
	noLLDP := one[0]
	noLLDP.Evidence = []model.TopologyEvidence{{Kind: "bridge_fdb", Source: topology.SourceBridgeFDB, DeviceID: noLLDP.ParentDeviceID}}
	for want, edit := range map[string]func(*cablingInput){
		// A second measured peer on lan1, outside the rack and absent from the drawn links.
		"shared_port": func(in *cablingInput) { in.Raw = []model.TopologyEdge{cabEdge(9, cabCore, cabOut, "lan1", "measured")} },
		// A second neighbour the parent's LLDP read saw on lan1, ambiguous (its address names two devices).
		"shared ambiguous": func(in *cablingInput) {
			in.Raw = []model.TopologyEdge{cabEdge(9, cabCore, cabOut, "lan1", "ambiguous")}
		},
		// The LLDP evidence kept on the link was seen on another port.
		"lldp port": func(in *cablingInput) {
			pid := int64(1)
			in.Edges[0].Evidence = []model.TopologyEvidence{{Kind: "lldp_neighbor", Source: topology.SourceLLDP, DeviceID: &pid,
				Detail: map[string]any{"local_port": "lan4"}}}
		},
		"not_recent": func(in *cablingInput) { in.Edges[0].LastSeen = cabAt - cabAge - 1 },
		"lldp failed": func(in *cablingInput) {
			in.LLDP[1] = model.TopologySourceObservation{State: model.TopologySourceError, ObservedAt: cabAt}
		},
		"lldp old": func(in *cablingInput) {
			in.LLDP[1] = model.TopologySourceObservation{State: model.TopologySourceObserved, ObservedAt: cabAt - cabAge - 1}
		},
		"lldp unread": func(in *cablingInput) { delete(in.LLDP, 1) },
		// The latest LLDP read came after the link was last seen: it did not see this peer on this port.
		"lldp missed": func(in *cablingInput) { in.Edges[0].LastSeen = cabAt - 1 },
		// The forwarding table kept the link current, but the last LLDP read did not see the peer: the
		// link's LLDP evidence is from an older read.
		"lldp evidence old": func(in *cablingInput) {
			in.Ports[1].LLDPSeen = map[string]map[string]bool{"lan2": {"02:00:00:00:40:02": true}}
		},
		"lldp sample old": func(in *cablingInput) { in.Ports[1].LLDPAt = cabAt - cabAge },
		// That same read saw a second neighbour on lan1, which the map did not keep as a link.
		"shared in the read": func(in *cablingInput) { in.Ports[1].LLDPSeen["lan1"]["02:00:00:00:00:77"] = true },
		// The same chassis through two of its ports on lan1: two neighbours, not one cable.
		"shared chassis": func(in *cablingInput) { in.Ports[1].LLDPNeighbors = map[string]int{"lan1": 2} },
		"fdb only":       func(in *cablingInput) { in.Edges[0] = noLLDP },
		"ports_unread":   func(in *cablingInput) { in.Ports[1].State = "partial" },
		"stale port":     func(in *cablingInput) { zero := int64(0); in.Ports[1].Ports[0].FreshForSeconds = &zero },
		"paused":         func(in *cablingInput) { in.Ports[1].Paused = true },
		"unlisted":       func(in *cablingInput) { in.Ports[1].Ports[0].Interface = "lan9" },
		"unread":         func(in *cablingInput) { delete(in.Ports, 1) },
	} {
		in := cabInput(slices.Clone(one), cabPort("lan1", "up", halfDuplex))
		edit(&in)
		why := map[string]string{"shared_port": "shared_port", "shared ambiguous": "shared_port", "shared in the read": "shared_port",
			"shared chassis": "shared_port",
			"not_recent":     "not_recent"}[want]
		if why == "" && (len(want) > 4 && want[:4] == "lldp" || want == "fdb only") {
			why = "lldp_unconfirmed"
		} else if why == "" {
			why = "ports_unread"
		}
		if got := proposeCabling(in); got.Checked != 0 || len(got.LeftOut) != 0 || !slices.Equal(cabWhys(got.NotConsidered), []string{why}) {
			t.Fatalf("%s: %+v", want, got)
		}
	}
}

// Through the route, on stored readings: nothing is worked out unless asked; the faulty measured cable is moved to the
// free port with the same configured VLANs, worked out from the stored link and port readings as the Ports tab sees
// them; a bridge the forwarding table did not cover, a link on that port earlier in the day or carrier in a bucket
// earlier in the day stop the move; a later failed LLDP read stops it being judged, a running topology read makes it
// wait, and no router is called.
func TestRackProposalsRouteIsOptInAndReadsOnlyTheController(t *testing.T) {
	sc := newPortScene(t)
	h := sc.h
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	child := topologyDevice(t, h, "02:00:00:00:40:02", "Annex switch", sc.now)
	parent, childNode := topology.DeviceNodeFor(sc.dev.MAC), topology.DeviceNodeFor(child.MAC)
	reads, vlanReads, covered, vlanGen := 0, 0, true, uint64(0)
	h.srv.PortVLANs = func(context.Context, int64) (map[string]*PortVLANs, error) {
		vlanReads++
		plain := &PortVLANs{Known: true, Bridge: "br-lan", Unfiltered: true, Members: []PortVLAN{}, HeldGen: vlanGen}
		return map[string]*PortVLANs{"lan1": plain, "lan2": plain}, nil
	}
	h.srv.SwitchPorts = func(_ context.Context, id int64) (*SwitchPortsResult, error) {
		reads++
		res := &SwitchPortsResult{DeviceID: id, DeviceName: "switch", DeviceMAC: sc.dev.MAC, Kind: "dsa", State: "ok",
			FDBCovered: map[string]map[string]bool{}, FDBCoveredAt: sc.now.UnixMilli(), FDBCleanSince: sc.now.Add(-25 * time.Hour).UnixMilli(),
			LLDPSeen: map[string]map[string]bool{"lan1": {"02:00:00:00:40:02": true}}, LLDPAt: sc.now.UnixMilli()}
		fresh, hundred, full := int64(600), 100, "full"
		for _, k := range []string{"lan1", "lan2"} {
			p := SwitchPort{Key: k, Name: k, Interface: k, Link: "down", Bridge: "br-lan", FreshForSeconds: &fresh, AdminUp: true,
				ReadAt: sc.now.UnixMilli(), LinkFromLuCI: true}
			if k == "lan1" {
				p.Link, p.SpeedMbps, p.Duplex = "up", &hundred, &full
			}
			res.Ports = append(res.Ports, p)
		}
		if covered {
			res.FDBCovered["br-lan"] = map[string]bool{"lan1": true, "lan2": true}
		}
		return res, nil
	}
	ctx := context.Background()
	if err := h.db.SaveTopologyEdge(ctx, &model.TopologyEdge{ChildNode: childNode, ParentNode: parent, ParentDeviceID: &sc.dev.ID,
		ParentPort: "lan1", Medium: "wired", Confidence: "measured", ValidFrom: sc.now.Add(-60e9).UnixMilli(), LastSeen: sc.now.UnixMilli(),
		Evidence: []model.TopologyEvidence{{Kind: "lldp_neighbor", Source: topology.SourceLLDP, DeviceID: &sc.dev.ID,
			Detail: map[string]any{"local_port": "lan1", "remote_mac": "02:00:00:00:40:02"}}},
		Ambiguities: []string{}}); err != nil {
		t.Fatal(err)
	}
	lldp := func(state model.TopologySourceState, at int64) {
		if err := h.db.SaveTopologySourceState(ctx, model.TopologySourceObservation{DeviceID: sc.dev.ID, Source: topology.SourceLLDP,
			State: state, ObservedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	lldp(model.TopologySourceObserved, sc.now.UnixMilli())
	if err := h.db.SaveTopologySourceState(ctx, model.TopologySourceObservation{DeviceID: sc.dev.ID, Source: topology.SourceBridgeFDB,
		State: model.TopologySourceObserved, ObservedAt: sc.now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	// lan1 fell from 1 Gb/s six days ago to 100 Mb/s; lan2 has had no link for the last hour.
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "000000000000")
	sc.reading(telemetry.KindPortSpeed, "lan1", sc.bucket(6*288), 1000)
	sc.reading(telemetry.KindPortSpeed, "lan1", sc.bucket(0), 100)
	if err := h.db.WriteRollups(ctx, sc.rows); err != nil {
		t.Fatal(err)
	}
	saved := h.do(http.MethodPut, "/api/v1/topology/rack", map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
		"slots": []any{map[string]any{"node_id": parent, "position_u": 8, "height_u": 1}, map[string]any{"node_id": childNode, "position_u": 6, "height_u": 1}}})
	if saved.Code != http.StatusOK {
		t.Fatalf("save: %d %s", saved.Code, saved.Body.String())
	}

	// Neither the rack nor the map works out VLANs unless the check is asked for.
	h.do(http.MethodGet, "/api/v1/topology", nil)
	reads = 0
	spy.calls.Store(0) // the map's own read; only the rack's calls are counted below
	plain := h.json(h.do(http.MethodGet, "/api/v1/topology/rack", nil))
	if _, has := plain["proposals"]; has || vlanReads != 0 || reads != 0 {
		t.Fatalf("worked out unasked: port reads=%d, vlan reads=%d %v", reads, vlanReads, plain)
	}
	for _, q := range []string{"proposals=0", "proposals=1&proposals=1", "proposals=1&x=%zz"} {
		if w := h.do(http.MethodGet, "/api/v1/topology/rack?"+q, nil); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, w.Code)
		}
	}
	read := func() cablingView {
		t.Helper()
		var body struct {
			store.RackLayout
			Proposals cablingView `json:"proposals"`
		}
		w := h.do(http.MethodGet, "/api/v1/topology/rack?proposals=1", nil)
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || body.Rack == nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return body.Proposals
	}
	got := read()
	if got.Checked != 1 || len(got.LeftOut) != 0 || len(got.Moves) != 1 || got.Moves[0].ChildID != childNode ||
		got.Moves[0].FromPort != "lan1" || got.Moves[0].ToPort != "lan2" || !got.Moves[0].VLANs.Unfiltered ||
		got.Moves[0].Reasons[0] != "lan1 negotiated 100 Mb/s at the last read; expected 1 Gb/s (the highest in the last 7 days)." {
		t.Fatalf("view = %+v", got)
	}
	why := func() string {
		t.Helper()
		got := read()
		if len(got.Moves) != 0 || len(got.LeftOut) != 1 {
			t.Fatalf("view = %+v", got)
		}
		return got.LeftOut[0].Why
	}
	covered = false
	if w := why(); w != "usage_unknown" {
		t.Fatalf("an uncovered bridge: %s", w)
	}
	covered = true
	// lan2 saw carrier in a bucket twenty hours ago.
	sc.rows = nil
	sc.carrier("lan2", "1"+strings.Repeat(".", 240))
	if err := h.db.WriteRollups(ctx, sc.rows); err != nil {
		t.Fatal(err)
	}
	if w := why(); w != "no_free_port" {
		t.Fatalf("carrier earlier in the day: %s", w)
	}
	if _, err := h.db.SQL().ExecContext(ctx, `DELETE FROM rollup_5m WHERE max>=1 AND series_id IN (SELECT id FROM series WHERE key='lan2')`); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got.Moves) != 1 {
		t.Fatalf("without that bucket = %+v", got)
	}
	// The alert rules cannot be read while the port buckets can: no rule is known not to fire, so no port is free.
	var alertState []byte
	hadState := h.db.SQL().QueryRowContext(ctx, `SELECT state_json FROM controller_alert_state WHERE id=1`).Scan(&alertState) == nil
	if _, err := h.db.SQL().ExecContext(ctx, `INSERT OR REPLACE INTO controller_alert_state (id, state_json) VALUES (1, '{')`); err != nil {
		t.Fatal(err)
	}
	if w := why(); w != "usage_unknown" {
		t.Fatalf("with the alert rules unreadable: %s", w)
	}
	restore := `DELETE FROM controller_alert_state WHERE id=1`
	args := []any{}
	if hadState {
		restore, args = `UPDATE controller_alert_state SET state_json=? WHERE id=1`, []any{alertState}
	}
	if _, err := h.db.SQL().ExecContext(ctx, restore, args...); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got.Moves) != 1 {
		t.Fatalf("with the alert rules readable again = %+v", got)
	}
	// A poll kept between the port view and the VLAN read: the two holdings are never joined.
	vlanGen = 1
	if w := why(); w != "vlans_unknown" {
		t.Fatalf("VLANs from a later holding: %s", w)
	}
	vlanGen = 0
	// A link on lan2 that closed three hours ago.
	if err := h.db.SaveTopologyEdge(ctx, &model.TopologyEdge{ChildNode: "client:02:00:00:00:00:77", ParentNode: parent, ParentDeviceID: &sc.dev.ID,
		ParentPort: "lan2", Medium: "wired", Confidence: "measured", ValidFrom: sc.now.Add(-5 * time.Hour).UnixMilli(),
		ValidTo: ptrInt64(sc.now.Add(-3 * time.Hour).UnixMilli()), LastSeen: sc.now.Add(-3 * time.Hour).UnixMilli(),
		Evidence: []model.TopologyEvidence{}, Ambiguities: []string{}}); err != nil {
		t.Fatal(err)
	}
	if w := why(); w != "no_free_port" {
		t.Fatalf("a link earlier in the day: %s", w)
	}

	// The forwarding table can keep the link fresh after LLDP fails; a failed LLDP read stops it being judged.
	lldp(model.TopologySourceError, sc.now.UnixMilli())
	if got := read(); got.Checked != 0 || len(got.LeftOut) != 0 || !slices.Equal(cabWhys(got.NotConsidered), []string{"lldp_unconfirmed"}) {
		t.Fatalf("after a failed LLDP read = %+v", got)
	}

	h.srv.topologyMu.Lock()
	w := h.do(http.MethodGet, "/api/v1/topology/rack?proposals=1", nil)
	h.srv.topologyMu.Unlock()
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("during a topology read: %d", w.Code)
	}
	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("fleet calls = %d", n)
	}
}
