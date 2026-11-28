package topology

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

const InternetNode = "synthetic:internet"
const competingParentsAmbiguity = "concurrent evidence yields multiple candidate parents or ports"
const managedLinkTransitAmbiguity = "bridge FDB may be transit evidence through a managed-device link"
const managedLinkTransitDetail = "managed_link_transit_possible"
const managedLinkPeerDetail = "managed_link_peer"
const stpStateDetail = "stp_state"

const (
	PortAttachmentPhysical  = "physical"
	PortAttachmentAggregate = "aggregate"
)

const (
	SourceBridgeFDB    = "brctl.showmacs"
	SourceBridgeSTP    = "brctl.showstp"
	SourceAssociations = "hostapd.get_clients"
	SourceLLDP         = "lldp"
	// SourceDefaultRoute is the durable compatibility key for the composite
	// kernel-route plus network.interface.dump observation.
	SourceDefaultRoute = "network.interface.dump"
)

func SourceNeighbors(family int) string { return fmt.Sprintf("ip-%d-neigh", family) }

// InventoryDevice carries controller identity separately from every observed
// MAC alias. The canonical inventory MAC is the stable node identity; ID is
// retained only for current database joins and evidence provenance.
type InventoryDevice struct {
	ID         int64
	Name       string
	PrimaryMAC string
	Aliases    []string
}

type InventoryClient struct {
	MAC  string
	Name string
}

type BridgeObservation struct {
	DeviceID int64
	Bridge   string
	Entries  []FDBEntry
	// FDBRead says this cycle's `brctl showmacs` of this bridge answered and
	// parsed, so Entries is the bridge's whole forwarding table (an empty
	// one included); false when only showstp answered.
	FDBRead bool
	// STP supplies BusyBox brctl's numeric-port to interface-name mapping.
	// Nil means that mapping was not observed.
	STP *STPState
	// PortMedia is populated only after the mapped interface is positively
	// classified from runtime device data. Interface-name prefixes are not
	// evidence of a link medium.
	PortMedia map[int]string
	// PortAttachment distinguishes an exact physical bridge member from a
	// legacy CPU/VLAN aggregate that can expose MACs reached through the switch.
	PortAttachment map[int]string
}

type Association struct {
	DeviceID  int64
	Interface string
	MAC       string
}

// LLDPLink is optional enrichment. Absence is represented by a source-state
// row, never by an empty slice alone.
type LLDPLink struct {
	DeviceID  int64
	Port      string
	RemoteMAC string
	// RemotePorts are the distinct remote port IDs this chassis was seen
	// through on Port, as lldpd reported them, and UnnamedPorts how many of
	// its records on Port gave no readable remote port ID (each may be a
	// further port, so each counts as one). Links stay one per local port
	// and chassis; two records of one chassis are still two neighbours.
	RemotePorts  []string
	UnnamedPorts int
}

// fdbPort is the whole port number of a `brctl showmacs` entry. BusyBox
// prints only the low byte (the kernel's __fdb_entry.port_no, not port_hi)
// while showstp prints the whole number, so the entry is on the one port
// showstp names with that low byte; false when none or several share it.
// Without showstp the number stands as printed (and no port is named).
func fdbPort(stp *STPState, printed int) (int, bool) {
	if stp == nil {
		return printed, true
	}
	found, matched := 0, false
	for _, p := range stp.Ports {
		if p.Port&0xff != printed&0xff || matched && p.Port == found {
			continue
		}
		if matched {
			return 0, false
		}
		found, matched = p.Port, true
	}
	return found, matched
}

// Uplink proves an active default-route attachment. Device role alone never
// creates the synthetic internet node or this edge.
type Uplink struct {
	DeviceID         int64
	Interface        string
	LogicalInterface string
	Active           bool
}

type InferenceInput struct {
	At           int64 // Unix milliseconds
	Devices      []InventoryDevice
	Clients      []InventoryClient
	Bridges      []BridgeObservation
	Neighbors    map[int64][]Neighbor
	Associations []Association
	LLDP         []LLDPLink
	Uplinks      []Uplink
	Sources      []model.TopologySourceObservation
}

type EdgeEvidence struct {
	Kind     string         `json:"kind"`
	Source   string         `json:"source"`
	DeviceID int64          `json:"device_id,omitempty"`
	Detail   map[string]any `json:"detail"`
}

type InferenceResult struct {
	Edges    []model.TopologyEdge
	Sources  []model.TopologySourceObservation
	Complete bool
	Gaps     []string
}

type edgeKey struct {
	child  string
	parent string
	port   string
	medium string
}

type edgeCandidate struct {
	edge        model.TopologyEdge
	evidence    []EdgeEvidence
	ambiguities map[string]bool
}

type identityResolver struct {
	devices map[string]map[string]bool
	clients map[string]bool
}

