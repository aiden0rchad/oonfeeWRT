package api

import (
	"context"
	"sort"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// WireGuard tunnels on the topology (Phase 34). The current map carries,
// beside the tree, one tunnel per WireGuard peer of every adopted router
// whose read is current: a link to the far end when the controller can name
// it by evidence (topology.InferTunnels), otherwise a leaf marked
// unresolved, with the reason. Tunnels are never part of the tree and never
// placement evidence: a peer relationship is configuration and runtime
// state, not a measured physical connection. Reading this contacts no
// router.

// WireGuardTunnels is the daemon's held input for the tunnel map.
type WireGuardTunnels struct {
	Devices []topology.TunnelDevice
	States  []WireGuardTunnelState
}

// WireGuardTunnelState says whether a router's tunnels can be drawn: State
// and Reason as WireGuardPeersResult has them; RoutesReason says why its
// endpoints and allowed IPs are missing from an otherwise current read
// (the ACL from before Phase 34, for example), so its peers are not drawn;
// KeysReason says why its interfaces' own public keys are missing (the ACL
// from before Phase 41), so no other router's peer can be bound to it.
type WireGuardTunnelState struct {
	DeviceID     int64  `json:"device_id"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
	RoutesReason string `json:"routes_reason,omitempty"`
	KeysReason   string `json:"keys_reason,omitempty"`
	ReadAt       *int64 `json:"read_at,omitempty"`
}

// topologyTunnelView is one peer of one router. child_id is the far end: a
// device or client node when resolved, else "tunnel:…", a leaf no other
// part of the map names; child_name is how to label it.
type topologyTunnelView struct {
	ID             string `json:"id"`
	ChildID        string `json:"child_id"`
	ChildName      string `json:"child_name"`
	ParentID       string `json:"parent_id"`
	ParentDeviceID *int64 `json:"parent_device_id,omitempty"`
	ParentPort     string `json:"parent_port"`
	Medium         string `json:"medium"`
	Confidence     string `json:"confidence"`
	Resolved       bool   `json:"resolved"`
	// Reason says why an unresolved far end is unresolved.
	Reason      string                   `json:"reason,omitempty"`
	LastSeen    int64                    `json:"last_seen"`
	Evidence    []model.TopologyEvidence `json:"evidence"`
	Ambiguities []string                 `json:"ambiguities"`
}

// topologyTunnels resolves the held reads into tunnel views. A far end is
// only ever an adopted router, by key; a LAN host's neighbour entry at the
// endpoint is evidence on an unresolved leaf, taken from the router's own
// recently confirmed neighbour entries, never from the inventory (which
// keeps a client's last address after it stops reporting one).
func (s *Server) topologyTunnels(ctx context.Context, at int64, nodes []topologyNodeView) ([]topologyTunnelView, []WireGuardTunnelState, error) {
	if s.WireGuardTunnels == nil {
		return nil, nil, nil
	}
	held, err := s.WireGuardTunnels(ctx)
	if err != nil || held == nil {
		return nil, nil, err
	}
	input := topology.TunnelInput{At: at / 1000, Devices: held.Devices}
	names := map[string]string{}
	for _, d := range held.Devices {
		names[d.Node] = d.Name
		for _, h := range d.Neighbors {
			names[h.Node] = h.Name
		}
	}
	for _, n := range nodes {
		names[n.ID] = n.Name
	}
	links := topology.InferTunnels(input)
	views := make([]topologyTunnelView, 0, len(links))
	for _, link := range links {
		e := link.Edge
		name := names[e.ChildNode]
		if !link.Resolved {
			name = "Unresolved peer"
		}
		ambiguities := e.Ambiguities
		if ambiguities == nil {
			ambiguities = []string{}
		}
		views = append(views, topologyTunnelView{
			ID: link.ID, ChildID: e.ChildNode, ChildName: name, ParentID: e.ParentNode,
			ParentDeviceID: e.ParentDeviceID, ParentPort: e.ParentPort, Medium: e.Medium,
			Confidence: e.Confidence, Resolved: link.Resolved, Reason: link.Reason,
			LastSeen: e.LastSeen, Evidence: e.Evidence, Ambiguities: ambiguities,
		})
	}
	states := append([]WireGuardTunnelState(nil), held.States...)
	sort.Slice(states, func(i, j int) bool { return states[i].DeviceID < states[j].DeviceID })
	return views, states, nil
}
