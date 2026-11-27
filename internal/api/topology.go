package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

const maxTopologyHistory = 31 * 24 * time.Hour
const maxTopologyHistoryEdges = 10_000
const maxTopologyLastKnownAge = 24 * time.Hour
const minTopologyUnixMillis int64 = 1_000_000_000_000
const maxCurrentTopologySourceAge = 31 * time.Minute

type topologyNodeView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	DeviceID  *int64 `json:"device_id,omitempty"`
	MAC       string `json:"mac,omitempty"`
	Online    *bool  `json:"online,omitempty"`
	Synthetic bool   `json:"synthetic"`
}

type topologyEdgeView struct {
	ID             int64  `json:"id"`
	ChildID        string `json:"child_id"`
	ParentID       string `json:"parent_id"`
	ParentDeviceID *int64 `json:"parent_device_id,omitempty"`
	ParentPort     string `json:"parent_port,omitempty"`
	Medium         string `json:"medium"`
	Confidence     string `json:"confidence"`
	ValidFrom      int64  `json:"valid_from"`
	ValidTo        *int64 `json:"valid_to,omitempty"`
	// LastSeen is absent on a pinned link: a pin is stated, never seen.
	LastSeen    *int64                   `json:"last_seen,omitempty"`
	Evidence    []model.TopologyEvidence `json:"evidence"`
	Ambiguities []string                 `json:"ambiguities"`
	// ParentPortSpeed is the ports view's reading of the parent's port, on
	// the current map only, when the parent is a device whose switch ports
	// the controller reads and parent_port is one of them (a DSA port: a
	// swconfig port has no interface a link can name). Absent otherwise.
	ParentPortSpeed *topologyPortSpeed `json:"parent_port_speed,omitempty"`
}

// topologyPortSpeed is a port's speed as SwitchPort gives it: mbps and duplex
// only beside a fresh "up" link, otherwise null with the reason.
type topologyPortSpeed struct {
	Mbps            *int    `json:"mbps"`
	Duplex          *string `json:"duplex"`
	Reason          string  `json:"reason,omitempty"`
	FreshForSeconds *int64  `json:"fresh_for_seconds,omitempty"`
}

// topologyPinView is one operator pin as the current map applies it: the drawn
// link is edge_id (confidence "pinned"), and agreeing and contradicting are the
// child's current observed edges, unchanged, so the screen can say plainly when
// what routers report disagrees with the pin. stale are placements whose
// sources stopped answering (last reported, not current); loop are observed
// links set aside because, with the pin, they would put the child beneath
// itself. port_unverified: the routers report the pinned parent but no port.
type topologyPinView struct {
	ID             int64              `json:"id"`
	ChildID        string             `json:"child_id"`
	ParentID       string             `json:"parent_id"`
	ParentPort     string             `json:"parent_port,omitempty"`
	CreatedAt      int64              `json:"created_at"`
	CreatedBy      string             `json:"created_by"`
	State          string             `json:"state"`
	PortUnverified bool               `json:"port_unverified"`
	EdgeID         int64              `json:"edge_id"`
	Agreeing       []topologyEdgeView `json:"agreeing"`
	Contradicting  []topologyEdgeView `json:"contradicting"`
	Stale          []topologyEdgeView `json:"stale"`
	Loop           []topologyEdgeView `json:"loop"`
}