// Infer builds graph intervals for one observation timestamp. It never picks a
// winner where the sources leave several parents, ports or managed-device
// aliases possible; those alternatives remain explicit ambiguous edges.
func Infer(input InferenceInput) (InferenceResult, error) {
	if input.At <= 0 {
		return InferenceResult{}, errors.New("topology: observation time must be Unix milliseconds")
	}
	resolver, deviceNodes, err := newIdentityResolver(input.Devices, input.Clients)
	if err != nil {
		return InferenceResult{}, err
	}
	if err := validateSourceStates(input.Sources, deviceNodes); err != nil {
		return InferenceResult{}, err
	}
	result := InferenceResult{Sources: normalizedSourceStates(input.Sources)}
	result.Gaps = sourceGaps(result.Sources)
	if len(result.Sources) == 0 {
		result.Gaps = append(result.Gaps, "topology sources have not been observed")
	}

	candidates := map[edgeKey]*edgeCandidate{}
	add := func(edge model.TopologyEdge, evidence EdgeEvidence, ambiguities ...string) {
		key := edgeKey{edge.ChildNode, edge.ParentNode, edge.ParentPort, edge.Medium}
		candidate := candidates[key]
		if candidate == nil {
			candidate = &edgeCandidate{edge: edge, ambiguities: map[string]bool{}}
			candidates[key] = candidate
		} else if edge.ChildMAC != "" &&
			(candidate.edge.ChildMAC == "" || edge.ChildMAC < candidate.edge.ChildMAC) {
			// Several interface/BSSID aliases may resolve to one managed node.
			// Keep a deterministic representative; every observed alias remains
			// in Evidence, which is the provenance that actually matters.
			candidate.edge.ChildMAC = edge.ChildMAC
		}
		candidate.evidence = append(candidate.evidence, evidence)
		for _, ambiguity := range ambiguities {
			if ambiguity != "" {
				candidate.ambiguities[ambiguity] = true
			}
		}
		if edge.Confidence == "measured" {
			candidate.edge.Confidence = "measured"
		}
	}

	neighborByDeviceMAC := map[int64]map[string][]Neighbor{}
	for deviceID, rows := range input.Neighbors {
		if _, ok := deviceNodes[deviceID]; !ok {
			return InferenceResult{}, fmt.Errorf("topology: neighbors reference unknown device %d", deviceID)
		}
		neighborByDeviceMAC[deviceID] = map[string][]Neighbor{}
		for _, row := range rows {
			if row.MAC == "" {
				continue
			}
			mac, err := canonicalMAC(row.MAC)
			if err != nil {
				return InferenceResult{}, err
			}
			neighborByDeviceMAC[deviceID][mac] = append(neighborByDeviceMAC[deviceID][mac], row)
		}
	}

	// LLDP identifies a managed device directly connected to one local port.
	// Other MACs learned there may be beyond that peer; mark them for fleet-level
	// comparison without discarding sole/shared-segment evidence. Use only the
	// current snapshot so stale or failed LLDP cannot affect placement.
	type localPort struct {
		deviceID int64
		name     string
	}
	type observedLLDP struct {
		link               LLDPLink
		parent, child, mac string
		identityAmbiguity  string
	}
	managedLLDPPeers := map[localPort]map[string]bool{}
	freshLLDP := make([]observedLLDP, 0, len(input.LLDP))
	for _, link := range input.LLDP {
		parent, ok := deviceNodes[link.DeviceID]
		if !ok {
			return InferenceResult{}, fmt.Errorf("topology: LLDP references unknown device %d", link.DeviceID)
		}
		if !validInterfaceName(link.Port) {
			return InferenceResult{}, errors.New("topology: valid LLDP local port is required")
		}
		mac, err := canonicalMAC(link.RemoteMAC)
		if err != nil {
			return InferenceResult{}, err
		}
		if !sourceFreshlyObserved(input.Sources, link.DeviceID, SourceLLDP, input.At) {
			continue
		}
		peer, identityAmbiguity := resolver.resolve(mac)
		freshLLDP = append(freshLLDP, observedLLDP{
			link: link, parent: parent, child: peer, mac: mac, identityAmbiguity: identityAmbiguity,
		})
		if identityAmbiguity != "" || peer == parent || !strings.HasPrefix(peer, "device:") {
			continue
		}
		key := localPort{link.DeviceID, link.Port}
		if managedLLDPPeers[key] == nil {
			managedLLDPPeers[key] = map[string]bool{}
		}
		managedLLDPPeers[key][peer] = true
	}

	for _, observation := range input.Bridges {
		parent, ok := deviceNodes[observation.DeviceID]
		if !ok {
			return InferenceResult{}, fmt.Errorf("topology: bridge references unknown device %d", observation.DeviceID)
		}
		if !validInterfaceName(observation.Bridge) {
			return InferenceResult{}, fmt.Errorf("topology: invalid bridge %q", observation.Bridge)
		}
		portNames := map[int]string{}
		portStates := map[int]string{}
		for port, medium := range observation.PortMedia {
			if port < 0 || (medium != "wired" && medium != "wireless" && medium != "mesh" && medium != "unknown") {
				return InferenceResult{}, fmt.Errorf("topology: bridge %q port %d has invalid medium %q", observation.Bridge, port, medium)
			}
		}
		for port, attachment := range observation.PortAttachment {
			if port < 0 || (attachment != PortAttachmentPhysical && attachment != PortAttachmentAggregate) {
				return InferenceResult{}, fmt.Errorf("topology: bridge %q port %d has invalid attachment %q", observation.Bridge, port, attachment)
			}
		}
		if observation.STP != nil {
			if observation.STP.Bridge != observation.Bridge {
				return InferenceResult{}, fmt.Errorf("topology: STP bridge %q does not match FDB bridge %q", observation.STP.Bridge, observation.Bridge)
			}
			for _, port := range observation.STP.Ports {
				if old := portNames[port.Port]; old != "" && old != port.Name {
					return InferenceResult{}, fmt.Errorf("topology: bridge %q port %d maps to both %q and %q", observation.Bridge, port.Port, old, port.Name)
				}
				portNames[port.Port] = port.Name
				portStates[port.Port] = port.State
			}
		}
		for _, entry := range observation.Entries {
			if entry.Local {
				continue
			}
			mac, err := canonicalMAC(entry.MAC)
			if err != nil {
				return InferenceResult{}, err
			}
			child, identityAmbiguity := resolver.resolve(mac)
			if child == parent {
				continue
			}
			// BusyBox showmacs prints only the low byte of a port number while
			// showstp prints all of it: the entry is on the one named port with
			// that low byte, or on no port the read can name.
			full, placed := fdbPort(observation.STP, entry.Port)
			port := ""
			if placed {
				port = portNames[full]
				entry.Port = full
			}
			medium := "unknown"
			attachment := ""
			if port != "" && observation.PortMedia[entry.Port] != "" {
				medium = observation.PortMedia[entry.Port]
			}
			if port != "" {
				attachment = observation.PortAttachment[entry.Port]
			}
			peers := managedLLDPPeers[localPort{observation.DeviceID, port}]
			managedPeer := ""
			if len(peers) == 1 {
				for peer := range peers {
					managedPeer = peer
				}
			}
			transitPossible := sourceFreshlyObserved(input.Sources, observation.DeviceID, SourceBridgeFDB, input.At) &&
				sourceFreshlyObserved(input.Sources, observation.DeviceID, SourceBridgeSTP, input.At) &&
				attachment == PortAttachmentPhysical && portStates[entry.Port] == "forwarding" &&
				managedPeer != "" && child != managedPeer
			ambiguities := []string{identityAmbiguity}
			if transitPossible {
				ambiguities = append(ambiguities, managedLinkTransitAmbiguity)
			}
			if len(peers) > 1 {
				ambiguities = append(ambiguities, "bridge port has multiple managed LLDP peers")
			}
			if port == "" {
				ambiguities = append(ambiguities, "bridge port number could not be mapped to an interface")
				result.Gaps = append(result.Gaps, fmt.Sprintf("device:%d/port-mapping: bridge %s port %d is unknown", observation.DeviceID, observation.Bridge, entry.Port))
			}
			if medium == "unknown" {
				ambiguities = append(ambiguities, "bridge evidence does not identify link medium")
				result.Gaps = append(result.Gaps, fmt.Sprintf("device:%d/medium: bridge %s port %d is unclassified", observation.DeviceID, observation.Bridge, entry.Port))
			}
			detail := map[string]any{
				"bridge": observation.Bridge, "port_number": entry.Port, "observed_mac": mac,
				"vlan_available": false,
			}
			if port != "" {
				detail["interface"] = port
			}
			if attachment != "" {
				detail["attachment"] = attachment
			}
			if state := portStates[entry.Port]; state != "" {
				detail[stpStateDetail] = state
			}
			if transitPossible {
				detail[managedLinkTransitDetail] = true
				detail[managedLinkPeerDetail] = managedPeer
			}
			parentID := observation.DeviceID
			confidence := "inferred"
			if transitPossible || identityAmbiguity != "" || len(peers) > 1 || port == "" || medium == "unknown" {
				confidence = "ambiguous"
			}
			edge := model.TopologyEdge{
				ChildNode: child, ChildMAC: mac, ParentNode: parent,
				ParentDeviceID: &parentID, ParentPort: port, Medium: medium,
				Confidence: confidence, ValidFrom: input.At, LastSeen: input.At,
			}
			add(edge, EdgeEvidence{Kind: "bridge_fdb", Source: SourceBridgeFDB, DeviceID: observation.DeviceID, Detail: detail}, ambiguities...)

			for _, neighbor := range neighborByDeviceMAC[observation.DeviceID][mac] {
				add(edge, EdgeEvidence{
					Kind: "neighbor", Source: SourceNeighbors(neighbor.Family), DeviceID: observation.DeviceID,
					Detail: map[string]any{"address": neighbor.Address, "interface": neighbor.Interface, "state": neighbor.State, "observed_mac": mac},
				}, ambiguities...)
			}
		}
	}

	for _, association := range input.Associations {
		parent, ok := deviceNodes[association.DeviceID]
		if !ok {
			return InferenceResult{}, fmt.Errorf("topology: association references unknown device %d", association.DeviceID)
		}
		if !validInterfaceName(association.Interface) {
			return InferenceResult{}, errors.New("topology: valid association interface is required")
		}
		mac, err := canonicalMAC(association.MAC)
		if err != nil {
			return InferenceResult{}, err
		}
		child, identityAmbiguity := resolver.resolve(mac)
		if child == parent {
			continue
		}
		parentID := association.DeviceID
		confidence := "measured"
		if identityAmbiguity != "" {
			confidence = "ambiguous"
		}
		add(model.TopologyEdge{
			ChildNode: child, ChildMAC: mac, ParentNode: parent,
			ParentDeviceID: &parentID, ParentPort: association.Interface,
			Medium: "wireless", Confidence: confidence, ValidFrom: input.At, LastSeen: input.At,
		}, EdgeEvidence{
			Kind: "association", Source: SourceAssociations, DeviceID: association.DeviceID,
			Detail: map[string]any{"interface": association.Interface, "observed_mac": mac},
		}, identityAmbiguity)
	}

	for _, observed := range freshLLDP {
		link, parent, child, mac := observed.link, observed.parent, observed.child, observed.mac
		identityAmbiguity := observed.identityAmbiguity
		if child == parent {
			continue
		}
		parentID := link.DeviceID
		confidence := "measured"
		if identityAmbiguity != "" {
			confidence = "ambiguous"
		}
		add(model.TopologyEdge{
			ChildNode: child, ChildMAC: mac, ParentNode: parent,
			ParentDeviceID: &parentID, ParentPort: link.Port,
			Medium: "wired", Confidence: confidence, ValidFrom: input.At, LastSeen: input.At,
		}, EdgeEvidence{
			Kind: "lldp_neighbor", Source: SourceLLDP, DeviceID: link.DeviceID,
			Detail: map[string]any{"local_port": link.Port, "remote_mac": mac},
		}, identityAmbiguity)
	}

	for _, uplink := range input.Uplinks {
		child, ok := deviceNodes[uplink.DeviceID]
		if !ok {
			return InferenceResult{}, fmt.Errorf("topology: uplink references unknown device %d", uplink.DeviceID)
		}
		if !uplink.Active {
			continue
		}
		if !validInterfaceName(uplink.Interface) {
			return InferenceResult{}, errors.New("topology: valid active uplink interface is required")
		}
		detail := map[string]any{"interface": uplink.Interface, "active": true}
		if uplink.LogicalInterface != "" && uplink.LogicalInterface != uplink.Interface {
			detail["logical_interface"] = uplink.LogicalInterface
		}
		add(model.TopologyEdge{
			ChildNode: child, ParentNode: InternetNode,
			ParentPort: uplink.Interface, Medium: "uplink", Confidence: "measured",
			ValidFrom: input.At, LastSeen: input.At,
		}, EdgeEvidence{
			Kind: "default_route", Source: SourceDefaultRoute, DeviceID: uplink.DeviceID,
			Detail: detail,
		})
	}

	for _, candidate := range candidates {
		sortEvidence(candidate.evidence)
		for _, evidence := range candidate.evidence {
			var deviceID *int64
			if evidence.DeviceID > 0 {
				id := evidence.DeviceID
				deviceID = &id
			}
			candidate.edge.Evidence = append(candidate.edge.Evidence, model.TopologyEvidence{
				Kind: evidence.Kind, Source: evidence.Source, DeviceID: deviceID,
				Detail: evidence.Detail,
			})
		}
	}
	pruneContradictedAggregateCandidates(candidates)
	markCompetingParents(candidates)
	for _, candidate := range candidates {
		ambiguities := sortedSet(candidate.ambiguities)
		candidate.edge.Ambiguities = ambiguities
		if len(ambiguities) > 0 {
			candidate.edge.Confidence = "ambiguous"
		}
		result.Edges = append(result.Edges, candidate.edge)
	}
	sort.Slice(result.Edges, func(i, j int) bool {
		a, b := result.Edges[i], result.Edges[j]
		return edgeSortKey(a) < edgeSortKey(b)
	})
	result.Gaps = uniqueSorted(result.Gaps)
	result.Complete = len(result.Gaps) == 0
	return result, nil
}

