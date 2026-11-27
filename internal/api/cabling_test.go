package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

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
	fresh := int64(600)
	p := SwitchPort{Key: iface, Name: iface, Interface: iface, Link: link, Bridge: "br-lan", FreshForSeconds: &fresh, Faults: []PortFault{}}
	if link == "up" {
		full, gig := "full", 1000
		p.Duplex, p.SpeedMbps, p.ExpectedSpeedMbps, p.ExpectedSpeedSource = &full, &gig, &gig, "history"
	}
	for _, e := range edit {
		e(&p)
	}
	return p
}

// cabEdge is a link the parent (device 1) reported by LLDP at cabAt.
func cabEdge(id int64, parent, child, port, confidence string) model.TopologyEdge {
	pid := int64(1)
	return model.TopologyEdge{ID: id, ChildNode: child, ParentNode: parent, ParentDeviceID: &pid, ParentPort: port,
		Medium: "wired", Confidence: confidence, Ambiguities: []string{}, LastSeen: cabAt,
		Evidence: []model.TopologyEvidence{{Kind: "lldp_neighbor", Source: topology.SourceLLDP, DeviceID: &pid}}}
}

func halfDuplex(p *SwitchPort) { half := "half"; p.Duplex = &half }

func cabInput(edges []model.TopologyEdge, ports ...SwitchPort) cablingInput {
	read := int64(1_795_000_000)
	return cablingInput{At: cabAt, MaxAge: cabAge, Racked: map[string]bool{cabCore: true, cabAnnex: true, cabAP: true}, Edges: edges,
		LLDP: map[int64]model.TopologySourceObservation{1: {DeviceID: 1, Source: topology.SourceLLDP, State: model.TopologySourceObserved, ObservedAt: cabAt}},
		Ports: map[int64]*SwitchPortsResult{1: {DeviceID: 1, Kind: "dsa", State: "ok", ReadAt: &read, Ports: ports,
			VLANsRead: true, BridgeVLANs: map[string]bool{}}}}
}

func cabWhys(items []cablingNotConsidered) []string {
	var out []string
	for _, n := range items {
		out = append(out, n.Why)
	}
	return out
}