type topologyResponse struct {
	At        int64              `json:"at"`
	Complete  bool               `json:"complete"`
	Truncated bool               `json:"truncated"`
	Nodes     []topologyNodeView `json:"nodes"`
	Edges     []topologyEdgeView `json:"edges"`
	LastKnown []topologyEdgeView `json:"last_known_edges,omitempty"`
	Gaps      []string           `json:"gaps"`
	// Pins is present on the current map only: history and ?at= show what
	// routers reported, never an operator's statement.
	Pins []topologyPinView `json:"pins,omitempty"`
	// Tunnels and WireGuard are present on the current map only, and only
	// when polling is active: a WireGuard peer of each router whose read is
	// current, and each adopted router's WireGuard state. Tunnels are not
	// edges of the tree and not placement evidence.
	Tunnels   []topologyTunnelView   `json:"tunnels,omitempty"`
	WireGuard []WireGuardTunnelState `json:"wireguard,omitempty"`
}

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	values, exists := r.URL.Query()["at"]
	at := int64(0)
	if exists {
		if len(values) != 1 || values[0] == "" {
			writeErr(w, http.StatusBadRequest, "at must be one Unix-millisecond timestamp")
			return
		}
		var err error
		at, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || at < minTopologyUnixMillis {
			writeErr(w, http.StatusBadRequest, "at must be a positive Unix-millisecond timestamp")
			return
		}
	}
	if !s.beginTopologyRead(w) {
		return
	}
	defer s.topologyMu.Unlock()
	var (
		edges  []model.TopologyEdge
		states []model.TopologySourceObservation
		pins   []model.TopologyPin
		err    error
	)
	if exists {
		edges, err = s.Store.TopologyEdgesAt(r.Context(), at)
	} else {
		edges, states, err = s.Store.CurrentTopologySnapshot(r.Context())
		if err == nil {
			pins, err = s.Store.TopologyPins(r.Context())
		}
	}
	if handleStoreErr(w, err, "topology") {
		return
	}
	responseAt := at
	if responseAt == 0 {
		responseAt = s.now().UnixMilli()
	}
	var lastKnown []model.TopologyEdge
	if !exists {
		lastKnown, err = s.Store.LatestClosedTopologyEdgesSince(r.Context(), responseAt-maxTopologyLastKnownAge.Milliseconds())
		if handleStoreErr(w, err, "last-known topology") {
			return
		}
		activeChildren, connected := map[string]bool{}, map[string]bool{}
		for _, edge := range edges {
			activeChildren[edge.ChildNode], connected[edge.ChildNode], connected[edge.ParentNode] = true, true, true
		}
		lastKnown = slices.DeleteFunc(lastKnown, func(edge model.TopologyEdge) bool {
			return activeChildren[edge.ChildNode] || !connected[edge.ParentNode] ||
				!strings.HasPrefix(edge.ChildNode, "device:") || !strings.HasPrefix(edge.ParentNode, "device:")
		})
	}
	truncated := exists && at < s.now().Add(-maxTopologyHistory).UnixMilli()
	s.writeTopology(w, r, responseAt, responseAt, !exists, truncated, edges, lastKnown, states, pins)
}

func (s *Server) handleTopologyHistory(w http.ResponseWriter, r *http.Request) {
	from, ok := topologyTimeParam(r, "from")
	if !ok {
		writeErr(w, http.StatusBadRequest, "from must be one positive Unix-millisecond timestamp")
		return
	}
	to, ok := topologyTimeParam(r, "to")
	if !ok {
		writeErr(w, http.StatusBadRequest, "to must be one positive Unix-millisecond timestamp")
		return
	}
	if to <= from {
		writeErr(w, http.StatusBadRequest, "topology history requires from before to")
		return
	}
	if to-from > maxTopologyHistory.Milliseconds() {
		writeErr(w, http.StatusBadRequest, "topology history range cannot exceed 31 days")
		return
	}
	if !s.beginTopologyRead(w) {
		return
	}
	defer s.topologyMu.Unlock()
	edges, queryTruncated, err := s.Store.TopologyEdgesBetween(
		r.Context(), from, to, maxTopologyHistoryEdges)
	if handleStoreErr(w, err, "topology history") {
		return
	}
	retentionTruncated := from < s.now().Add(-maxTopologyHistory).UnixMilli()
	s.writeTopology(w, r, to, from, false, queryTruncated || retentionTruncated, edges, nil, nil, nil)
}

