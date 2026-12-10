package topology

import (
	"sort"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// A pin is an operator saying where a node connects. It is merged into the
// current map only, as its own evidence kind and confidence:
//
//   - Evidence kind "manual", source "operator_pin". It is never one of the
//     observed kinds (association, bridge_fdb, neighbor, lldp_neighbor,
//     default_route) and never makes an edge measured or inferred.
//   - Confidence "pinned", outside the measured > inferred > ambiguous order
//     of observed evidence: a pinned link is never counted as measured.
//   - Placement precedence: for the drawing, a pin decides its child's parent
//     over every observed placement of that child, whatever its confidence.
//     The observed placements are not dropped: each pin outcome carries them,
//     and a current one that disagrees with the pin makes the outcome
//     "contradicted", which the screen states rather than trusting either side.
//   - A pin cannot make a node its own ancestor through observed links: where
//     routers report the pinned child above its pinned parent, the observed
//     link that closes the loop is set aside (outcome Loop), never the pin.
//
// Pins are never written into the stored intervals, so history, reports,
// alerts and client paths keep only what routers reported, and removing a pin
// restores the inferred placement on the next read.
const (
	EvidenceManual    = "manual"
	SourceOperatorPin = "operator_pin"
	ConfidencePinned  = "pinned"
)

// Pin outcome states.
const (
	// PinAgrees: every current observed placement of the child is the pinned
	// parent (and port, where both name one).
	PinAgrees = "agrees"
	// PinContradicted: at least one current observed placement of the child
	// names another parent or another port, or routers place the child above
	// its pinned parent.
	PinContradicted = "contradicted"
	// PinUnobserved: no router currently reports a placement for the child;
	// the pin is the only current statement of where it connects. Placements
	// whose sources stopped answering are listed as Stale, last reported.
	PinUnobserved = "unobserved"
)

// PinOutcome is one pin as the current map applies it.
type PinOutcome struct {
	Pin   model.TopologyPin
	State string
	// Edge is the drawn link: confidence "pinned", evidence "manual" only,
	// ID -Pin.ID so it never collides with a stored interval, and no
	// LastSeen: a pin is stated, never seen.
	Edge model.TopologyEdge
	// Agreeing and Contradicting are the child's observed edges whose
	// sources still answer, unchanged, split by whether they match the pin.
	Agreeing      []model.TopologyEdge
	Contradicting []model.TopologyEdge
	// Stale are the child's observed edges whose sources no longer answer:
	// what was last reported, not what routers report now.
	Stale []model.TopologyEdge
	// Loop are observed edges set aside because, with the pin, they would make
	// the pinned child its own ancestor.
	Loop []model.TopologyEdge
	// PortUnverified: the pin names a port and the agreeing observations
	// name the same parent but no port.
	PortUnverified bool
}

// PinnedEdgeID is the drawn link's ID for a pin: negative, so it never
// collides with a stored interval.
func PinnedEdgeID(pinID int64) int64 { return -pinID }

// pinMatches reports whether an observed edge says the same as a pin: the
// same parent, and the same port where both name one. An observation that
// names no port does not contradict a pinned port; it leaves it unverified.
func pinMatches(pin model.TopologyPin, edge model.TopologyEdge) bool {
	return edge.ParentNode == pin.ParentNode &&
		(pin.ParentPort == "" || edge.ParentPort == "" || edge.ParentPort == pin.ParentPort)
}

// RecentlyReported returns whether an edge's placement is still being
// reported: the placement itself was observed within maxAge of at. Every
// reconciliation that observes a placement moves its last_seen on; an
// interval left open because its sources stopped answering, or answered
// without it (an empty bridge table, a neighbour table that names an address
// but no port), keeps the last_seen of its last observation. Such an edge is
// what was last reported, not what routers report now.
func RecentlyReported(at, maxAge int64) func(model.TopologyEdge) bool {
	return func(edge model.TopologyEdge) bool {
		return edge.LastSeen <= at && edge.LastSeen >= at-maxAge
	}
}

// ApplyPins returns the current edges with each pinned child's observed
// edges replaced by its pinned link, and the outcome of every pin, by child.
// edges is not modified. Edges where a pinned node is the parent are kept,
// except an observed edge that would close a loop through a pin. reported
// tells a current observation from a last-reported one (RecentlyReported);
// nil treats every edge as current.
func ApplyPins(edges []model.TopologyEdge, pins []model.TopologyPin,
	reported func(model.TopologyEdge) bool) ([]model.TopologyEdge, []PinOutcome) {
	if len(pins) == 0 {
		return edges, nil
	}
	byChild := make(map[string]*PinOutcome, len(pins))
	outcomes := make([]PinOutcome, len(pins))
	for i, pin := range pins {
		outcomes[i] = PinOutcome{Pin: pin}
		byChild[pin.ChildNode] = &outcomes[i]
	}
	out := make([]model.TopologyEdge, 0, len(edges)+len(pins))
	for _, edge := range edges {
		outcome := byChild[edge.ChildNode]
		switch {
		// Internet uplinks are separate from the LAN placement a pin decides.
		case outcome == nil || edge.ParentNode == InternetNode:
			out = append(out, edge)
		case reported != nil && !reported(edge):
			outcome.Stale = append(outcome.Stale, edge)
		case pinMatches(outcome.Pin, edge):
			outcome.Agreeing = append(outcome.Agreeing, edge)
		default:
			outcome.Contradicting = append(outcome.Contradicting, edge)
		}
	}
	for i := range outcomes {
		outcome := &outcomes[i]
		outcome.Edge = pinnedEdge(*outcome)
		out = append(out, outcome.Edge)
	}
	sort.SliceStable(out, func(i, j int) bool { return edgeSortKey(out[i]) < edgeSortKey(out[j]) })
	out = breakPinLoops(out, outcomes, reported)
	for i := range outcomes {
		outcome := &outcomes[i]
		switch {
		case len(outcome.Contradicting) > 0 || len(outcome.Loop) > 0:
			outcome.State = PinContradicted
		case len(outcome.Agreeing) > 0:
			outcome.State = PinAgrees
		default:
			outcome.State = PinUnobserved
		}
		if outcome.Pin.ParentPort != "" && len(outcome.Agreeing) > 0 {
			outcome.PortUnverified = true
			for _, edge := range outcome.Agreeing {
				if edge.ParentPort == outcome.Pin.ParentPort {
					outcome.PortUnverified = false
					break
				}
			}
		}
	}
	return out, outcomes
}

// breakPinLoops removes, for each pin in turn, an observed edge from every
// path that leads from the pinned parent up to the pinned child: the pin
// decides placement, so the observation that would put the child above its
// own parent is the one set aside. Pins alone never form a loop (the store
// refuses one), so every such path holds an observed edge. A last-reported
// edge on the path is cut first: the loop then rests on an old report, and is
// listed on the pin's Stale list, never as a current dispute. Only a path that
// routers report wholly now is cut at a current edge (the one closest to the
// pinned child, so the rest of the chain stays drawn) and listed as Loop.
func breakPinLoops(edges []model.TopologyEdge, outcomes []PinOutcome, reported func(model.TopologyEdge) bool) []model.TopologyEdge {
	// Every pass that finds a loop removes one edge, so this ends.
	for {
		up := make(map[string][]int, len(edges))
		for i, edge := range edges {
			if edge.ParentNode != InternetNode {
				up[edge.ChildNode] = append(up[edge.ChildNode], i)
			}
		}
		cut, owner := -1, -1
		for i := range outcomes {
			path := pathUp(edges, up, outcomes[i].Pin.ParentNode, outcomes[i].Pin.ChildNode)
			for j := len(path) - 1; j >= 0; j-- {
				edge := edges[path[j]]
				if edge.Confidence == ConfidencePinned {
					continue
				}
				if cut < 0 {
					cut, owner = path[j], i
				}
				if reported != nil && !reported(edge) {
					cut = path[j]
					break
				}
			}
			if cut >= 0 {
				break
			}
		}
		if cut < 0 {
			return edges
		}
		if reported != nil && !reported(edges[cut]) {
			outcomes[owner].Stale = append(outcomes[owner].Stale, edges[cut])
		} else {
			outcomes[owner].Loop = append(outcomes[owner].Loop, edges[cut])
		}
		edges = append(edges[:cut:cut], edges[cut+1:]...)
	}
}

// pathUp returns the edge indexes of one path from `from` up through parents
// to `to`, nearest `from` first, or nil when there is none.
func pathUp(edges []model.TopologyEdge, up map[string][]int, from, to string) []int {
	visited := map[string]bool{from: true}
	var walk func(at string) []int
	walk = func(at string) []int {
		for _, index := range up[at] {
			parent := edges[index].ParentNode
			if parent == to {
				return []int{index}
			}
			if visited[parent] {
				continue
			}
			visited[parent] = true
			if rest := walk(parent); rest != nil {
				return append([]int{index}, rest...)
			}
		}
		return nil
	}
	return walk(from)
}

func pinnedEdge(outcome PinOutcome) model.TopologyEdge {
	pin := outcome.Pin
	// The medium is the current observations' when they agree on one; a pin
	// itself states only a parent and a port.
	medium := "unknown"
	for i, edge := range outcome.Agreeing {
		if i == 0 {
			medium = edge.Medium
		} else if edge.Medium != medium {
			medium = "unknown"
			break
		}
	}
	var parentDeviceID *int64
	for _, set := range [][]model.TopologyEdge{outcome.Agreeing, outcome.Contradicting, outcome.Stale} {
		for _, edge := range set {
			if parentDeviceID == nil && edge.ParentNode == pin.ParentNode && edge.ParentDeviceID != nil {
				id := *edge.ParentDeviceID
				parentDeviceID = &id
			}
		}
	}
	detail := map[string]any{"pin_id": pin.ID, "pinned_by": pin.CreatedBy, "pinned_at": pin.CreatedAt}
	if pin.ParentPort != "" {
		detail["port"] = pin.ParentPort
	}
	edge := model.TopologyEdge{
		ID: PinnedEdgeID(pin.ID), ChildNode: pin.ChildNode, ParentNode: pin.ParentNode,
		ParentDeviceID: parentDeviceID, ParentPort: pin.ParentPort, Medium: medium,
		ValidFrom:   pin.CreatedAt,
		Evidence:    []model.TopologyEvidence{{Kind: EvidenceManual, Source: SourceOperatorPin, Detail: detail}},
		Ambiguities: []string{},
	}
	edge.Confidence = edgeEvidenceConfidence(edge)
	return edge
}
