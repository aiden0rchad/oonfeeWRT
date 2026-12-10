package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// WireGuard peers (Phase 33), read-only. The polls carry the wg reads
// every collector.WireGuardInterval (collector/wireguard.go); this keeps the
// last read of each device in RAM, reports it judged against the owner's
// per-peer thresholds, and writes a handshake event when a thresholded
// peer's latest handshake crosses its threshold, but only while the device
// has an enabled WireGuard stale-handshake rule. With no rule no peer is
// judged and nothing is written.

// Handshake events: the roadmap's connect and disconnect events, named for
// what is seen. A handshake older than the threshold is not proof the
// tunnel is down, nor is a new one proof it carries traffic.
const (
	wireGuardStaleEvent   = "wireguard.peer.handshake_stale"
	wireGuardResumedEvent = "wireguard.peer.handshake_resumed"
)

type heldWireGuard struct {
	read         *collector.WireGuardRead
	at           time.Time // the poll that carried read
	mac          string    // the router that answered it: an ID can be reused
	pollFailedAt time.Time // the last poll that failed as a whole
	// failure is how that poll failed: the controller never put the question
	// (collector.PollNotMade), the router did not return the batch
	// (PollUnanswered), or it did but a required answer was refused or
	// unreadable (PollAnswered).
	failure collector.PollOutcome
	// stale is, per thresholded peer (series key), whether its handshake
	// was past the threshold at the last read judged with a rule on, and
	// against which threshold revision. A peer gets its first entry, and a
	// changed threshold its new one, silently, so starting, a new threshold
	// or a new rule never writes an event about a state nobody saw change.
	stale map[string]staleMark
}

type wireGuardStore struct {
	mu   sync.Mutex
	byID map[int64]*heldWireGuard
	// seen is what the tunnel map matches endpoints and allowed IPs
	// against, per router, kept from every successful poll whether or not
	// it carried a WireGuard read, and aged when the map is built.
	seen map[int64]*heldAddresses
	// ruleGen counts saved changes to a device's WireGuard rules. A read
	// judged under one generation writes no event once it has moved: a rule
	// disabled and re-enabled, edited or deleted between two reads starts
	// from what the next read shows, never from the old baseline.
	ruleGen map[int64]uint64
	// keys is, per router, its last successful own-key read, kept apart
	// from byID: a later poll whose WireGuard read failed, or whose key read
	// was refused, malformed or skipped, replaces what byID holds, and must
	// not make a key one router shared with another look like that other
	// router's alone. forget leaves it, so an ACL refresh or reprobe does
	// not clear it either; it is used only as a veto, within the address
	// window, and only for the router whose MAC read it.
	keys map[int64]heldKeys
}

type heldKeys struct {
	mac  string
	keys map[string]string
	at   time.Time
}

// wireGuardFleet is every router's held read, addresses and saved own keys,
// copied under one lock, so a tunnel report resolves keys from one moment:
// two holders of a key, each rotating away between two separate reads,
// can never leave one of them looking like the sole holder.
type wireGuardFleet struct {
	byID map[int64]heldWireGuard
	seen map[int64]heldAddresses
	keys map[int64]heldKeys
}

// fleet copies everything held. put replaces reads and key maps whole, so
// sharing those is safe; the address maps are written in place, so they are
// cloned.
func (m *wireGuardStore) fleet() wireGuardFleet {
	out, _ := m.fleetWith(func() error { return nil })
	return out
}

// fleetWith copies everything held after read returns, with the store held
// throughout, so no read is published or forgotten while read runs: what
// read sees (the roster) and the copy are one moment.
func (m *wireGuardStore) fleetWith(read func() error) (wireGuardFleet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := read(); err != nil {
		return wireGuardFleet{}, err
	}
	out := wireGuardFleet{byID: make(map[int64]heldWireGuard, len(m.byID)), seen: make(map[int64]heldAddresses, len(m.seen)),
		keys: maps.Clone(m.keys)}
	for id, h := range m.byID {
		out.byID[id] = *h
	}
	for id, a := range m.seen {
		c := *a
		c.neighbors, c.neighborsAt, c.names = maps.Clone(a.neighbors), maps.Clone(a.neighborsAt), maps.Clone(a.names)
		out.seen[id] = c
	}
	return out, nil
}