func (s *Server) beginTopologyRead(w http.ResponseWriter) bool {
	if s.topologyMu.TryLock() {
		return true
	}
	w.Header().Set("Retry-After", "1")
	writeCodedErr(w, http.StatusServiceUnavailable, "topology_busy",
		"another topology request is still running; retry shortly")
	return false
}

func topologyTimeParam(r *http.Request, name string) (int64, bool) {
	values, exists := r.URL.Query()[name]
	if !exists || len(values) != 1 || values[0] == "" {
		return 0, false
	}
	value, err := strconv.ParseInt(values[0], 10, 64)
	return value, err == nil && value >= minTopologyUnixMillis
}

func (s *Server) writeTopology(w http.ResponseWriter, r *http.Request, at, coverageAt int64,
	includeLive, truncated bool, edges, lastKnown []model.TopologyEdge,
	states []model.TopologySourceObservation, pins []model.TopologyPin) {
	var pinViews []topologyPinView
	var pinGaps []string
	if includeLive {
		maxAge := maxCurrentTopologySourceAge.Milliseconds()
		edges = topology.CurrentPresentationEdges(edges, states, at, maxAge)
		var outcomes []topology.PinOutcome
		edges, outcomes = topology.ApplyPins(edges, pins, topology.RecentlyReported(at, maxAge))
		pinViews = make([]topologyPinView, 0, len(outcomes))
		viewsOf := func(set []model.TopologyEdge) []topologyEdgeView {
			out := make([]topologyEdgeView, 0, len(set))
			for _, edge := range set {
				out = append(out, topologyEdgeViewFromModel(edge))
			}
			return out
		}
		for _, outcome := range outcomes {
			pinViews = append(pinViews, topologyPinView{
				ID: outcome.Pin.ID, ChildID: outcome.Pin.ChildNode, ParentID: outcome.Pin.ParentNode,
				ParentPort: outcome.Pin.ParentPort, CreatedAt: outcome.Pin.CreatedAt, CreatedBy: outcome.Pin.CreatedBy,
				State: outcome.State, PortUnverified: outcome.PortUnverified, EdgeID: outcome.Edge.ID,
				Agreeing: viewsOf(outcome.Agreeing), Contradicting: viewsOf(outcome.Contradicting),
				Stale: viewsOf(outcome.Stale), Loop: viewsOf(outcome.Loop),
			})
			// A pin replaces the drawing, not the evidence: the ambiguities
			// of the observed edges it set aside stay coverage gaps.
			for _, set := range [][]model.TopologyEdge{outcome.Agreeing, outcome.Contradicting, outcome.Stale, outcome.Loop} {
				for _, edge := range set {
					for _, ambiguity := range edge.Ambiguities {
						pinGaps = append(pinGaps, fmt.Sprintf("edge:%d: %s", edge.ID, ambiguity))
					}
				}
			}
		}
	}
	nodes, err := s.topologyNodes(r, edges, includeLive, at)
	if handleStoreErr(w, err, "topology nodes") {
		return
	}
	views := make([]topologyEdgeView, 0, len(edges))
	lastKnownViews := make([]topologyEdgeView, 0, len(lastKnown))
	gaps := pinGaps
	for _, edge := range edges {
		views = append(views, topologyEdgeViewFromModel(edge))
		for _, ambiguity := range edge.Ambiguities {
			gaps = append(gaps, fmt.Sprintf("edge:%d: %s", edge.ID, ambiguity))
		}
	}
	for _, edge := range lastKnown {
		lastKnownViews = append(lastKnownViews, topologyEdgeViewFromModel(edge))
	}
	if includeLive {
		for _, state := range states {
			switch {
			case state.State == model.TopologySourceUnknown || state.State == model.TopologySourceError:
				reason := strings.TrimSpace(state.Reason)
				if reason == "" {
					reason = string(state.State)
				}
				gaps = append(gaps, fmt.Sprintf("device:%d/%s: %s", state.DeviceID, state.Source, reason))
			case coverageAt > 0 && state.ObservedAt > coverageAt:
				gaps = append(gaps, fmt.Sprintf("device:%d/%s: source state is newer than the requested interval", state.DeviceID, state.Source))
			case state.ObservedAt < at-maxCurrentTopologySourceAge.Milliseconds():
				gaps = append(gaps, fmt.Sprintf("device:%d/%s: source state is stale", state.DeviceID, state.Source))
			}
		}
		covered := map[int64]bool{}
		for _, state := range states {
			covered[state.DeviceID] = true
		}
		for _, node := range nodes {
			if node.DeviceID != nil && !covered[*node.DeviceID] {
				gaps = append(gaps, fmt.Sprintf("device:%d: topology sources have not been observed", *node.DeviceID))
			}
		}
		if len(states) == 0 {
			gaps = append(gaps, "topology sources have not been observed")
		}
	} else {
		// Current source-state rows cannot prove coverage at a historical instant.
		gaps = append(gaps, "historical source coverage is unavailable")
	}
	if truncated {
		gaps = append(gaps, "topology history is truncated by retention or the 10000-interval response limit")
	}
	gaps = uniqueTopologyStrings(gaps)
	var tunnels []topologyTunnelView
	var wireGuard []WireGuardTunnelState
	if includeLive {
		s.addTopologyPortSpeeds(r.Context(), views)
		tunnels, wireGuard, err = s.topologyTunnels(r.Context(), at, nodes)
		if handleStoreErr(w, err, "topology tunnels") {
			return
		}
	}
	writeJSON(w, http.StatusOK, topologyResponse{
		At: at, Complete: len(gaps) == 0, Truncated: truncated,
		Nodes: nodes, Edges: views, LastKnown: lastKnownViews, Gaps: gaps, Pins: pinViews,
		Tunnels: tunnels, WireGuard: wireGuard,
	})
}