func newIdentityResolver(devices []InventoryDevice, clients []InventoryClient) (*identityResolver, map[int64]string, error) {
	r := &identityResolver{devices: map[string]map[string]bool{}, clients: map[string]bool{}}
	nodes := map[int64]string{}
	primaryNodes := map[string]int64{}
	for _, device := range devices {
		if device.ID <= 0 || nodes[device.ID] != "" {
			return nil, nil, fmt.Errorf("topology: invalid or duplicate device id %d", device.ID)
		}
		primary, err := canonicalMAC(device.PrimaryMAC)
		if err != nil {
			return nil, nil, fmt.Errorf("topology: device %d inventory MAC: %w", device.ID, err)
		}
		if prior := primaryNodes[primary]; prior != 0 {
			return nil, nil, fmt.Errorf("topology: devices %d and %d share inventory MAC %s", prior, device.ID, primary)
		}
		primaryNodes[primary] = device.ID
		node := deviceNode(primary)
		nodes[device.ID] = node
		for _, raw := range append([]string{primary}, device.Aliases...) {
			if raw == "" {
				continue
			}
			mac, err := canonicalMAC(raw)
			if err != nil {
				return nil, nil, err
			}
			if r.devices[mac] == nil {
				r.devices[mac] = map[string]bool{}
			}
			r.devices[mac][node] = true
		}
	}
	for _, client := range clients {
		mac, err := canonicalMAC(client.MAC)
		if err != nil {
			return nil, nil, err
		}
		r.clients[mac] = true
	}
	return r, nodes, nil
}

func (r *identityResolver) resolve(mac string) (string, string) {
	ids := r.devices[mac]
	if len(ids) == 1 {
		for node := range ids {
			return node, ""
		}
	}
	if len(ids) > 1 {
		var refs []string
		for node := range ids {
			refs = append(refs, node)
		}
		sort.Strings(refs)
		return "mac:" + mac, "MAC alias belongs to multiple managed devices: " + strings.Join(refs, ", ")
	}
	if r.clients[mac] {
		return "client:" + mac, ""
	}
	return "mac:" + mac, ""
}

func pruneContradictedAggregateCandidates(candidates map[edgeKey]*edgeCandidate) {
	edges := make([]model.TopologyEdge, 0, len(candidates))
	for _, candidate := range candidates {
		edges = append(edges, candidate.edge)
	}
	contradicted := contradictedAggregateEdgeKeys(edges)
	for key, candidate := range candidates {
		if contradicted[edgeSortKey(candidate.edge)] {
			delete(candidates, key)
		}
	}
}

// An aggregate CPU/VLAN bridge member can see MACs from either side of a
// legacy switch. It is contradicted by an exact association above its device,
// an exact physical observation in the opposite direction, or exact physical
// observations on different ports of the same parent. Equal placements and
// associations to different devices remain ambiguous.
func contradictedAggregateEdgeKeys(edges []model.TopologyEdge) map[string]bool {
	physical := map[string][]model.TopologyEdge{}
	associationParents := map[string]map[string]bool{}
	for _, edge := range edges {
		if edgePortAttachment(edge) == PortAttachmentPhysical {
			physical[edge.ChildNode] = append(physical[edge.ChildNode], edge)
		}
		if edgeHasAssociation(edge) {
			if associationParents[edge.ChildNode] == nil {
				associationParents[edge.ChildNode] = map[string]bool{}
			}
			associationParents[edge.ChildNode][edge.ParentNode] = true
		}
	}
	contradicted := map[string]bool{}
	for _, edge := range edges {
		if edgePortAttachment(edge) != PortAttachmentAggregate {
			continue
		}
		for _, reverse := range physical[edge.ParentNode] {
			if reverse.ParentNode == edge.ChildNode {
				contradicted[edgeSortKey(edge)] = true
				break
			}
		}
		if contradicted[edgeSortKey(edge)] ||
			len(associationParents[edge.ChildNode]) > 1 {
			continue
		}
		for associationParent := range associationParents[edge.ChildNode] {
			placements := physical[edge.ParentNode]
			if len(placements) == 0 {
				break
			}
			allBelowAssociationParent := true
			for _, placement := range placements {
				if placement.ParentNode != associationParent {
					allBelowAssociationParent = false
					break
				}
			}
			if allBelowAssociationParent {
				contradicted[edgeSortKey(edge)] = true
			}
		}
		if contradicted[edgeSortKey(edge)] ||
			len(physical[edge.ChildNode]) != 1 || len(physical[edge.ParentNode]) != 1 {
			continue
		}
		child, aggregateParent := physical[edge.ChildNode][0], physical[edge.ParentNode][0]
		if child.ParentNode == aggregateParent.ParentNode && child.ParentPort != "" &&
			aggregateParent.ParentPort != "" && child.ParentPort != aggregateParent.ParentPort {
			contradicted[edgeSortKey(edge)] = true
		}
	}
	return contradicted
}

func edgeHasAssociation(edge model.TopologyEdge) bool {
	for _, evidence := range edge.Evidence {
		if evidence.Kind == "association" && evidence.Source == SourceAssociations {
			return true
		}
	}
	return false
}

func edgeEvidenceConfidence(edge model.TopologyEdge) string {
	// An operator's pin is never measured or inferred, whatever else the
	// edge carries: it is its own confidence, "pinned".
	for _, evidence := range edge.Evidence {
		if evidence.Kind == EvidenceManual {
			return ConfidencePinned
		}
	}
	if len(edge.Ambiguities) > 0 {
		return "ambiguous"
	}
	for _, evidence := range edge.Evidence {
		switch evidence.Kind {
		case "association", "lldp_neighbor", "default_route":
			return "measured"
		}
	}
	for _, evidence := range edge.Evidence {
		if evidence.Kind == "bridge_fdb" {
			return "inferred"
		}
	}
	if edge.Confidence == "measured" || edge.Confidence == "inferred" {
		return edge.Confidence
	}
	return "ambiguous"
}

func edgePortAttachment(edge model.TopologyEdge) string {
	attachment := ""
	for _, evidence := range edge.Evidence {
		value, _ := evidence.Detail["attachment"].(string)
		if value == PortAttachmentPhysical {
			return value
		}
		if value == PortAttachmentAggregate {
			attachment = value
		}
	}
	return attachment
}

func markCompetingParents(candidates map[edgeKey]*edgeCandidate) {
	parents := map[string]map[string]bool{}
	for key := range candidates {
		if key.parent == InternetNode {
			continue
		}
		if parents[key.child] == nil {
			parents[key.child] = map[string]bool{}
		}
		parents[key.child][key.parent+"\x00"+key.port] = true
	}
	for key, candidate := range candidates {
		if len(parents[key.child]) > 1 {
			candidate.ambiguities[competingParentsAmbiguity] = true
			candidate.edge.Confidence = "ambiguous"
		}
	}
}

func normalizedSourceStates(states []model.TopologySourceObservation) []model.TopologySourceObservation {
	out := append([]model.TopologySourceObservation(nil), states...)
	for i := range out {
		out[i].Reason = safeReason(out[i].Reason)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DeviceID == out[j].DeviceID {
			return out[i].Source < out[j].Source
		}
		return out[i].DeviceID < out[j].DeviceID
	})
	return out
}

func sourceFreshlyObserved(states []model.TopologySourceObservation, deviceID int64, source string, at int64) bool {
	for _, state := range states {
		if state.DeviceID == deviceID && state.Source == source {
			return state.State == model.TopologySourceObserved && state.ObservedAt == at
		}
	}
	return false
}

func validateSourceStates(states []model.TopologySourceObservation, deviceNodes map[int64]string) error {
	seen := map[string]bool{}
	for _, state := range states {
		if deviceNodes[state.DeviceID] == "" {
			return fmt.Errorf("topology: source %q references unknown device %d", state.Source, state.DeviceID)
		}
		if strings.TrimSpace(state.Source) != state.Source || state.Source == "" || state.ObservedAt <= 0 {
			return errors.New("topology: source requires a name and observation time")
		}
		switch state.State {
		case model.TopologySourceUnknown, model.TopologySourceEmpty,
			model.TopologySourceObserved, model.TopologySourceError:
		default:
			return fmt.Errorf("topology: source %q has invalid state %q", state.Source, state.State)
		}
		key := strconv.FormatInt(state.DeviceID, 10) + "\x00" + state.Source
		if seen[key] {
			return fmt.Errorf("topology: duplicate source state for device %d/%s", state.DeviceID, state.Source)
		}
		seen[key] = true
	}
	return nil
}

func sourceGaps(states []model.TopologySourceObservation) []string {
	var gaps []string
	for _, state := range states {
		if state.State == model.TopologySourceObserved || state.State == model.TopologySourceEmpty {
			continue
		}
		reason := state.Reason
		if reason == "" {
			reason = string(state.State)
		}
		gaps = append(gaps, fmt.Sprintf("device:%d/%s: %s", state.DeviceID, state.Source, reason))
	}
	return gaps
}

func safeReason(reason string) string {
	reason = strings.Join(strings.FieldsFunc(reason, unicode.IsSpace), " ")
	if chars := []rune(reason); len(chars) > 240 {
		reason = string(chars[:240])
	}
	return reason
}

func sortEvidence(evidence []EdgeEvidence) {
	sort.Slice(evidence, func(i, j int) bool {
		a, _ := json.Marshal(evidence[i].Detail)
		b, _ := json.Marshal(evidence[j].Detail)
		left := evidence[i].Source + "\x00" + evidence[i].Kind + "\x00" + strconv.FormatInt(evidence[i].DeviceID, 10) + "\x00" + string(a)
		right := evidence[j].Source + "\x00" + evidence[j].Kind + "\x00" + strconv.FormatInt(evidence[j].DeviceID, 10) + "\x00" + string(b)
		return left < right
	})
}

func edgeSortKey(edge model.TopologyEdge) string {
	return edge.ChildNode + "\x00" + edge.ParentNode + "\x00" + edge.ParentPort + "\x00" + edge.Medium
}

func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func uniqueSorted(values []string) []string {
	set := map[string]bool{}
	for _, value := range values {
		if value != "" {
			set[value] = true
		}
	}
	return sortedSet(set)
}

func deviceNode(mac string) string { return "device:" + mac }

// DeviceNodeFor is the topology node of a managed device with this inventory
// MAC, as the inference names it; "" for a MAC that does not parse.
func DeviceNodeFor(mac string) string {
	primary, err := canonicalMAC(mac)
	if err != nil {
		return ""
	}
	return deviceNode(primary)
}

