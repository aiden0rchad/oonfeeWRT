package topology

import (
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

func observedEdge(id int64, parent, child, port, confidence, kind string) model.TopologyEdge {
	return model.TopologyEdge{
		ID: id, ChildNode: child, ParentNode: parent, ParentPort: port, Medium: "wired", Confidence: confidence,
		ValidFrom: 1, LastSeen: 2, Evidence: []model.TopologyEvidence{{Kind: kind, Source: "test"}}, Ambiguities: []string{},
	}
}

const (
	gwNode     = "device:02:00:00:00:00:01"
	apNode     = "device:02:00:00:00:00:02"
	switchNode = "device:02:00:00:00:00:03"
	phoneNode  = "client:02:00:00:00:00:10"
)

func TestApplyPinsPreservesPinnedDevicesInternetUplink(t *testing.T) {
	edges, outcomes := ApplyPins([]model.TopologyEdge{
		observedEdge(1, InternetNode, gwNode, "wan", "measured", "default_route"),
		observedEdge(2, InternetNode, apNode, "wan", "measured", "default_route"),
		observedEdge(3, gwNode, apNode, "lan2", "inferred", "bridge_fdb"),
	}, []model.TopologyPin{{ID: 1, ChildNode: apNode, ParentNode: gwNode, ParentPort: "lan2"}}, nil)
	got := outcomeFor(t, outcomes, apNode)
	if got.State != PinAgrees || len(got.Contradicting) != 0 || len(got.Agreeing) != 1 || len(edges) != 3 {
		t.Fatalf("edges=%+v outcome=%+v", edges, got)
	}
	uplinks := 0
	for _, edge := range edges {
		if edge.ParentNode == InternetNode {
			uplinks++
		}
	}
	if uplinks != 2 {
		t.Fatalf("uplinks=%d, want 2", uplinks)
	}
}

func outcomeFor(t *testing.T, outcomes []PinOutcome, child string) PinOutcome {
	t.Helper()
	for _, outcome := range outcomes {
		if outcome.Pin.ChildNode == child {
			return outcome
		}
	}
	t.Fatalf("no outcome for %s in %+v", child, outcomes)
	return PinOutcome{}
}

// A pin decides its child's placement over measured evidence, is drawn as
// "pinned" with only "manual" evidence, and an observation that disagrees is
// kept and reported, never silently dropped or silently trusted.
func TestApplyPinsPlacesThePinAndReportsTheContradiction(t *testing.T) {
	observed := []model.TopologyEdge{
		observedEdge(1, InternetNode, gwNode, "wan", "measured", "default_route"),
		observedEdge(2, gwNode, switchNode, "lan4", "inferred", "bridge_fdb"),
		observedEdge(3, switchNode, phoneNode, "port3", "measured", "lldp_neighbor"),
	}
	pins := []model.TopologyPin{{ID: 7, ChildNode: switchNode, ParentNode: apNode, ParentPort: "lan2", CreatedAt: 50, CreatedBy: "alice"}}
	edges, outcomes := ApplyPins(observed, pins, nil)
	outcome := outcomeFor(t, outcomes, switchNode)
	if outcome.State != PinContradicted || len(outcome.Contradicting) != 1 || outcome.Contradicting[0].ID != 2 ||
		outcome.Contradicting[0].Confidence != "inferred" {
		t.Fatalf("outcome=%+v, want the gateway FDB placement reported as contradicting", outcome)
	}
	var drawn []model.TopologyEdge
	for _, edge := range edges {
		if edge.ChildNode == switchNode {
			drawn = append(drawn, edge)
		}
	}
	if len(drawn) != 1 || drawn[0].ID != -7 || drawn[0].ParentNode != apNode || drawn[0].ParentPort != "lan2" ||
		drawn[0].Confidence != ConfidencePinned || len(drawn[0].Evidence) != 1 || drawn[0].Evidence[0].Kind != EvidenceManual ||
		drawn[0].LastSeen != 0 {
		t.Fatalf("drawn=%+v, want only the pinned link, never seen", drawn)
	}
	// The switch's own children and the gateway's uplink are untouched.
	if len(edges) != 3 {
		t.Fatalf("edges=%+v, want uplink, pinned link and the phone under the switch", edges)
	}
	// The input is not modified: removing the pin is reading without it.
	if observed[1].ParentNode != gwNode || len(observed) != 3 {
		t.Fatalf("observed edges modified: %+v", observed)
	}
	if again, none := ApplyPins(observed, nil, nil); none != nil || len(again) != 3 || again[1].ID != 2 {
		t.Fatalf("without pins edges=%+v outcomes=%+v", again, none)
	}
}

func TestApplyPinsAgreementAndUnobservedPins(t *testing.T) {
	observed := []model.TopologyEdge{
		// No port named: it does not contradict a pinned port.
		observedEdge(2, apNode, switchNode, "", "measured", "lldp_neighbor"),
		observedEdge(3, apNode, switchNode, "lan2", "inferred", "bridge_fdb"),
		observedEdge(4, gwNode, apNode, "lan1", "measured", "lldp_neighbor"),
	}
	pins := []model.TopologyPin{
		{ID: 1, ChildNode: switchNode, ParentNode: apNode, ParentPort: "lan2", CreatedAt: 9, CreatedBy: "alice"},
		{ID: 2, ChildNode: phoneNode, ParentNode: switchNode, CreatedAt: 9, CreatedBy: "bob"},
		// Same parent, another port: a contradiction, not an agreement.
		{ID: 3, ChildNode: apNode, ParentNode: gwNode, ParentPort: "lan3", CreatedAt: 9, CreatedBy: "bob"},
	}
	edges, outcomes := ApplyPins(observed, pins, nil)
	if got := outcomeFor(t, outcomes, switchNode); got.State != PinAgrees || len(got.Agreeing) != 2 || got.Edge.Medium != "wired" || got.PortUnverified {
		t.Fatalf("switch outcome=%+v, want agreement with lan2 confirmed by the FDB", got)
	}
	if got := outcomeFor(t, outcomes, phoneNode); got.State != PinUnobserved || got.Edge.Medium != "unknown" {
		t.Fatalf("phone outcome=%+v", got)
	}
	if got := outcomeFor(t, outcomes, apNode); got.State != PinContradicted {
		t.Fatalf("ap outcome=%+v", got)
	}
	for _, edge := range edges {
		if edge.Confidence != ConfidencePinned || edge.ID >= 0 {
			t.Fatalf("edge %+v: every child here is pinned, so every drawn link is a pin", edge)
		}
	}
}

// Manual evidence is never measured, whatever else an edge carries.
func TestManualEvidenceIsNeverMeasured(t *testing.T) {
	edge := observedEdge(1, apNode, switchNode, "lan2", "measured", "association")
	edge.Evidence = append(edge.Evidence, model.TopologyEvidence{Kind: EvidenceManual, Source: SourceOperatorPin})
	if got := edgeEvidenceConfidence(edge); got != ConfidencePinned {
		t.Fatalf("confidence=%q, want pinned", got)
	}
}

// An interval stays open when its source stops answering, or answers without
// it. Such a placement is what was last reported: it neither contradicts nor
// confirms a pin.
func TestApplyPinsKeepsLastReportedPlacementsApart(t *testing.T) {
	const now, window = int64(10_000_000), int64(30 * 60_000)
	pins := []model.TopologyPin{{ID: 1, ChildNode: phoneNode, ParentNode: apNode, CreatedAt: 9, CreatedBy: "alice"}}
	// Last observed 31 minutes ago: the association source stopped answering, or the bridge table now answers
	// empty while the association source is gone. Either way nothing places the phone there now.
	old := observedEdge(5, gwNode, phoneNode, "lan4", "measured", "association")
	old.Evidence = append(old.Evidence, model.TopologyEvidence{Kind: "bridge_fdb", Source: SourceBridgeFDB})
	old.LastSeen = now - 31*60_000
	_, outcomes := ApplyPins([]model.TopologyEdge{old}, pins, RecentlyReported(now, window))
	if got := outcomeFor(t, outcomes, phoneNode); got.State != PinUnobserved || len(got.Stale) != 1 || len(got.Contradicting) != 0 {
		t.Fatalf("stale outcome=%+v, want unobserved with the old placement listed as last reported", got)
	}
	// Observed a minute ago, by any one source: a current report, so a current dispute.
	current := old
	current.LastSeen = now - 60_000
	_, outcomes = ApplyPins([]model.TopologyEdge{current}, pins, RecentlyReported(now, window))
	if got := outcomeFor(t, outcomes, phoneNode); got.State != PinContradicted || len(got.Stale) != 0 {
		t.Fatalf("fresh outcome=%+v, want the current placement to contradict", got)
	}
}

// A last report that would close a loop through a pin is still cut from the
// drawing, but keeps its age: listed as last reported, never a current dispute.
func TestApplyPinsKeepsALastReportedLoopApart(t *testing.T) {
	const now, window = int64(10_000_000), int64(30 * 60_000)
	reverse := observedEdge(3, switchNode, apNode, "lan2", "inferred", "bridge_fdb")
	reverse.LastSeen = now - 31*60_000
	pins := []model.TopologyPin{{ID: 1, ChildNode: switchNode, ParentNode: apNode, CreatedAt: 9, CreatedBy: "alice"}}
	edges, outcomes := ApplyPins([]model.TopologyEdge{reverse}, pins, RecentlyReported(now, window))
	got := outcomeFor(t, outcomes, switchNode)
	if got.State != PinUnobserved || len(got.Loop) != 0 || len(got.Stale) != 1 || got.Stale[0].ID != 3 {
		t.Fatalf("outcome=%+v, want the old reverse link listed as last reported, the pin unobserved", got)
	}
	if len(edges) != 1 || edges[0].ID != -1 {
		t.Fatalf("edges=%+v, want only the pinned link drawn", edges)
	}

	// A longer loop: A pinned under B, an old report of B under C, a current one of C under A. The loop rests on
	// the old report, so that is the one cut and it is last reported; the current report stays drawn, no dispute.
	stale := observedEdge(7, gwNode, apNode, "lan3", "inferred", "bridge_fdb")
	stale.LastSeen = now - 31*60_000
	fresh := observedEdge(8, switchNode, gwNode, "lan1", "measured", "lldp_neighbor")
	fresh.LastSeen = now - 60_000
	edges, outcomes = ApplyPins([]model.TopologyEdge{stale, fresh}, pins, RecentlyReported(now, window))
	got = outcomeFor(t, outcomes, switchNode)
	if got.State != PinUnobserved || len(got.Loop) != 0 || len(got.Stale) != 1 || got.Stale[0].ID != 7 {
		t.Fatalf("three-node outcome=%+v, want the old B-under-C report cut as last reported and no dispute", got)
	}
	kept := map[int64]bool{}
	for _, edge := range edges {
		kept[edge.ID] = true
	}
	if !kept[8] || kept[7] {
		t.Fatalf("edges=%+v, want the current C-under-A report drawn and the old one cut", edges)
	}
}

// The routers name the pinned parent but no port: agreement on the device,
// the pinned port unverified.
func TestApplyPinsMarksAnUnreportedPortUnverified(t *testing.T) {
	observed := []model.TopologyEdge{observedEdge(2, apNode, switchNode, "", "measured", "lldp_neighbor")}
	pins := []model.TopologyPin{{ID: 1, ChildNode: switchNode, ParentNode: apNode, ParentPort: "lan5", CreatedAt: 9, CreatedBy: "alice"}}
	_, outcomes := ApplyPins(observed, pins, nil)
	if got := outcomeFor(t, outcomes, switchNode); got.State != PinAgrees || !got.PortUnverified {
		t.Fatalf("outcome=%+v, want agreement with the port unverified", got)
	}
}

// Routers place B under A; an operator pins A under B. The pin decides: the
// observed link that would make A its own ancestor is set aside and reported,
// whichever node sorts first, and A stays under B in the drawing.
func TestApplyPinsBreaksAMixedLoopAtTheObservation(t *testing.T) {
	for _, order := range []struct{ a, b string }{
		{"device:02:00:00:00:00:0a", "device:02:00:00:00:00:0b"},
		{"device:02:00:00:00:00:0b", "device:02:00:00:00:00:0a"},
	} {
		observed := []model.TopologyEdge{
			observedEdge(1, InternetNode, gwNode, "wan", "measured", "default_route"),
			observedEdge(2, gwNode, order.a, "lan1", "measured", "lldp_neighbor"),
			// Four reports of B under A, on four ports: every one closes the loop.
			observedEdge(3, order.a, order.b, "lan2", "inferred", "bridge_fdb"),
			observedEdge(5, order.a, order.b, "lan3", "inferred", "bridge_fdb"),
			observedEdge(6, order.a, order.b, "lan4", "inferred", "bridge_fdb"),
			observedEdge(7, order.a, order.b, "lan5", "inferred", "bridge_fdb"),
		}
		pins := []model.TopologyPin{{ID: 4, ChildNode: order.a, ParentNode: order.b, CreatedAt: 9, CreatedBy: "alice"}}
		edges, outcomes := ApplyPins(observed, pins, nil)
		got := outcomeFor(t, outcomes, order.a)
		if got.State != PinContradicted || len(got.Loop) != 4 {
			t.Fatalf("%s under %s: outcome=%+v, want all four FDB links reported as closing a loop", order.a, order.b, got)
		}
		parents := map[string][]string{}
		for _, edge := range edges {
			parents[edge.ChildNode] = append(parents[edge.ChildNode], edge.ParentNode)
		}
		if len(parents[order.a]) != 1 || parents[order.a][0] != order.b || len(parents[order.b]) != 0 {
			t.Fatalf("%s under %s: parents=%v, want A only under B and B unplaced", order.a, order.b, parents)
		}
	}
}