// A measured cable whose port shows a fault is listed with its faults and never moved: the ports' VLANs cannot be
// read, so even a bridge with no sign of VLANs gets "vlans_unread". Site VLANs and a VLAN device on the bridge (or no
// current device list) say so instead. A healthy port is judged and gets nothing. The view expires with the oldest
// reading behind it.
func TestProposedCablingListsFaultsAndNeverProposesAMove(t *testing.T) {
	slow := func(p *SwitchPort) { hundred := 100; p.SpeedMbps = &hundred; p.ExpectedSpeedSource = "owner" }
	flapping := func(p *SwitchPort) {
		p.Faults = []PortFault{{RuleName: "Core flapping", Condition: "port_flapping", RuleState: "firing", Text: "lan2: at least 6 link changes seen between polls"}}
	}
	edges := []model.TopologyEdge{cabEdge(1, cabCore, cabAnnex, "lan1", "measured"), cabEdge(2, cabCore, cabAP, "lan2", "measured")}
	in := cabInput(edges, cabPort("lan1", "up", slow, halfDuplex), cabPort("lan2", "up", flapping), cabPort("lan3", "down"))
	in.LLDP[1] = model.TopologySourceObservation{State: model.TopologySourceObserved, ObservedAt: cabAt - 60_000}
	stale := int64(120)
	in.Ports[1].Ports[1].FreshForSeconds = &stale
	got := proposeCabling(in)
	if got.Checked != 2 || len(got.LeftOut) != 2 || len(got.NotConsidered) != 0 {
		t.Fatalf("got %+v", got)
	}
	if l := got.LeftOut[0]; l.Why != "vlans_unread" || l.Port != "lan1" || !slices.Equal(l.Reasons, []string{
		"lan1 negotiated half duplex at the last read.",
		"lan1 negotiated 100 Mb/s at the last read; expected 1 Gb/s (the owner's setting).",
	}) {
		t.Fatalf("lan1 = %+v", l)
	}
	if l := got.LeftOut[1]; l.Why != "vlans_unread" ||
		!slices.Equal(l.Reasons, []string{`Port rule "Core flapping" is firing: lan2: at least 6 link changes seen between polls.`}) {
		t.Fatalf("lan2 = %+v", l)
	}
	// lan2's read stays current for 120 s; the LLDP read until a minute short of the window.
	if got.ValidUntil != cabAt+120_000 {
		t.Fatalf("valid until %d", got.ValidUntil)
	}

	for want, edit := range map[string]func(*cablingInput){
		"site_vlans":   func(in *cablingInput) { in.SiteVLANs = true },
		"device_vlans": func(in *cablingInput) { in.Ports[1].BridgeVLANs["br-lan"] = true },
		"no list":      func(in *cablingInput) { in.Ports[1].VLANsRead = false },
		// A known unbridged port shows no VLAN device; its VLANs are still unread.
		"no bridge": func(in *cablingInput) { in.Ports[1].Ports[0].Bridge = "" },
	} {
		in := cabInput(edges[:1], cabPort("lan1", "up", halfDuplex), cabPort("lan3", "down"))
		edit(&in)
		why := map[string]string{"no list": "device_vlans", "no bridge": "vlans_unread"}[want]
		if why == "" {
			why = want
		}
		if got := proposeCabling(in); len(got.LeftOut) != 1 || got.LeftOut[0].Why != why {
			t.Fatalf("%s: %+v", want, got)
		}
	}

	in = cabInput(edges[:1], cabPort("lan1", "up"), cabPort("lan3", "down"))
	if got := proposeCabling(in); got.Checked != 1 || len(got.LeftOut) != 0 || len(got.Incomplete) != 0 || !slices.Equal(got.CheckedEdges, []int64{1}) {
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
		"lldp missed":  func(in *cablingInput) { in.Edges[0].LastSeen = cabAt - 1 },
		"fdb only":     func(in *cablingInput) { in.Edges[0] = noLLDP },
		"ports_unread": func(in *cablingInput) { in.Ports[1].State = "partial" },
		"stale port":   func(in *cablingInput) { zero := int64(0); in.Ports[1].Ports[0].FreshForSeconds = &zero },
		"paused":       func(in *cablingInput) { in.Ports[1].Paused = true },
		"unlisted":     func(in *cablingInput) { in.Ports[1].Ports[0].Interface = "lan9" },
		"unread":       func(in *cablingInput) { delete(in.Ports, 1) },
	} {
		in := cabInput(slices.Clone(one), cabPort("lan1", "up", halfDuplex))
		edit(&in)
		why := map[string]string{"shared_port": "shared_port", "shared ambiguous": "shared_port", "not_recent": "not_recent"}[want]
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

// Through the route, on stored readings: nothing is worked out unless asked, the faulty measured cable is listed from
// the stored link and port readings as the Ports tab sees them with no move, a site VLAN says so, a later failed LLDP
// read stops it being judged, a running topology read makes it wait, and no router is called.
func TestRackProposalsRouteIsOptInAndReadsOnlyTheController(t *testing.T) {
	sc := newPortScene(t)
	h := sc.h
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	child := topologyDevice(t, h, "02:00:00:00:40:02", "Annex switch", sc.now)
	parent, childNode := topology.DeviceNodeFor(sc.dev.MAC), topology.DeviceNodeFor(child.MAC)
	reads := 0
	h.srv.SwitchPorts = func(_ context.Context, id int64) (*SwitchPortsResult, error) {
		reads++
		res := &SwitchPortsResult{DeviceID: id, DeviceName: "switch", DeviceMAC: sc.dev.MAC, Kind: "dsa", State: "ok",
			VLANsRead: true, BridgeVLANs: map[string]bool{}}
		fresh, hundred, full := int64(600), 100, "full"
		for _, k := range []string{"lan1", "lan2"} {
			p := SwitchPort{Key: k, Name: k, Interface: k, Link: "down", Bridge: "br-lan", FreshForSeconds: &fresh}
			if k == "lan1" {
				p.Link, p.SpeedMbps, p.Duplex = "up", &hundred, &full
			}
			res.Ports = append(res.Ports, p)
		}
		return res, nil
	}
	ctx := context.Background()
	if err := h.db.SaveTopologyEdge(ctx, &model.TopologyEdge{ChildNode: childNode, ParentNode: parent, ParentDeviceID: &sc.dev.ID,
		ParentPort: "lan1", Medium: "wired", Confidence: "measured", ValidFrom: sc.now.Add(-60e9).UnixMilli(), LastSeen: sc.now.UnixMilli(),
		Evidence:    []model.TopologyEvidence{{Kind: "lldp_neighbor", Source: topology.SourceLLDP, DeviceID: &sc.dev.ID, Detail: map[string]any{}}},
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
	// lan1 fell from 1 Gb/s six days ago to 100 Mb/s.
	sc.carrier("lan1", "111111111111")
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

	plain := h.json(h.do(http.MethodGet, "/api/v1/topology/rack", nil))
	if _, has := plain["proposals"]; has || reads != 0 {
		t.Fatalf("worked out unasked: reads=%d %v", reads, plain)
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
	if got.Checked != 1 || len(got.LeftOut) != 1 || got.LeftOut[0].Why != "vlans_unread" || got.LeftOut[0].ChildID != childNode ||
		got.LeftOut[0].Reasons[0] != "lan1 negotiated 100 Mb/s at the last read; expected 1 Gb/s (the highest in the last 7 days)." {
		t.Fatalf("view = %+v", got)
	}
	if raw := h.json(h.do(http.MethodGet, "/api/v1/topology/rack?proposals=1", nil))["proposals"].(map[string]any); raw["proposals"] != nil {
		t.Fatalf("a list of moves was sent: %v", raw)
	}

	if err := h.db.SaveNetwork(ctx, &model.Network{Name: "iot", VLAN: 20, CIDR: "10.20.0.1/24", Zone: "iot", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got.LeftOut) != 1 || got.LeftOut[0].Why != "site_vlans" {
		t.Fatalf("with a site VLAN = %+v", got)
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