// ClientNodeFor is the topology node of a client with this MAC; "" for a
// MAC that does not parse.
func ClientNodeFor(mac string) string {
	canonical, err := canonicalMAC(mac)
	if err != nil {
		return ""
	}
	return "client:" + canonical
}

// IntervalChanges describes the minimum durable writes for a new inference.
// Missing edges close only after a complete observation; a denied source may
// not turn silence into a disconnection event.
type IntervalChanges struct {
	Upsert []model.TopologyEdge
	Close  []model.TopologyEdge
}

func ReconcileIntervals(active, observed []model.TopologyEdge, at int64, complete bool) (IntervalChanges, error) {
	if at <= 0 {
		return IntervalChanges{}, errors.New("topology: reconciliation time must be positive")
	}
	byKey := map[string]model.TopologyEdge{}
	for _, edge := range active {
		if edge.ValidTo != nil {
			return IntervalChanges{}, fmt.Errorf("topology: edge %d is not active", edge.ID)
		}
		if edge.ValidFrom <= 0 || edge.LastSeen < edge.ValidFrom || at < edge.LastSeen {
			return IntervalChanges{}, fmt.Errorf("topology: edge %d has an invalid or future interval", edge.ID)
		}
		key := edgeSortKey(edge)
		if _, duplicate := byKey[key]; duplicate {
			return IntervalChanges{}, fmt.Errorf("topology: duplicate active edge %q", key)
		}
		byKey[key] = edge
	}
	changes := IntervalChanges{}
	seen := map[string]bool{}
	for _, edge := range observed {
		key := edgeSortKey(edge)
		if seen[key] {
			return IntervalChanges{}, fmt.Errorf("topology: duplicate observed edge %q", key)
		}
		seen[key] = true
		if prior, ok := byKey[key]; ok {
			same, err := sameTopologySemantics(prior, edge)
			if err != nil {
				return IntervalChanges{}, err
			}
			if same {
				edge.ID = prior.ID
				edge.ValidFrom = prior.ValidFrom
			} else {
				// Geometry alone is not the interval identity. Confidence,
				// ambiguity and evidence are facts at a point in time; rewriting
				// them on the old row would make historical replay describe the
				// present. End the old semantic version and start a new one.
				closedAt := at
				prior.ValidTo = &closedAt
				changes.Close = append(changes.Close, prior)
				edge.ID = 0
				edge.ValidFrom = at
			}
		}
		edge.ValidTo = nil
		edge.LastSeen = at
		if edge.ValidFrom == 0 {
			edge.ValidFrom = at
		}
		changes.Upsert = append(changes.Upsert, edge)
	}
	if complete {
		for key, edge := range byKey {
			if seen[key] {
				continue
			}
			closedAt := at
			edge.ValidTo = &closedAt
			changes.Close = append(changes.Close, edge)
		}
	}
	sort.Slice(changes.Upsert, func(i, j int) bool { return edgeSortKey(changes.Upsert[i]) < edgeSortKey(changes.Upsert[j]) })
	sort.Slice(changes.Close, func(i, j int) bool { return edgeSortKey(changes.Close[i]) < edgeSortKey(changes.Close[j]) })
	return changes, nil
}

// ReconcileIntervalsBySource closes a disappeared edge only when every source
// that originally established that edge answered this cycle. It also retains
// the prior semantic payload when a same-geometry observation has only partial
// source coverage. Presentation gaps such as brctl's missing VLAN do not freeze
// valid FDB interval changes, while an unavailable source cannot manufacture a
// link-down or a new historical version.
func ReconcileIntervalsBySource(active, observed []model.TopologyEdge, at int64,
	sources []model.TopologySourceObservation) (IntervalChanges, error) {
	states := map[string]model.TopologySourceObservation{}
	for _, source := range sources {
		if source.DeviceID <= 0 || strings.TrimSpace(source.Source) != source.Source || source.Source == "" ||
			source.ObservedAt <= 0 || source.ObservedAt > at {
			return IntervalChanges{}, errors.New("topology: source-aware reconciliation requires device and source")
		}
		switch source.State {
		case model.TopologySourceUnknown, model.TopologySourceEmpty,
			model.TopologySourceObserved, model.TopologySourceError:
		default:
			return IntervalChanges{}, fmt.Errorf("topology: source %q has invalid state %q", source.Source, source.State)
		}
		key := sourceStateKey(source.DeviceID, source.Source)
		if _, duplicate := states[key]; duplicate {
			return IntervalChanges{}, fmt.Errorf("topology: duplicate source state for device %d/%s", source.DeviceID, source.Source)
		}
		states[key] = source
	}
	activeByKey := make(map[string]model.TopologyEdge, len(active))
	for _, edge := range active {
		activeByKey[edgeSortKey(edge)] = edge
	}
	observed = append([]model.TopologyEdge(nil), observed...)
	for i, edge := range observed {
		prior, ok := activeByKey[edgeSortKey(edge)]
		if ok && !edgeSemanticSourcesAnswered(prior, states) {
			observed[i] = withTopologySemantics(edge, prior)
		}
	}
	changes, err := ReconcileIntervals(active, observed, at, false)
	if err != nil {
		return IntervalChanges{}, err
	}
	seen := map[string]bool{}
	for _, edge := range observed {
		seen[edgeSortKey(edge)] = true
	}
	for _, edge := range active {
		if seen[edgeSortKey(edge)] || !edgeSourcesAnswered(edge, states) {
			continue
		}
		closedAt := at
		edge.ValidTo = &closedAt
		changes.Close = append(changes.Close, edge)
	}
	sort.Slice(changes.Close, func(i, j int) bool {
		return edgeSortKey(changes.Close[i]) < edgeSortKey(changes.Close[j])
	})
	changes, err = reconcileFleetCompetingParents(active, changes, at)
	if err != nil {
		return IntervalChanges{}, err
	}
	return changes, nil
}

func reconcileFleetCompetingParents(active []model.TopologyEdge, changes IntervalChanges,
	at int64) (IntervalChanges, error) {
	closed := map[int64]bool{}
	for _, edge := range changes.Close {
		closed[edge.ID] = true
	}
	future := map[string]model.TopologyEdge{}
	prior := map[string]model.TopologyEdge{}
	for _, edge := range active {
		key := edgeSortKey(edge)
		prior[key] = edge
		if !closed[edge.ID] {
			future[key] = edge
		}
	}
	for _, edge := range changes.Upsert {
		future[edgeSortKey(edge)] = edge
	}
	observedKeys := make(map[string]bool, len(changes.Upsert))
	for _, edge := range changes.Upsert {
		observedKeys[edgeSortKey(edge)] = true
	}
	edges := make([]model.TopologyEdge, 0, len(future))
	for _, edge := range future {
		edges = append(edges, edge)
	}
	contradicted := contradictedAggregateEdgeKeys(edges)
	for key := range unrootedAggregateEdgeKeys(edges) {
		contradicted[key] = true
	}
	for key := range unrootedManagedDeviceLLDPEdgeKeys(edges) {
		contradicted[key] = true
	}
	for key := range reciprocalManagedDeviceEdgeKeys(edges) {
		contradicted[key] = true
	}
	for key := range contradicted {
		edge := future[key]
		delete(future, key)
		if edge.ID == 0 || closed[edge.ID] {
			continue
		}
		closedAt := at
		edge.ValidTo = &closedAt
		changes.Close = append(changes.Close, edge)
		closed[edge.ID] = true
	}
	parents := map[string]map[string]bool{}
	for _, edge := range future {
		if edge.ParentNode == InternetNode {
			continue
		}
		if parents[edge.ChildNode] == nil {
			parents[edge.ChildNode] = map[string]bool{}
		}
		parents[edge.ChildNode][edge.ParentNode+"\x00"+edge.ParentPort] = true
	}
	for key, edge := range future {
		other := make([]string, 0, len(edge.Ambiguities))
		hadCompetition := false
		for _, ambiguity := range edge.Ambiguities {
			if ambiguity == competingParentsAmbiguity {
				hadCompetition = true
				continue
			}
			other = append(other, ambiguity)
		}
		edge.Ambiguities = other
		if len(parents[edge.ChildNode]) > 1 {
			edge.Ambiguities = append(edge.Ambiguities, competingParentsAmbiguity)
			edge.Confidence = "ambiguous"
		} else if hadCompetition {
			edge.Confidence = edgeEvidenceConfidence(edge)
		}
		sort.Strings(edge.Ambiguities)
		future[key] = edge
	}
	upserts := make([]model.TopologyEdge, 0, len(future))
	for key, edge := range future {
		old, existed := prior[key]
		wasObserved := observedKeys[key]
		split := false
		if existed && !closed[old.ID] {
			same, err := sameTopologySemantics(old, edge)
			if err != nil {
				return IntervalChanges{}, err
			}
			if !same {
				closedAt := at
				old.ValidTo = &closedAt
				changes.Close = append(changes.Close, old)
				closed[old.ID] = true
				edge.ID = 0
				edge.ValidFrom = at
				edge.ValidTo = nil
				edge.LastSeen = at
				split = true
			}
		}
		if wasObserved || !existed || split {
			upserts = append(upserts, edge)
		}
	}
	sort.Slice(upserts, func(i, j int) bool { return edgeSortKey(upserts[i]) < edgeSortKey(upserts[j]) })
	sort.Slice(changes.Close, func(i, j int) bool {
		return edgeSortKey(changes.Close[i]) < edgeSortKey(changes.Close[j])
	})
	changes.Upsert = upserts
	return changes, nil
}