// heldAddresses is a router's interface addresses (netifd) and neighbour
// table (ip neigh), each with when it was last read completely.
type heldAddresses struct {
	mac        string
	networks   []collector.Network
	networksAt time.Time
	// neighbors by family; a family whose last read failed is dropped, so
	// an old table never stands in for a refused one.
	neighbors   map[int][]topology.Neighbor
	neighborsAt map[int]time.Time
	// names are host names by MAC from host hints and leases: they name a
	// neighbour-table match, never make one.
	names map[string]string
}

// ruleChanged moves the device's rule generation and drops its baseline.
func (m *wireGuardStore) ruleChanged(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ruleGen == nil {
		m.ruleGen = map[int64]uint64{}
	}
	m.ruleGen[id]++
	if h := m.byID[id]; h != nil {
		h.stale = nil
	}
}

func (m *wireGuardStore) generation(id int64) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ruleGen[id]
}

// put keeps a poll's WireGuard read. A failed poll only marks the held read
// as no longer current. A poll of a different router under the same ID (a
// removed device's ID reused) drops what was held for the old one first.
func (m *wireGuardStore) put(s collector.Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[s.DeviceID]
	if !s.OK() && errors.Is(s.Err, context.Canceled) {
		return
	}
	if !s.OK() || s.WireGuard != nil {
		if h == nil || !strings.EqualFold(h.mac, s.MAC) {
			if m.byID == nil {
				m.byID = map[int64]*heldWireGuard{}
			}
			h = &heldWireGuard{mac: s.MAC}
			m.byID[s.DeviceID] = h
		}
	}
	if !s.OK() {
		// With no read yet this still counts: a first attempt that fails is
		// "unavailable", not "not read yet".
		h.pollFailedAt, h.failure = s.At, s.Outcome()
		// A failed poll leaves the neighbour table unconfirmed: a later
		// poll without the topology step must not reuse it.
		if a := m.seen[s.DeviceID]; a != nil {
			clear(a.neighbors)
			clear(a.neighborsAt)
		}
		return
	}
	if s.WireGuard != nil {
		h.read, h.at = s.WireGuard, s.At
		// Only an explicit own-key answer replaces the saved keys (an empty
		// map is a valid answer); an unavailable read carries none.
		if k := s.WireGuard.Keys; k.Reason == "" && k.ByInterface != nil {
			if m.keys == nil {
				m.keys = map[int64]heldKeys{}
			}
			m.keys[s.DeviceID] = heldKeys{mac: s.MAC, keys: k.ByInterface, at: s.At}
		}
	}
	m.putAddresses(s)
}

// putAddresses keeps a successful poll's addresses, neighbour table and
// host names; m.mu is held.
func (m *wireGuardStore) putAddresses(s collector.Snapshot) {
	a := m.seen[s.DeviceID]
	if a == nil || !strings.EqualFold(a.mac, s.MAC) {
		if m.seen == nil {
			m.seen = map[int64]*heldAddresses{}
		}
		a = &heldAddresses{mac: s.MAC, neighbors: map[int][]topology.Neighbor{}, neighborsAt: map[int]time.Time{}, names: map[string]string{}}
		m.seen[s.DeviceID] = a
	}
	if s.NetworksAt.After(a.networksAt) {
		a.networks, a.networksAt = s.Networks, s.NetworksAt
	}
	if s.Topology.Cycle {
		for _, family := range []int{4, 6} {
			if neighborsRead(s.Topology.Sources, topology.SourceNeighbors(family)) {
				a.neighbors[family], a.neighborsAt[family] = s.Topology.Neighbors[family], s.At
			} else {
				delete(a.neighbors, family)
				delete(a.neighborsAt, family)
			}
		}
	}
	for _, host := range s.Hosts {
		if host.Name != "" {
			a.names[strings.ToLower(host.MAC)] = host.Name
		}
	}
}

func neighborsRead(sources []model.TopologySourceObservation, source string) bool {
	for _, o := range sources {
		if o.Source == source {
			return o.State == model.TopologySourceObserved || o.State == model.TopologySourceEmpty
		}
	}
	return false
}

func (m *wireGuardStore) get(id int64) (heldWireGuard, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[id]
	if h == nil {
		return heldWireGuard{}, false
	}
	return *h, true
}

func (m *wireGuardStore) forget(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, id)
	delete(m.seen, id)
}

// remove drops everything held for a device that is no longer adopted, its
// saved own keys included.
func (m *wireGuardStore) remove(id int64) {
	m.forget(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.keys, id)
}