// addTopologyPortSpeeds puts the ports view's speed on each current link
// whose parent port it reads. It asks the controller's held port reads, one
// device at a time; nothing reads a router. A device whose ports cannot be
// reported leaves its links without a speed, which the map shows as nothing
// rather than a guess.
func (s *Server) addTopologyPortSpeeds(ctx context.Context, views []topologyEdgeView) {
	if s.SwitchPorts == nil {
		return
	}
	reports := map[int64]*SwitchPortsResult{}
	for i := range views {
		v := &views[i]
		if v.ParentDeviceID == nil || v.ParentPort == "" {
			continue
		}
		id := *v.ParentDeviceID
		res, seen := reports[id]
		if !seen {
			res, _ = s.SwitchPorts(ctx, id)
			if res != nil && res.Kind != "dsa" {
				res = nil
			}
			reports[id] = res
		}
		if res == nil {
			continue
		}
		for _, p := range res.Ports {
			if p.Interface != v.ParentPort {
				continue
			}
			speed := &topologyPortSpeed{Mbps: p.SpeedMbps, Duplex: p.Duplex, FreshForSeconds: p.FreshForSeconds}
			switch p.Link {
			case "up":
				speed.Reason = p.SpeedReason
			case "unknown":
				speed.Reason = "The port's link state is unknown: " + p.LinkReason
			default:
				speed.Reason = "The port reports no link."
			}
			v.ParentPortSpeed = speed
			break
		}
	}
}

func topologyEdgeViewFromModel(edge model.TopologyEdge) topologyEdgeView {
	evidence := edge.Evidence
	if evidence == nil {
		evidence = []model.TopologyEvidence{}
	}
	ambiguities := edge.Ambiguities
	if ambiguities == nil {
		ambiguities = []string{}
	}
	view := topologyEdgeView{
		ID: edge.ID, ChildID: edge.ChildNode, ParentID: edge.ParentNode,
		ParentDeviceID: edge.ParentDeviceID, ParentPort: edge.ParentPort,
		Medium: edge.Medium, Confidence: edge.Confidence,
		ValidFrom: edge.ValidFrom, ValidTo: edge.ValidTo,
		Evidence: evidence, Ambiguities: ambiguities,
	}
	if edge.Confidence != topology.ConfidencePinned {
		lastSeen := edge.LastSeen
		view.LastSeen = &lastSeen
	}
	return view
}