// CurrentPresentationEdges hides a possible managed-link transit placement only
// while that exact LLDP peer resolves through recent, successful evidence to a
// direct observation of the same child. Raw intervals remain intact so history
// and later moves keep their provenance.
func CurrentPresentationEdges(edges []model.TopologyEdge, sources []model.TopologySourceObservation,
	at, maxSourceAge int64) []model.TopologyEdge {
	states := map[string]model.TopologySourceObservation{}
	for _, state := range sources {
		key := sourceStateKey(state.DeviceID, state.Source)
		if prior, ok := states[key]; !ok || state.ObservedAt > prior.ObservedAt {
			states[key] = state
		}
	}
	direct := map[string]map[string]bool{}
	for _, edge := range edges {
		if !edgeHasFreshDirectEvidence(edge, states, at, maxSourceAge) {
			continue
		}
		if direct[edge.ChildNode] == nil {
			direct[edge.ChildNode] = map[string]bool{}
		}
		direct[edge.ChildNode][edge.ParentNode] = true
	}
	type placement struct {
		child, parent string
	}
	type transit struct {
		index  int
		parent string
		fresh  bool
	}
	byPeer := map[placement][]transit{}
	for i, edge := range edges {
		peer, possible := managedLinkTransitPeer(edge)
		if !possible {
			continue
		}
		key := placement{child: edge.ChildNode, parent: peer}
		byPeer[key] = append(byPeer[key], transit{
			index: i, parent: edge.ParentNode,
			fresh: managedLinkTransitRecentlyObserved(edge, states, at, maxSourceAge),
		})
	}
	resolved := map[placement]bool{}
	queue := make([]placement, 0)
	for child, parents := range direct {
		for parent := range parents {
			key := placement{child: child, parent: parent}
			resolved[key] = true
			queue = append(queue, key)
		}
	}
	hidden := make([]bool, len(edges))
	for head := 0; head < len(queue); head++ {
		for _, candidate := range byPeer[queue[head]] {
			hidden[candidate.index] = true
			if !candidate.fresh {
				continue
			}
			upstream := placement{child: queue[head].child, parent: candidate.parent}
			if resolved[upstream] {
				continue
			}
			resolved[upstream] = true
			queue = append(queue, upstream)
		}
	}
	visible := make([]model.TopologyEdge, 0, len(edges))
	for i, edge := range edges {
		if hidden[i] {
			continue
		}
		edge.Ambiguities = append([]string{}, edge.Ambiguities...)
		visible = append(visible, edge)
	}
	parents := map[string]map[string]bool{}
	for _, edge := range visible {
		if edge.ParentNode == InternetNode {
			continue
		}
		if parents[edge.ChildNode] == nil {
			parents[edge.ChildNode] = map[string]bool{}
		}
		parents[edge.ChildNode][edge.ParentNode+"\x00"+edge.ParentPort] = true
	}
	for i := range visible {
		ambiguities := visible[i].Ambiguities[:0]
		for _, ambiguity := range visible[i].Ambiguities {
			if ambiguity != competingParentsAmbiguity {
				ambiguities = append(ambiguities, ambiguity)
			}
		}
		visible[i].Ambiguities = ambiguities
		if len(parents[visible[i].ChildNode]) > 1 {
			visible[i].Ambiguities = append(visible[i].Ambiguities, competingParentsAmbiguity)
			visible[i].Confidence = "ambiguous"
		} else {
			visible[i].Confidence = edgeEvidenceConfidence(visible[i])
		}
		sort.Strings(visible[i].Ambiguities)
	}
	return visible
}

func managedLinkTransitPeer(edge model.TopologyEdge) (string, bool) {
	if edgeHasAssociation(edge) || edgeHasLLDP(edge) {
		return "", false
	}
	peer := ""
	for _, evidence := range edge.Evidence {
		if evidence.Kind != "bridge_fdb" {
			continue
		}
		possible, _ := evidence.Detail[managedLinkTransitDetail].(bool)
		candidate, _ := evidence.Detail[managedLinkPeerDetail].(string)
		attachment, _ := evidence.Detail["attachment"].(string)
		stpState, _ := evidence.Detail[stpStateDetail].(string)
		if evidence.DeviceID == nil || !possible || attachment != PortAttachmentPhysical ||
			stpState != "forwarding" || !strings.HasPrefix(candidate, "device:") ||
			(peer != "" && peer != candidate) {
			return "", false
		}
		peer = candidate
	}
	return peer, peer != ""
}

func managedLinkTransitRecentlyObserved(edge model.TopologyEdge,
	states map[string]model.TopologySourceObservation, at, maxSourceAge int64) bool {
	found := false
	for _, evidence := range edge.Evidence {
		if evidence.Kind != "bridge_fdb" {
			continue
		}
		if evidence.DeviceID == nil ||
			!sourceRecentlyObserved(states, *evidence.DeviceID, SourceBridgeFDB, at, maxSourceAge) ||
			!sourceRecentlyObserved(states, *evidence.DeviceID, SourceBridgeSTP, at, maxSourceAge) ||
			!sourceRecentlyObserved(states, *evidence.DeviceID, SourceLLDP, at, maxSourceAge) {
			return false
		}
		found = true
	}
	return found
}

func edgeHasFreshDirectEvidence(edge model.TopologyEdge,
	states map[string]model.TopologySourceObservation, at, maxSourceAge int64) bool {
	for _, ambiguity := range edge.Ambiguities {
		if ambiguity != competingParentsAmbiguity {
			return false
		}
	}
	for _, evidence := range edge.Evidence {
		if evidence.DeviceID == nil {
			continue
		}
		switch evidence.Kind {
		case "association", "lldp_neighbor":
			if sourceRecentlyObserved(states, *evidence.DeviceID, evidence.Source, at, maxSourceAge) {
				return true
			}
		case "bridge_fdb":
			possible, _ := evidence.Detail[managedLinkTransitDetail].(bool)
			attachment, _ := evidence.Detail["attachment"].(string)
			stpState, _ := evidence.Detail[stpStateDetail].(string)
			if !possible && attachment == PortAttachmentPhysical && stpState == "forwarding" &&
				sourceRecentlyObserved(states, *evidence.DeviceID, SourceBridgeFDB, at, maxSourceAge) &&
				sourceRecentlyObserved(states, *evidence.DeviceID, SourceBridgeSTP, at, maxSourceAge) {
				return true
			}
		}
	}
	return false
}

func sourceRecentlyObserved(states map[string]model.TopologySourceObservation, deviceID int64, source string,
	at, maxAge int64) bool {
	state := states[sourceStateKey(deviceID, source)]
	return state.State == model.TopologySourceObserved && state.ObservedAt <= at &&
		maxAge >= 0 && state.ObservedAt >= at-maxAge
}

// A managed-device LLDP observation has no inherent direction. Admit it only
// when its claimed parent already has a path to the proven Internet root. This
// withholds an AP's startup view of its upstream router until the gateway poll
// establishes the hierarchy, while retaining rooted downstream links.
func unrootedManagedDeviceLLDPEdgeKeys(edges []model.TopologyEdge) map[string]bool {
	depth := managedDeviceRootDepths(edges)
	unrooted := map[string]bool{}
	for _, edge := range edges {
		_, parentRooted := depth[edge.ParentNode]
		if edge.ID == 0 && strings.HasPrefix(edge.ChildNode, "device:") &&
			strings.HasPrefix(edge.ParentNode, "device:") && edgeHasLLDP(edge) &&
			!parentRooted {
			unrooted[edgeSortKey(edge)] = true
		}
	}
	return unrooted
}

func managedDeviceRootDepths(edges []model.TopologyEdge) map[string]int {
	depth := map[string]int{}
	for _, edge := range edges {
		if strings.HasPrefix(edge.ChildNode, "device:") && edge.ParentNode == InternetNode {
			depth[edge.ChildNode] = 0
		}
	}
	for changed := true; changed; {
		changed = false
		for _, edge := range edges {
			if !strings.HasPrefix(edge.ChildNode, "device:") ||
				!strings.HasPrefix(edge.ParentNode, "device:") {
				continue
			}
			parentDepth, rooted := depth[edge.ParentNode]
			childDepth, seen := depth[edge.ChildNode]
			if !rooted || seen && childDepth <= parentDepth+1 {
				continue
			}
			depth[edge.ChildNode], changed = parentDepth+1, true
		}
	}
	return depth
}

func edgeHasLLDP(edge model.TopologyEdge) bool {
	for _, evidence := range edge.Evidence {
		if evidence.Kind == "lldp_neighbor" && evidence.Source == SourceLLDP {
			return true
		}
	}
	return false
}

// LLDP reports the same physical link from both ends. A parent-child graph may
// retain only one direction: the device with a proven Internet/default-route
// attachment is the parent. Without exactly one such root, withholding both
// directions is safer than inventing a hierarchy from poll order or timestamps.
func reciprocalManagedDeviceEdgeKeys(edges []model.TopologyEdge) map[string]bool {
	type direction struct{ child, parent string }
	directions := map[direction][]model.TopologyEdge{}
	for _, edge := range edges {
		if strings.HasPrefix(edge.ChildNode, "device:") &&
			strings.HasPrefix(edge.ParentNode, "device:") && edgeHasLLDP(edge) {
			key := direction{edge.ChildNode, edge.ParentNode}
			directions[key] = append(directions[key], edge)
		}
	}
	depth := managedDeviceRootDepths(edges)

	contradicted := map[string]bool{}
	seen := map[direction]bool{}
	for key, forward := range directions {
		reverseKey := direction{key.parent, key.child}
		reverse := directions[reverseKey]
		if len(reverse) == 0 || seen[key] || seen[reverseKey] {
			continue
		}
		seen[key], seen[reverseKey] = true, true
		childDepth, childRooted := depth[key.child]
		parentDepth, parentRooted := depth[key.parent]
		suppressForward := !childRooted || !parentRooted || parentDepth >= childDepth
		suppressReverse := !childRooted || !parentRooted || childDepth >= parentDepth
		for _, edge := range forward {
			if suppressForward {
				contradicted[edgeSortKey(edge)] = true
			}
		}
		for _, edge := range reverse {
			if suppressReverse {
				contradicted[edgeSortKey(edge)] = true
			}
		}
	}
	return contradicted
}