// transitions records each judged peer's stale state and returns the peers
// whose state changed since the last judged read. ruleOn false forgets every
// state, so a rule created later starts from what it first sees; so does a
// rule change since gen was taken, before the rules were read.
func (m *wireGuardStore) transitions(id int64, at time.Time, views []api.WireGuardInterfaceView, ruleOn bool, gen uint64) []wireGuardChange {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[id]
	if h == nil || !h.at.Equal(at) {
		return nil // a newer read, or a forgotten device, since
	}
	if !ruleOn || m.ruleGen[id] != gen {
		h.stale = nil
		return nil
	}
	next := map[string]staleMark{}
	var out []wireGuardChange
	for _, iface := range views {
		for _, p := range iface.Peers {
			var stale bool
			switch p.Judgement {
			case "past", "never":
				stale = true
			case "within":
			default:
				// Off or unknown: not judged, so no state to change from.
				continue
			}
			mark := staleMark{stale: stale, revision: p.SettingRevision}
			next[p.SeriesKey] = mark
			// A changed threshold re-seeds silently: the same handshake
			// judged against a new limit is not a handshake event.
			if was, seen := h.stale[p.SeriesKey]; seen && was.revision == mark.revision && was.stale != stale {
				out = append(out, wireGuardChange{iface: iface.Name, peer: p, stale: stale})
			}
		}
	}
	h.stale = next
	return out
}

// staleMark is a judged peer's state and the threshold revision it was
// judged against.
type staleMark struct {
	stale    bool
	revision int64
}

type wireGuardChange struct {
	iface string
	peer  api.WireGuardPeerView
	stale bool
}

// recordWireGuard keeps a poll's WireGuard read and writes the handshake
// events it shows. Runs on the sink goroutine; only a poll that carried
// the reads touches the store. Whether a rule is on, the peers' change and
// the events are decided and written under the alert manager's lock, so a
// rule disabled or deleted is either seen before this read is judged or
// takes effect after its events are written, never in between.
func (d *Daemon) recordWireGuard(ctx context.Context, s collector.Snapshot) {
	d.wireGuard.put(s)
	if !s.OK() || s.WireGuard == nil || s.WireGuard.State == collector.WireGuardUnavailable {
		// An unavailable read changes no peer's state: the next good read
		// is compared with the last good one.
		return
	}
	err := d.withAlertRules(ctx, func(rules []alerts.RuleRecord) error {
		gen := d.wireGuard.generation(s.DeviceID)
		ruleOn := wireGuardRuleOn(rules, s.DeviceID, s.MAC)
		var views []api.WireGuardInterfaceView
		if ruleOn {
			settings, err := d.Store.WireGuardPeerSettings(ctx, s.DeviceID)
			if err != nil {
				return fmt.Errorf("read WireGuard peer thresholds: %w", err)
			}
			views = api.WireGuardPeerViews(s.WireGuard, s.At.Unix(), settings)
		}
		id := s.DeviceID
		for _, c := range d.wireGuard.transitions(id, s.At, views, ruleOn, gen) {
			e := store.Event{TS: s.At.Unix(), DeviceID: &id, Category: "device", Severity: "info", Event: wireGuardResumedEvent,
				Detail: map[string]any{"interface": c.iface, "public_key": c.peer.PublicKey,
					"stale_after_min": *c.peer.StaleAfterMin, "handshake_age_s": c.peer.HandshakeAgeS,
					"summary": "The peer's latest handshake is within its threshold again. A handshake is not proof the tunnel carries traffic."}}
			if c.stale {
				e.Severity, e.Event = "warning", wireGuardStaleEvent
				e.Detail.(map[string]any)["summary"] = c.peer.JudgementReason +
					". This is not proof the tunnel is down: a peer with no traffic does not handshake."
			}
			if err := d.Store.LogEvent(ctx, e); err != nil {
				d.Log.Error("could not persist WireGuard handshake event", "device", s.MAC, "err", err)
			}
		}
		return nil
	})
	if err != nil {
		d.Log.Warn("could not judge WireGuard handshake events", "device", s.MAC, "err", err)
	}
}

// withAlertRules runs fn with the stored alert rules, under the alert
// manager's lock when there is one (there is none before the API is built,
// and then nothing can change a rule).
func (d *Daemon) withAlertRules(ctx context.Context, fn func([]alerts.RuleRecord) error) error {
	if d.api != nil && d.api.Alerts != nil {
		return d.api.Alerts.WithRules(ctx, fn)
	}
	state, err := d.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	return fn(state.Rules)
}