func (s *Server) topologyNodes(r *http.Request, edges []model.TopologyEdge, includeLive bool,
	at int64) ([]topologyNodeView, error) {
	devices, err := s.Store.Devices(r.Context())
	if err != nil {
		return nil, err
	}
	referenced := map[string]bool{}
	for _, edge := range edges {
		referenced[edge.ChildNode] = true
		referenced[edge.ParentNode] = true
	}
	clientMACs := []string{}
	for ref := range referenced {
		if strings.HasPrefix(ref, "client:") {
			clientMACs = append(clientMACs, strings.TrimPrefix(ref, "client:"))
		}
	}
	clients, err := s.Store.ClientsByMACs(r.Context(), clientMACs)
	if err != nil {
		return nil, err
	}
	nodes := map[string]topologyNodeView{}
	now := s.now()
	clientPresence := map[string]int64{}
	activeClients := map[string]bool{}
	if includeLive {
		var active []string
		clientPresence, active = s.liveClientPresence(devices, now)
		for _, mac := range active {
			activeClients[mac] = true
		}
	}
	for _, device := range devices {
		if !device.Adopted() {
			continue
		}
		mac, err := canonicalTopologyMAC(device.MAC)
		if err != nil {
			return nil, fmt.Errorf("api: topology device %d: %w", device.ID, err)
		}
		id := "device:" + mac
		if !includeLive && !referenced[id] && *device.AdoptedAt*1000 > at {
			continue
		}
		name := device.Name
		if name == "" {
			name = mac
		}
		deviceID := device.ID
		var online *bool
		if includeLive {
			status := s.viewDevice(device, now).Status
			if status == "online" || status == "offline" {
				value := status == "online"
				online = &value
			}
		}
		nodes[id] = topologyNodeView{
			ID: id, Kind: "device", Name: name, DeviceID: &deviceID,
			MAC: mac, Online: online,
		}
	}
	for _, client := range clients {
		mac, err := canonicalTopologyMAC(client.MAC)
		if err != nil {
			return nil, fmt.Errorf("api: topology client: %w", err)
		}
		id := "client:" + mac
		name := client.Name
		if name == "" {
			name = mac
		}
		var online *bool
		if includeLive {
			if activeClients[mac] {
				value := true
				online = &value
			} else if _, seen := clientPresence[mac]; seen {
				value := false
				online = &value
			}
		}
		nodes[id] = topologyNodeView{ID: id, Kind: "client", Name: name, MAC: mac, Online: online}
	}
	for ref := range referenced {
		if _, exists := nodes[ref]; exists {
			continue
		}
		kind, value, _ := strings.Cut(ref, ":")
		switch kind {
		case "device":
			nodes[ref] = topologyNodeView{ID: ref, Kind: "device", Name: value, MAC: value}
		case "client":
			nodes[ref] = topologyNodeView{ID: ref, Kind: "client", Name: value, MAC: value}
		case "mac":
			nodes[ref] = topologyNodeView{ID: ref, Kind: "synthetic", Name: "Unknown · " + value, MAC: value, Synthetic: true}
		case "synthetic":
			name := value
			if ref == "synthetic:internet" {
				name = "Internet"
			}
			nodes[ref] = topologyNodeView{ID: ref, Kind: "synthetic", Name: name, Synthetic: true}
		}
	}
	out := make([]topologyNodeView, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func canonicalTopologyMAC(raw string) (string, error) {
	mac, err := net.ParseMAC(raw)
	if err != nil || len(mac) != 6 {
		return "", fmt.Errorf("invalid 48-bit MAC address %q", raw)
	}
	return strings.ToLower(mac.String()), nil
}

func uniqueTopologyStrings(values []string) []string {
	set := map[string]bool{}
	for _, value := range values {
		if value != "" {
			set[value] = true
		}
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