// A legacy switch CPU/VLAN port sees traffic from both sides. Until the device
// carrying that aggregate port has a proven place in the fleet, treating those
// MACs as its children can invert the whole graph. Keep the evidence withheld;
// a later physical, wireless/mesh, or Internet placement makes it usable.
func unrootedAggregateEdgeKeys(edges []model.TopologyEdge) map[string]bool {
	rooted := map[string]bool{}
	for _, edge := range edges {
		if !strings.HasPrefix(edge.ChildNode, "device:") {
			continue
		}
		if edge.ParentNode == InternetNode || edgePortAttachment(edge) == PortAttachmentPhysical ||
			edge.Medium == "wireless" || edge.Medium == "mesh" {
			rooted[edge.ChildNode] = true
		}
	}
	unrooted := map[string]bool{}
	for _, edge := range edges {
		if edgePortAttachment(edge) == PortAttachmentAggregate && !rooted[edge.ParentNode] {
			unrooted[edgeSortKey(edge)] = true
		}
	}
	return unrooted
}

// sameTopologySemantics deliberately ignores interval identity and observation
// time. JSON normalises numbers restored from SQLite (float64) and freshly
// inferred integers to the same representation, avoiding a split on every poll.
func sameTopologySemantics(left, right model.TopologyEdge) (bool, error) {
	type semanticEdge struct {
		ChildMAC     string
		ParentDevice *int64
		Confidence   string
		Evidence     []model.TopologyEvidence
		Ambiguities  []string
	}
	normalize := func(edge model.TopologyEdge) semanticEdge {
		evidence := edge.Evidence
		if evidence == nil {
			evidence = []model.TopologyEvidence{}
		}
		ambiguities := edge.Ambiguities
		if ambiguities == nil {
			ambiguities = []string{}
		}
		return semanticEdge{
			ChildMAC: edge.ChildMAC, ParentDevice: edge.ParentDeviceID,
			Confidence: edge.Confidence, Evidence: evidence, Ambiguities: ambiguities,
		}
	}
	a, err := json.Marshal(normalize(left))
	if err != nil {
		return false, fmt.Errorf("topology: encode prior edge semantics: %w", err)
	}
	b, err := json.Marshal(normalize(right))
	if err != nil {
		return false, fmt.Errorf("topology: encode observed edge semantics: %w", err)
	}
	return string(a) == string(b), nil
}