// wireGuardRuleOn reports an enabled wireguard_stale rule saved for this
// device: its ID and the MAC it was saved for, so a rule left by a removed
// device never opts in the device that reuses its ID.
func wireGuardRuleOn(rules []alerts.RuleRecord, deviceID int64, mac string) bool {
	for _, r := range rules {
		if r.Condition == alerts.WireGuardStale && r.DeviceID == deviceID && r.Enabled && strings.EqualFold(r.TargetIdentity, mac) {
			return true
		}
	}
	return false
}

// wireGuardRuleActive is wireGuardRuleOn for the report. It reads the
// stored rules directly, never through the alert manager, whose evaluation
// holds its lock while it asks WireGuardPeersReport for evidence.
func (d *Daemon) wireGuardRuleActive(ctx context.Context, deviceID int64, mac string) (bool, error) {
	state, err := d.Store.LoadAlertState(ctx)
	if err != nil {
		return false, err
	}
	return wireGuardRuleOn(state.Rules, deviceID, mac), nil
}

// wireGuardStaleAfter is how old a read may be and still be shown and
// judged.
const wireGuardStaleAfter = collector.WireGuardStaleAfter

// WireGuardPeersReport is GET /api/v1/devices/{id}/wireguard: the last read,
// from memory. It contacts no router.
func (d *Daemon) WireGuardPeersReport(ctx context.Context, deviceID int64) (*api.WireGuardPeersResult, error) {
	dev, err := d.Store.DeviceByID(ctx, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, api.ErrNoSuchDevice
	}
	if err != nil {
		return nil, err
	}
	out := &api.WireGuardPeersResult{
		DeviceID: dev.ID, DeviceName: dev.Name, DeviceMAC: dev.MAC, Paused: dev.Paused(),
		IntervalSeconds:   int(collector.WireGuardInterval / time.Second),
		StaleAfterSeconds: int(wireGuardStaleAfter / time.Second),
		Interfaces:        []api.WireGuardInterfaceView{},
	}
	if out.RuleActive, err = d.wireGuardRuleActive(ctx, dev.ID, dev.MAC); err != nil {
		return nil, err
	}
	h, current := d.currentWireGuard(dev)
	out.State, out.Reason, out.ReadAt = current.state, current.reason, current.readAt
	if !current.usable {
		return out, nil
	}
	out.FreshForSeconds = int((wireGuardStaleAfter - time.Since(h.at)) / time.Second)
	settings, err := d.Store.WireGuardPeerSettings(ctx, dev.ID)
	if err != nil {
		return nil, err
	}
	out.Interfaces = api.WireGuardPeerViews(h.read, *out.ReadAt, settings)
	return out, nil
}

// wireGuardCurrent is what the held read says about a device now.
type wireGuardCurrent struct {
	state, reason string
	readAt        *int64
	// usable: the read is current and not unavailable.
	usable bool
}

// currentWireGuard judges the held read of dev, the same way for the peers
// view and the tunnel map.
func (d *Daemon) currentWireGuard(dev *store.Device) (heldWireGuard, wireGuardCurrent) {
	h, held := d.wireGuard.get(dev.ID)
	return h, judgeWireGuard(dev, h, held, time.Now())
}

// judgeWireGuard judges one held read of dev (held false: none) at now.
func judgeWireGuard(dev *store.Device, h heldWireGuard, held bool, now time.Time) wireGuardCurrent {
	interval := fmt.Sprintf("%d minutes", int(collector.WireGuardInterval/time.Minute))
	// What is held was read from the router this row names, or it is not
	// this device's: an ID freed by a removal and reused before the old
	// router's read was forgotten never shows one router's peers on another.
	held = held && strings.EqualFold(h.mac, dev.MAC)
	switch {
	case !dev.Adopted():
		return wireGuardCurrent{state: "not_read", reason: "This device is not adopted, so the controller does not read it."}
	case dev.Paused():
		return wireGuardCurrent{state: "not_read", reason: "Polling of this device is paused, so WireGuard is not read."}
	case !held:
		return wireGuardCurrent{state: "not_read", reason: "The controller has not read WireGuard on this router since it started. " +
			"It reads it every " + interval + " with a poll."}
	case h.read == nil:
		// Only failed polls so far.
		return wireGuardCurrent{state: "unavailable", reason: wireGuardPollFailure(h.failure, "there is no WireGuard read yet") +
			" It tries again every " + interval + "."}
	}
	at := h.at.Unix()
	out := wireGuardCurrent{readAt: &at}
	switch {
	case h.pollFailedAt.After(h.at):
		out.state, out.reason = "unavailable", wireGuardPollFailure(h.failure, "the last WireGuard read is not current")
	case now.Sub(h.at) > wireGuardStaleAfter:
		out.state, out.reason = "unavailable", fmt.Sprintf("The last WireGuard read is more than %d minutes old.",
			int(wireGuardStaleAfter/time.Minute))
	default:
		out.state, out.reason = string(h.read.State), sentence(h.read.Reason)
		out.usable = h.read.State != collector.WireGuardUnavailable
	}
	return out
}