func withTopologySemantics(edge, prior model.TopologyEdge) model.TopologyEdge {
	edge.ChildMAC = prior.ChildMAC
	edge.ParentDeviceID = prior.ParentDeviceID
	edge.Confidence = prior.Confidence
	edge.Evidence = append([]model.TopologyEvidence(nil), prior.Evidence...)
	edge.Ambiguities = append([]string(nil), prior.Ambiguities...)
	return edge
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func edgeSourcesAnswered(edge model.TopologyEdge, states map[string]model.TopologySourceObservation) bool {
	required := map[string]bool{}
	for _, evidence := range edge.Evidence {
		switch evidence.Source {
		case SourceBridgeFDB, SourceAssociations, SourceLLDP, SourceDefaultRoute:
			if evidence.DeviceID == nil {
				return false
			}
			required[sourceStateKey(*evidence.DeviceID, evidence.Source)] = true
		}
	}
	if len(required) == 0 {
		return false
	}
	for key := range required {
		state := states[key]
		if state.ObservedAt <= edge.LastSeen ||
			(state.State != model.TopologySourceObserved && state.State != model.TopologySourceEmpty) {
			return false
		}
	}
	return true
}

func edgeSemanticSourcesAnswered(edge model.TopologyEdge,
	states map[string]model.TopologySourceObservation) bool {
	required := map[string]bool{}
	for _, evidence := range edge.Evidence {
		if evidence.Source == "" || evidence.DeviceID == nil {
			return false
		}
		required[sourceStateKey(*evidence.DeviceID, evidence.Source)] = true
	}
	if len(required) == 0 {
		return false
	}
	for key := range required {
		state := states[key]
		if state.ObservedAt <= edge.LastSeen ||
			(state.State != model.TopologySourceObserved && state.State != model.TopologySourceEmpty) {
			return false
		}
	}
	return true
}

func sourceStateKey(deviceID int64, source string) string {
	return strconv.FormatInt(deviceID, 10) + "\x00" + source
}

// WireGuard tunnels (Phase 34). A tunnel edge is a WireGuard peer of one
// adopted router whose far end the controller can name: another adopted
// router, or a host the same router saw at that address. It is drawn only on
// evidence the edge carries and never claims more than "inferred": a peer
// relationship read from configuration and runtime state is not a measured
// physical connection, and a handshake is not proof it carries traffic.
//
// The far end is named by key first. `wg show all public-key` (Phase 41)
// prints each interface's own public key, so an adopted router B is the far
// end of router A's peer P only when P's public key is the own key of one of
// B's WireGuard interfaces, from B's current read, and of no other router's
// interface. A key held by two routers (a copied configuration) or A's own
// key leaves P unresolved. The endpoint, a host-length allowed IP at that
// interface's address and B listing A's key back are added to a key-bound
// edge as evidence when they hold; none of them is needed, and none of them
// alone binds anything: an endpoint is the last source address of the
// peer's packets, which behind NAT is the NAT box's address, and default
// tunnel subnets (10.0.0.1, 10.0.0.2) repeat across unrelated tunnels.
//
// Without a key match, an endpoint or allowed IP that points at an adopted
// router leaves P unresolved with the reason (the key is not one of that
// router's, or that router's keys were not read), and so do the vetoes: an
// endpoint address held by two routers, an endpoint of a router with no
// WireGuard interface, a link-local endpoint, an endpoint that is A's own
// address, and an allowed IP that a router whose read is not current also
// holds. A route wider than one host (10.66.0.0/24, 0.0.0.0/0) is never a
// clue.
//
// A LAN host is never the far end. When no router clue points anywhere, the
// endpoint lies in one of A's own (non-upstream, non-WireGuard) subnets, no
// other router holds that address, P completed a recent handshake, and A's
// neighbour table, read completely and recently, has exactly one recently
// confirmed entry at that address on that subnet's interface, that entry is
// kept as evidence on the unresolved leaf: it names the host that held the
// address, and no read binds a key to a host (the key only rules out the
// routers whose keys were read). Host hints and DHCP leases (static
// /etc/ethers among them) only name the MAC; they are never evidence.
// Every peer without a key match is a leaf marked unresolved, with the
// reason, and never a link to a guessed end.

const (
	SourceWireGuard = "wg.show"
	MediumTunnel    = "tunnel"
	// TunnelEndPrefix starts the node of an unresolved far end.
	TunnelEndPrefix         = "tunnel:"
	EvidenceWireGuardPeer   = "wireguard_peer"
	EvidenceTunnelEndpoint  = "tunnel_endpoint_address"
	EvidenceTunnelAllowedIP = "tunnel_allowed_ip"
	EvidenceTunnelReverse   = "tunnel_reverse_peer"
	EvidenceTunnelKey       = "tunnel_public_key"
	EvidenceTunnelClient    = "tunnel_client_address"
	// TunnelHandshakeWindow is how close to its router's read, in seconds,
	// a peer's latest handshake must be for a LAN client's endpoint to count
	// as current: WireGuard renews a session every two minutes while it
	// carries packets.
	TunnelHandshakeWindow = 5 * 60
)

// TunnelDevice is what the controller holds about one adopted router.
type TunnelDevice struct {
	DeviceID int64
	Node     string // device:<inventory MAC>
	Name     string
	// Read is true when the router's WireGuard read is current and its
	// endpoints and allowed IPs were read: Interfaces and Peers are then
	// its complete WireGuard state. Otherwise it can be a far end by
	// address only, and offers no allowed-IP or reverse clue.
	Read   bool
	ReadAt int64 // Unix seconds of the read
	// ClockOffset is the router's clock minus the controller's, in seconds,
	// from the same poll as the read; nil when the clocks could not be
	// compared. Handshake times are the router's: without it no handshake
	// counts as recent.
	ClockOffset *int64
	Interfaces  []string
	// KeysRead is true when the same current read also read the
	// interfaces' own public keys; OwnKeys then maps each interface with
	// a private key to its public key, and an interface missing from it
	// has none.
	KeysRead bool
	OwnKeys  map[string]string
	// VetoKeys are own keys from this router's last read when that read is
	// not current (paused, failed or stale) but recent: they can only stop
	// another router from being named by the same key, never name this one.
	VetoKeys map[string]string
	Peers    []TunnelPeer
	// Host is the address the controller polls the router at, when that
	// is an IP address.
	Host      netip.Addr
	Addresses []TunnelAddress
	// Neighbors are the router's recently confirmed neighbour-table
	// entries, from a complete read no older than the address window.
	Neighbors []TunnelClient
}

// TunnelAddress is one interface address netifd reported.
type TunnelAddress struct {
	Interface string       // logical name, "wan"
	Device    string       // netdev, "wg0"
	Prefix    netip.Prefix // address and mask, "10.0.0.1/24"
	Upstream  bool         // carries the default route
}

// TunnelPeer is one WireGuard peer as the router printed it.
type TunnelPeer struct {
	Interface, PublicKey string
	Endpoint             netip.AddrPort // zero: "(none)"
	EndpointUnreadable   bool
	AllowedIPs           []netip.Prefix
	LatestHandshake      int64 // Unix seconds on the router's clock; 0 never
}

// TunnelClient is one recently confirmed neighbour-table entry of a router
// (ip neigh: reachable, delay or probe; never permanent or static).
type TunnelClient struct {
	Node    string // client:<mac>
	Name    string // from host hints or leases when they name the MAC
	Address netip.Addr
	Device  string // netdev the entry is on, "br-lan"
	Family  int
	State   string
}

type TunnelInput struct {
	At      int64 // Unix seconds
	Devices []TunnelDevice
}

// TunnelLink is one peer of one router on the map: an edge from the router
// (parent, port = its WireGuard interface) to the far end (child). ID is
// stable for the peer; an unresolved far end is the node TunnelEndNode.
type TunnelLink struct {
	ID       string
	Edge     model.TopologyEdge
	Resolved bool
	// Reason says why an unresolved far end is unresolved.
	Reason string
}

// TunnelEndNode is the node of a peer whose far end is not resolved.
func TunnelEndNode(deviceID int64, iface, publicKey string) string {
	return TunnelEndPrefix + tunnelPeerRef(deviceID, iface, publicKey)
}

func tunnelPeerRef(deviceID int64, iface, publicKey string) string {
	key, err := base64.StdEncoding.DecodeString(publicKey)
	ref := publicKey
	if err == nil {
		ref = base64.RawURLEncoding.EncodeToString(key)
	}
	return strconv.FormatInt(deviceID, 10) + ":" + iface + ":" + ref
}

// tunnelCandidate is the one router whose WireGuard interface address an
// allowed IP of the peer is.
type tunnelCandidate struct {
	device   *TunnelDevice
	evidence []EdgeEvidence
}

// keyHolder is one router interface whose own key is a peer's key.
type keyHolder struct {
	device *TunnelDevice
	iface  string
}

// InferTunnels resolves every peer of every router whose WireGuard read is
// current. It reads no router; the order of the result is stable.
func InferTunnels(input TunnelInput) []TunnelLink {
	var out []TunnelLink
	for i := range input.Devices {
		local := &input.Devices[i]
		if !local.Read {
			continue
		}
		for _, peer := range local.Peers {
			out = append(out, resolveTunnel(input, local, peer))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func resolveTunnel(input TunnelInput, local *TunnelDevice, peer TunnelPeer) TunnelLink {
	localID := local.DeviceID
	link := TunnelLink{ID: "wg:" + tunnelPeerRef(localID, peer.Interface, peer.PublicKey)}
	peerEvidence := EdgeEvidence{Kind: EvidenceWireGuardPeer, Source: SourceWireGuard, DeviceID: localID,
		Detail: tunnelPeerDetail(peer)}
	edge := model.TopologyEdge{
		ParentNode: local.Node, ParentDeviceID: &localID, ParentPort: peer.Interface,
		Medium: MediumTunnel, ValidFrom: local.ReadAt * 1000, LastSeen: local.ReadAt * 1000,
	}
	unresolved := func(reason string, extra []EdgeEvidence) TunnelLink {
		edge.ChildNode = TunnelEndNode(localID, peer.Interface, peer.PublicKey)
		edge.Confidence = "ambiguous"
		edge.Ambiguities = []string{"the far end of this tunnel is unresolved: " + reason}
		sortEvidence(extra)
		edge.Evidence = tunnelEvidence(append([]EdgeEvidence{peerEvidence}, extra...))
		link.Edge, link.Reason = edge, reason
		return link
	}

	endpoint := netip.Addr{}
	if peer.Endpoint.IsValid() {
		endpoint = peer.Endpoint.Addr().WithZone("")
	}

	// The key binding first: it alone names a router.
	if local.KeysRead {
		for _, iface := range slices.Sorted(maps.Keys(local.OwnKeys)) {
			if local.OwnKeys[iface] == peer.PublicKey {
				return unresolved(fmt.Sprintf("the peer's public key is %s's own key on %s", local.Name, iface), nil)
			}
		}
	}
	for _, iface := range slices.Sorted(maps.Keys(local.VetoKeys)) {
		if local.VetoKeys[iface] == peer.PublicKey {
			return unresolved(fmt.Sprintf("the peer's public key was %s's own key on %s at its last own-key read, "+
				"which is not current, so the peer is not named", local.Name, iface), nil)
		}
	}
	var holders []keyHolder
	for i := range input.Devices {
		far := &input.Devices[i]
		if far.DeviceID == localID || !far.KeysRead {
			continue
		}
		for _, iface := range slices.Sorted(maps.Keys(far.OwnKeys)) {
			if far.OwnKeys[iface] == peer.PublicKey {
				holders = append(holders, keyHolder{device: far, iface: iface})
			}
		}
	}
	var stale []string
	for i := range input.Devices {
		far := &input.Devices[i]
		if far.DeviceID == localID {
			continue
		}
		for _, iface := range slices.Sorted(maps.Keys(far.VetoKeys)) {
			if far.VetoKeys[iface] == peer.PublicKey {
				stale = append(stale, far.Name+" "+iface)
			}
		}
	}
	if len(stale) > 0 {
		return unresolved("the peer's public key was the own key of "+strings.Join(stale, ", ")+" at its last read, which is not current, "+
			"so the peer is not named (and no other router is named by the same key)", nil)
	}
	if len(holders) > 1 {
		named := make([]string, 0, len(holders))
		for _, h := range holders {
			named = append(named, h.device.Name+" "+h.iface)
		}
		return unresolved("the peer's public key is the own key of more than one router interface ("+strings.Join(named, ", ")+"), so it names no one router", nil)
	}
	if len(holders) == 1 {
		edge.ChildNode, edge.Confidence = holders[0].device.Node, "inferred"
		edge.Evidence = tunnelEvidence(append([]EdgeEvidence{peerEvidence}, keyBoundEvidence(local, peer, endpoint, holders[0])...))
		link.Edge, link.Resolved = edge, true
		return link
	}

	// No key match. Vetoes first, then clues that point at a router, which
	// can only say why the peer is not named.
	if endpoint.IsValid() && (endpoint.IsLinkLocalUnicast() || endpoint.IsLinkLocalMulticast()) {
		// A link-local address names a host only on the link it was seen
		// on; with its zone gone it could match a router on another link.
		return unresolved(fmt.Sprintf("the endpoint %s is a link-local address, which names no device beyond the link it was seen on", endpoint), nil)
	}
	if endpoint.IsValid() && deviceHasAddress(local, endpoint) {
		return unresolved("the endpoint is one of "+local.Name+"'s own addresses", nil)
	}
	var owners []*TunnelDevice
	if endpoint.IsValid() {
		for i := range input.Devices {
			if far := &input.Devices[i]; far.DeviceID != localID && deviceHasAddress(far, endpoint) {
				owners = append(owners, far)
			}
		}
	}
	if len(owners) > 1 {
		return unresolved(fmt.Sprintf("the endpoint %s is an address of more than one router (%s)", endpoint, deviceNames(owners)), nil)
	}
	if len(owners) == 1 && owners[0].Read && len(owners[0].Interfaces) == 0 {
		return unresolved(fmt.Sprintf("the endpoint %s is %s's address, but it has no WireGuard interface, so the peer is probably a host behind it",
			endpoint, owners[0].Name), nil)
	}

	// Host-length allowed IPs against the WireGuard interface addresses of
	// routers whose read is current. A router whose read is not current has
	// unknown interfaces: one holding the address at all is a veto.
	candidates := map[int64]*tunnelCandidate{}
	var conflicts []*TunnelDevice
	for i := range input.Devices {
		far := &input.Devices[i]
		if far.DeviceID == localID {
			continue
		}
		for _, prefix := range peer.AllowedIPs {
			if !hostPrefix(prefix) {
				continue
			}
			for _, address := range far.Addresses {
				if address.Prefix.Addr() != prefix.Addr() {
					continue
				}
				if !far.Read {
					if !slices.Contains(conflicts, far) {
						conflicts = append(conflicts, far)
					}
					continue
				}
				if !slices.Contains(far.Interfaces, address.Device) {
					continue
				}
				c := candidates[far.DeviceID]
				if c == nil {
					c = &tunnelCandidate{device: far}
					candidates[far.DeviceID] = c
					c.evidence = append(c.evidence, allowedIPEvidence(local, far, prefix, address.Device))
				}
			}
		}
	}
	if len(conflicts) > 0 {
		return unresolved(fmt.Sprintf("an allowed IP of this peer is also an address of %s, whose WireGuard read is not current",
			deviceNames(conflicts)), nil)
	}
	if len(candidates) > 1 {
		var named []*TunnelDevice
		for _, c := range candidates {
			named = append(named, c.device)
		}
		return unresolved("the allowed IPs point at more than one router ("+deviceNames(named)+")", nil)
	}
	var pointed *TunnelDevice
	var evidence []EdgeEvidence
	var clue string
	if len(owners) == 1 {
		pointed, clue = owners[0], fmt.Sprintf("the endpoint %s is %s's address", endpoint, owners[0].Name)
		evidence = append(evidence, endpointEvidence(local, owners[0], endpoint))
	}
	for _, c := range candidates {
		if pointed != nil && pointed != c.device {
			return unresolved(fmt.Sprintf("the endpoint %s is %s's address, but the allowed IP is %s's WireGuard address",
				endpoint, pointed.Name, c.device.Name), append(evidence, c.evidence...))
		}
		if pointed == nil {
			clue = fmt.Sprintf("an allowed IP of the peer is %s's WireGuard address", c.device.Name)
		}
		pointed = c.device
		evidence = append(evidence, c.evidence...)
	}
	if pointed != nil {
		if pointed.KeysRead {
			return unresolved(fmt.Sprintf("%s, but the peer's public key matches none of the WireGuard keys read from %s at its last read (it may be a host behind it, or an old configuration)",
				clue, pointed.Name), evidence)
		}
		return unresolved(fmt.Sprintf("%s, but %s's own public keys were not read, so the peer's key cannot be bound to it",
			clue, pointed.Name), evidence)
	}

	if endpoint.IsValid() {
		if subnet, ok := localSubnet(local, endpoint); ok {
			var seen []TunnelClient
			for _, n := range local.Neighbors {
				if n.Address == endpoint && n.Device == subnet.Device &&
					!slices.ContainsFunc(seen, func(s TunnelClient) bool { return s.Node == n.Node }) {
					seen = append(seen, n)
				}
			}
			switch {
			case len(seen) > 1:
				return unresolved(fmt.Sprintf("%s's neighbour table has more than one host at the endpoint %s", local.Name, endpoint), nil)
			case len(seen) == 0:
				return unresolved(fmt.Sprintf("the endpoint %s is in %s's subnet %s, but no recent, confirmed entry of %s's neighbour table on %s gives it a MAC address",
					endpoint, local.Name, subnet.Prefix.Masked(), local.Name, subnet.Device), nil)
			case !tunnelFresh(peer.LatestHandshake, local):
				return unresolved(fmt.Sprintf("the endpoint %s is in %s's subnet, but the peer has no handshake within %d minutes of the read (or the router's clock could not be compared), so the endpoint may be an old one",
					endpoint, local.Name, TunnelHandshakeWindow/60), nil)
			}
			client := seen[0]
			checked, unread := 0, 0
			for i := range input.Devices {
				if far := &input.Devices[i]; far.DeviceID != localID {
					if far.KeysRead {
						checked++
					} else {
						unread++
					}
				}
			}
			// The entry names the host that held the endpoint address, and no
			// read binds a key to a host, so the far end stays unresolved: the
			// observation is kept as evidence, never as the peer's identity.
			return unresolved(fmt.Sprintf("the endpoint %s is held by %s in %s's neighbour table, but no read binds the peer's public key to a host, so the far end is not named",
				endpoint, client.Name, local.Name), []EdgeEvidence{{
				Kind: EvidenceTunnelClient, Source: SourceNeighbors(client.Family), DeviceID: localID,
				Detail: map[string]any{
					"endpoint": endpoint.String(), "subnet": subnet.Prefix.Masked().String(), "subnet_interface": subnet.Interface,
					"neighbor_node": client.Node, "neighbor_device": client.Device, "neighbor_state": client.State,
					"routers_keys_read": checked, "routers_keys_unread": unread,
					"summary": fmt.Sprintf("The peer's endpoint %s is in %s's own subnet %s (%s), the peer completed a handshake within %d minutes of the read, and %s's neighbour table, read recently, has exactly one confirmed entry there: %s (%s) on %s. "+
						"The peer's key is not the own key of any of the %d other routers whose keys were read (%d not read). The entry names the LAN host seen at the endpoint address; the owner of the peer key is unknown.",
						endpoint, local.Name, subnet.Prefix.Masked(), subnet.Interface, TunnelHandshakeWindow/60, local.Name, client.Name, client.State, client.Device, checked, unread),
				},
			}})
		}
	}
	switch {
	case peer.EndpointUnreadable:
		return unresolved("the router could not print the peer's endpoint, and no allowed IP of it is a known tunnel address", nil)
	case !endpoint.IsValid():
		return unresolved("the router's latest read gives this peer no endpoint, and no allowed IP of it is a known tunnel address", nil)
	}
	return unresolved("no match in the available router and LAN records for this peer's endpoint or tunnel address", nil)
}

func deviceNames(devices []*TunnelDevice) string {
	names := make([]string, 0, len(devices))
	for _, d := range devices {
		if !slices.Contains(names, d.Name) {
			names = append(names, d.Name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// tunnelFresh says a handshake time (the router's clock) is within the
// window of d's read, judged on d's clock; false when the clocks could not
// be compared.
func tunnelFresh(handshake int64, d *TunnelDevice) bool {
	if d.ClockOffset == nil || handshake <= 0 {
		return false
	}
	at := d.ReadAt + *d.ClockOffset
	return at-handshake <= TunnelHandshakeWindow && handshake-at <= TunnelHandshakeWindow
}

// hostPrefix is a one-address IPv4 or IPv6 prefix. An IPv4-mapped IPv6
// prefix is an IPv6 route in wg and never names an IPv4 interface address.
func hostPrefix(prefix netip.Prefix) bool {
	return prefix.IsValid() && prefix.Bits() == prefix.Addr().BitLen() && !prefix.Addr().Is4In6()
}

// keyBoundEvidence is the evidence of a peer bound by key to h: the key
// itself, then the endpoint, a host-length allowed IP at h's interface
// address, and h listing local's key back, each only when it holds.
func keyBoundEvidence(local *TunnelDevice, peer TunnelPeer, endpoint netip.Addr, h keyHolder) []EdgeEvidence {
	far := h.device
	evidence := []EdgeEvidence{{
		Kind: EvidenceTunnelKey, Source: SourceWireGuard, DeviceID: far.DeviceID,
		Detail: map[string]any{
			"public_key": peer.PublicKey, "matched_device_id": far.DeviceID, "matched_interface": h.iface,
			"summary": fmt.Sprintf("%s's own-key read gives its WireGuard interface %s the public key %s, and %s lists that key as a peer on %s.",
				far.Name, h.iface, peer.PublicKey, local.Name, peer.Interface),
		},
	}}
	if endpoint.IsValid() && deviceHasAddress(far, endpoint) {
		evidence = append(evidence, endpointEvidence(local, far, endpoint))
	}
	for _, prefix := range peer.AllowedIPs {
		if hostPrefix(prefix) && slices.ContainsFunc(far.Addresses, func(a TunnelAddress) bool {
			return a.Device == h.iface && a.Prefix.Addr() == prefix.Addr()
		}) {
			evidence = append(evidence, allowedIPEvidence(local, far, prefix, h.iface))
			break
		}
	}
	if own, ok := local.OwnKeys[peer.Interface]; ok && local.KeysRead && far.Read {
		for _, q := range far.Peers {
			if q.Interface == h.iface && q.PublicKey == own {
				evidence = append(evidence, EdgeEvidence{
					Kind: EvidenceTunnelReverse, Source: SourceWireGuard, DeviceID: far.DeviceID,
					Detail: map[string]any{"device_id": far.DeviceID, "interface": q.Interface, "public_key": q.PublicKey,
						"summary": fmt.Sprintf("%s lists %s's own %s key as a peer on %s: each configuration names the other.",
							far.Name, local.Name, peer.Interface, q.Interface)},
				})
				break
			}
		}
	}
	sortEvidence(evidence)
	return evidence
}

func endpointEvidence(local, far *TunnelDevice, endpoint netip.Addr) EdgeEvidence {
	where, _ := deviceAddressName(far, endpoint)
	return EdgeEvidence{
		Kind: EvidenceTunnelEndpoint, Source: SourceWireGuard, DeviceID: local.DeviceID,
		Detail: map[string]any{
			"endpoint": endpoint.String(), "matched_device_id": far.DeviceID, "matched": where,
			"summary": fmt.Sprintf("%s's WireGuard read gives the peer the endpoint %s, which is %s's %s.", local.Name, endpoint, far.Name, where),
		},
	}
}

func allowedIPEvidence(local, far *TunnelDevice, prefix netip.Prefix, iface string) EdgeEvidence {
	return EdgeEvidence{
		Kind: EvidenceTunnelAllowedIP, Source: SourceWireGuard, DeviceID: local.DeviceID,
		Detail: map[string]any{
			"allowed_ip": prefix.String(), "matched_device_id": far.DeviceID, "matched_interface": iface,
			"summary": fmt.Sprintf("%s's WireGuard read gives the peer the allowed IP %s, and netifd on %s reports that address on its WireGuard interface %s.",
				local.Name, prefix, far.Name, iface),
		},
	}
}

func tunnelPeerDetail(peer TunnelPeer) map[string]any {
	allowed := make([]string, 0, len(peer.AllowedIPs))
	for _, prefix := range peer.AllowedIPs {
		allowed = append(allowed, prefix.String())
	}
	endpoint := ""
	switch {
	case peer.Endpoint.IsValid():
		endpoint = peer.Endpoint.String()
	case peer.EndpointUnreadable:
		endpoint = "unreadable"
	}
	return map[string]any{
		"interface": peer.Interface, "public_key": peer.PublicKey, "endpoint": endpoint,
		"allowed_ips": allowed, "latest_handshake": peer.LatestHandshake,
	}
}

func tunnelEvidence(evidence []EdgeEvidence) []model.TopologyEvidence {
	out := make([]model.TopologyEvidence, 0, len(evidence))
	for _, e := range evidence {
		id := e.DeviceID
		out = append(out, model.TopologyEvidence{Kind: e.Kind, Source: e.Source, DeviceID: &id, Detail: e.Detail})
	}
	return out
}

func deviceHasAddress(d *TunnelDevice, addr netip.Addr) bool {
	_, ok := deviceAddressName(d, addr)
	return ok
}

// deviceAddressName says which of the router's addresses addr is.
func deviceAddressName(d *TunnelDevice, addr netip.Addr) (string, bool) {
	for _, address := range d.Addresses {
		if address.Prefix.Addr() == addr {
			return "address on " + address.Interface, true
		}
	}
	if d.Host.IsValid() && d.Host.WithZone("") == addr {
		return "controller address", true
	}
	return "", false
}

// localSubnet is the router's own non-upstream subnet holding addr, when
// exactly one does: with overlapping subnets the interface is not known.
func localSubnet(d *TunnelDevice, addr netip.Addr) (TunnelAddress, bool) {
	var found []TunnelAddress
	for _, address := range d.Addresses {
		if !address.Upstream && address.Prefix.Bits() < address.Prefix.Addr().BitLen() && address.Prefix.Contains(addr) &&
			!slices.Contains(d.Interfaces, address.Device) &&
			!slices.ContainsFunc(found, func(f TunnelAddress) bool { return f.Device == address.Device }) {
			found = append(found, address)
		}
	}
	if len(found) != 1 {
		return TunnelAddress{}, false
	}
	return found[0], true
}