// WireGuardTunnelsReport is the tunnel map's input: every adopted router's
// held WireGuard read, routes and interface addresses, and whether each is
// current. It contacts no router.
func (d *Daemon) WireGuardTunnelsReport(ctx context.Context) (*api.WireGuardTunnels, error) {
	// The roster is read with the WireGuard store held (fleetWith), so no
	// read is published or forgotten between the two: a router read before
	// the copy was adopted before it, so it is in the roster. A router
	// removed from the roster whose held state is not purged yet (the purge
	// follows the commit) would still hide its keys, so the report waits for
	// that purge, briefly, and fails rather than name a key's other holder.
	var devices []*store.Device
	var fleet wireGuardFleet
	// One evaluation time for every router's freshness and key window, the
	// orphan check's too.
	now := time.Now()
	for attempt := 0; ; attempt++ {
		var err error
		fleet, err = d.wireGuard.fleetWith(func() error {
			devices, err = d.Store.Devices(ctx)
			return err
		})
		if err != nil {
			return nil, err
		}
		if orphanedWireGuard(fleet, devices, now) == 0 {
			break
		}
		if attempt == 2 {
			return nil, errors.New("a removed router's WireGuard read is still held, so the tunnels cannot be resolved yet")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	out := &api.WireGuardTunnels{}
	for _, dev := range devices {
		if !dev.Adopted() {
			continue
		}
		node := topology.DeviceNodeFor(dev.MAC)
		if node == "" {
			continue
		}
		h, held := fleet.byID[dev.ID]
		current := judgeWireGuard(dev, h, held, now)
		state := api.WireGuardTunnelState{DeviceID: dev.ID, State: current.state, Reason: current.reason, ReadAt: current.readAt}
		device := topology.TunnelDevice{DeviceID: dev.ID, Node: node, Name: dev.Name}
		if device.Name == "" {
			device.Name = dev.MAC
		}
		if host, err := netip.ParseAddr(dev.Host); err == nil {
			device.Host = host.Unmap()
		}
		// Addresses and the neighbour table are aged now, not against the
		// WireGuard read: a renumbering seen by a later poll replaces them,
		// and a refresh that keeps failing lets them expire.
		seen, haveSeen := fleet.seen[dev.ID]
		// A paused router's fresh addresses are kept: it is not read, so they can only veto a match, never make one.
		haveSeen = haveSeen && strings.EqualFold(seen.mac, dev.MAC) && dev.Adopted()
		if haveSeen && !seen.networksAt.IsZero() && now.Sub(seen.networksAt) <= collector.TunnelAddressesStaleAfter {
			for _, n := range seen.networks {
				if prefix, err := netip.ParsePrefix(n.CIDR); err == nil {
					device.Addresses = append(device.Addresses, topology.TunnelAddress{
						Interface: n.Name, Device: n.Device, Prefix: prefix, Upstream: n.Upstream})
				}
			}
		}
		if k, ok := fleet.keys[dev.ID]; ok && strings.EqualFold(k.mac, dev.MAC) &&
			now.Sub(k.at) <= collector.TunnelAddressesStaleAfter && !(current.usable && h.read.Keys.Reason == "") {
			// Paused, failed, stale, refreshed, or read now without its own
			// keys, but read with them recently: those keys still veto a
			// match by the same key, so losing one of two holders names no one.
			device.VetoKeys = maps.Clone(k.keys)
		}
		if current.usable {
			// The own keys stand on their own: a router on the Phase 34 ACL
			// still draws its peers, but no router can be bound to its keys.
			if h.read.Keys.Reason != "" {
				state.KeysReason = sentence(h.read.Keys.Reason)
			} else {
				device.KeysRead, device.OwnKeys = true, maps.Clone(h.read.Keys.ByInterface)
			}
			if h.read.Routes.Reason != "" {
				state.RoutesReason = sentence(h.read.Routes.Reason)
			} else {
				device.Read, device.ReadAt, device.ClockOffset = true, h.at.Unix(), h.read.RouterClockOffset
				if haveSeen {
					device.Neighbors = tunnelNeighbors(seen, now)
				}
				for _, iface := range h.read.Interfaces {
					device.Interfaces = append(device.Interfaces, iface.Name)
					for _, peer := range iface.Peers {
						route := h.read.Routes.Peers[collector.WireGuardPeerID{Interface: iface.Name, PublicKey: peer.PublicKey}]
						tp := topology.TunnelPeer{Interface: iface.Name, PublicKey: peer.PublicKey,
							Endpoint: route.Endpoint, EndpointUnreadable: route.EndpointUnreadable, AllowedIPs: route.AllowedIPs}
						if peer.LastHandshake != nil {
							tp.LatestHandshake = *peer.LastHandshake / 1000 // ParseWireGuard gives milliseconds
						}
						device.Peers = append(device.Peers, tp)
					}
				}
			}
		}
		out.Devices = append(out.Devices, device)
		out.States = append(out.States, state)
	}
	return out, nil
}

// orphanedWireGuard counts held own keys (in a held read, or saved), at
// least one and read within the veto window at now, whose router is not
// adopted in devices under the MAC it was read from: keys the report could
// not see, which could leave another holder named alone. An empty key map
// or one past the window vetoes nothing, so it cannot hide a holder either.
func orphanedWireGuard(fleet wireGuardFleet, devices []*store.Device, now time.Time) int {
	adopted := make(map[int64]string, len(devices))
	for _, dev := range devices {
		if dev.Adopted() {
			adopted[dev.ID] = dev.MAC
		}
	}
	held := func(id int64, mac string) bool {
		want, ok := adopted[id]
		return ok && strings.EqualFold(want, mac)
	}
	live := func(at time.Time) bool { return now.Sub(at) <= collector.TunnelAddressesStaleAfter }
	n := 0
	for id, h := range fleet.byID {
		if h.read != nil && len(h.read.Keys.ByInterface) > 0 && live(h.at) && !held(id, h.mac) {
			n++
		}
	}
	for id, k := range fleet.keys {
		if len(k.keys) > 0 && live(k.at) && !held(id, k.mac) {
			n++
		}
	}
	return n
}

// tunnelNeighbors is a router's recently confirmed neighbour entries: from a
// complete read no older than the address window, REACHABLE only (the
// kernel confirmed the address within its reachable time). DELAY and PROBE
// are confirmations still pending; STALE may be hours old; PERMANENT and
// NOARP entries are configuration (static ARP, /etc/ethers), not an observation.
func tunnelNeighbors(seen heldAddresses, now time.Time) []topology.TunnelClient {
	var out []topology.TunnelClient
	for _, family := range []int{4, 6} {
		at, ok := seen.neighborsAt[family]
		if !ok || now.Sub(at) > collector.TunnelAddressesStaleAfter {
			continue
		}
		for _, n := range seen.neighbors[family] {
			// topology.ParseNeighbors keeps the state lower-case; the evidence shows it as ip prints it.
			state := strings.ToUpper(n.State)
			if state != "REACHABLE" {
				continue
			}
			node := topology.ClientNodeFor(n.MAC)
			addr, err := netip.ParseAddr(n.Address)
			if node == "" || err != nil {
				continue
			}
			name := seen.names[strings.ToLower(n.MAC)]
			if name == "" {
				name = strings.TrimPrefix(node, "client:")
			}
			out = append(out, topology.TunnelClient{Node: node, Name: name, Address: addr.WithZone("").Unmap(),
				Device: n.Interface, Family: family, State: state})
		}
	}
	return out
}

// sentence capitalises a collector reason and ends it with a full stop.
func sentence(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	if r[len(r)-1] != '.' {
		r = append(r, '.')
	}
	return string(r)
}

// wireGuardPollFailure says why the last poll gave no WireGuard read, then
// what follows from it.
func wireGuardPollFailure(how collector.PollOutcome, so string) string {
	switch how {
	case collector.PollNotMade:
		return "The controller could not make its last poll of this router, so " + so + "."
	case collector.PollAnswered:
		return "The router answered the last poll, but an answer the poll needs was refused or could not be read, so " + so + "."
	}
	return "The router did not answer the last poll, so " + so + "."
}
