package api

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// clientOfflineUnknown ends every reason a client_offline rule is unknown.
const clientOfflineUnknown = ", so the controller can't tell whether the client is online: no new alert opens, and an open one stays open"

// clientNames is the stored name of each client MAC given, keyed by MAC. A
// client without a name, or a failed read, leaves the MAC to name it: the
// evidence never depends on the name.
func (s *Server) clientNames(ctx context.Context, macs []string) map[string]string {
	names := make(map[string]string, len(macs))
	if len(macs) == 0 {
		return names
	}
	clients, err := s.Store.ClientsByMACs(ctx, macs)
	if err != nil {
		return names
	}
	for _, c := range clients {
		if name := strings.TrimSpace(c.Name); name != "" {
			names[strings.ToLower(c.MAC)] = name
		}
	}
	return names
}

// followedMACs is every client MAC a client_offline rule in rules follows.
func followedMACs(rules []alerts.RuleRecord) []string {
	var macs []string
	for _, rule := range rules {
		if rule.Condition == alerts.ClientOffline && !slices.Contains(macs, rule.TargetIdentity) {
			macs = append(macs, rule.TargetIdentity)
		}
	}
	return macs
}

// witnessMemory is, per followed client MAC, each device source that has
// seen it: the device's own MAC (a deleted device's ID can be reused), the
// source, the device's name then, and the newest proof. The daemon forgets a
// device's proofs when it is deleted, and hands them over first
// (RememberRemovedWitness); an unadopted device is not read. Remembering the
// witness keeps either from turning "cannot tell" into "gone". Memory only:
// after a restart no proof exists at all, which is unknown anyway.
type witnessMemory struct {
	mu       sync.Mutex
	byClient map[string]map[witnessKey]witness
	// followed is the client MACs of the latest evaluation's rules: only
	// they are remembered.
	followed map[string]bool
}

type witnessKey struct{ device, source string }

type witness struct {
	name string
	seen int64
}

// keep forgets every client no rule follows any more, and makes macs the
// clients a removed device's proofs are kept for.
func (m *witnessMemory) keep(macs []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.followed = make(map[string]bool, len(macs))
	for _, mac := range macs {
		m.followed[mac] = true
	}
	for mac := range m.byClient {
		if !m.followed[mac] {
			delete(m.byClient, mac)
		}
	}
}

// note records one proof under the lock.
func (m *witnessMemory) note(mac string, key witnessKey, w witness) {
	if m.byClient == nil {
		m.byClient = map[string]map[witnessKey]witness{}
	}
	known := m.byClient[mac]
	if known == nil {
		known = map[witnessKey]witness{}
		m.byClient[mac] = known
	}
	if w.seen >= known[key].seen {
		known[key] = w
	}
}

// remember records the sightings of mac and returns its remembered
// witnesses, dropping any older than the client inventory keeps a client.
func (m *witnessMemory) remember(mac string, sightings []clientSighting, now time.Time) map[witnessKey]witness {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range sightings {
		m.note(mac, witnessKey{strings.ToLower(k.device.MAC), k.Source}, witness{witnessName(k.device), k.Seen})
	}
	known := m.byClient[mac]
	cutoff := now.Add(-telemetry.DefaultClientTTL).Unix()
	out := make(map[witnessKey]witness, len(known))
	for key, w := range known {
		if w.seen < cutoff {
			delete(known, key)
			continue
		}
		out[key] = w
	}
	if len(known) == 0 {
		delete(m.byClient, mac)
	}
	return out
}

// follow adds a client a rule save just committed, so a device deleted
// before the next evaluation hands over what it saw of that client too.
func (m *witnessMemory) follow(mac string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.followed == nil {
		m.followed = map[string]bool{}
	}
	m.followed[mac] = true
}

// RememberRemovedWitness keeps what a device being deleted proved about each
// followed client (seenBy: per presence source, client MAC to newest proof),
// so a sighting it made since the last evaluation still makes the client
// unknown rather than leaving an older witness to call it gone. The daemon
// calls it before it forgets the device's proofs, and before the deletion
// commits (it reads no database: the daemon holds the one connection then).
func (s *Server) RememberRemovedWitness(device *store.Device, seenBy map[string]collector.ClientPresence) {
	m := &s.clientWitnesses
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(device.MAC)
	for source, clients := range seenBy {
		for mac, seen := range clients {
			if m.followed[mac] {
				m.note(mac, witnessKey{key, source}, witness{witnessName(device), seen})
			}
		}
	}
}

// witnessName is a device's name in a client_offline reason, bounded so two
// of them and the sentence stay within the 512 bytes a reason is stored in,
// whatever name adoption stored.
func witnessName(d *store.Device) string {
	return truncate(deviceDisplayName(d), 120)
}

type clientSighting struct {
	device *store.Device
	collector.ClientSighting
}

// clientOfflineEvidence decides a client_offline rule from the presence
// proofs the Clients screen's Online column is made of (liveClientPresence),
// read per source from memory: no router is asked.
//
// The client is present (value 0) when a device source that can be read now
// holds a current proof inside clientActiveWindow. Otherwise it is offline
// (value 1) only when every device source that saw it within
// clientActiveWindow of its newest proof, the access point it was associated
// to above all, is still managed and can be read: not paused, polled, online,
// its last read of that source a success, recent enough for the source's
// cadence, and after it last saw the client. A witness that cannot be read,
// one that was removed, a time ahead of the controller's clock, or no proof
// at all since the controller started leaves the rule unknown, which neither
// opens nor resolves an incident. The rule's hold keeps a short absence from
// alerting, and HoldFrom restarts it after a sighting or a failed read.
func (s *Server) clientOfflineEvidence(mac, name string, devices []*store.Device, now time.Time) alerts.Evidence {
	// The stored client name is unbounded (host hints set it); an incident
	// keeps at most 1,024 bytes of name, so it is bounded like a witness's.
	e := alerts.Evidence{DeviceName: truncate(name, 120), MaxGap: 120}
	if e.DeviceName == "" {
		e.DeviceName = mac
	}
	if s.Fleet == nil {
		e.Reason = "Presence evidence is unavailable" + clientOfflineUnknown
		return e
	}
	at := now.Unix()
	var sightings []clientSighting
	for _, d := range devices {
		if !d.Adopted() {
			continue
		}
		known, _ := s.Fleet.ClientSightings(d.ID, mac)
		for _, k := range known {
			if max(k.Seen, k.Current, k.Answered, k.Failed, k.Recovered) > at || d.LastSeen != nil && *d.LastSeen > at {
				e.Reason = witnessName(d) + " holds a time later than the controller's clock; check the clock" + clientOfflineUnknown
				return e
			}
			sightings = append(sightings, clientSighting{d, k})
		}
	}
	remembered := s.clientWitnesses.remember(mac, sightings, now)
	cutoff := now.Add(-clientActiveWindow).Unix()
	for _, k := range sightings {
		if k.Current >= cutoff && s.unreadableWitness(k.device, k.ClientSighting, now, true) == "" {
			e.Known, e.ObservedAt = true, at
			e.Reason = witnessName(k.device) + " currently sees this client"
			return e
		}
	}
	var newest int64
	for _, w := range remembered {
		newest = max(newest, w.seen)
	}
	holdFrom := newest
	if newest == 0 {
		e.Reason = "No managed device has seen this client since the controller started" + clientOfflineUnknown
		return e
	}
	// Every witness of the newest proof's window, in a fixed order.
	keys := make([]witnessKey, 0, len(remembered))
	for key, w := range remembered {
		if w.seen >= newest-int64(clientActiveWindow/time.Second) {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b witnessKey) int {
		return cmp.Or(cmp.Compare(remembered[b].seen, remembered[a].seen), cmp.Compare(a.device, b.device), cmp.Compare(a.source, b.source))
	})
	var witnesses []string
	for _, key := range keys {
		w := remembered[key]
		i := slices.IndexFunc(sightings, func(k clientSighting) bool {
			return strings.EqualFold(k.device.MAC, key.device) && k.Source == key.source
		})
		switch {
		case i < 0 && !slices.ContainsFunc(devices, func(d *store.Device) bool { return d.Adopted() && strings.EqualFold(d.MAC, key.device) }):
			e.Reason = w.name + ", which last saw this client, is no longer managed" + clientOfflineUnknown
			return e
		case i < 0 || sightings[i].Seen < w.seen:
			e.Reason = w.name + ", which last saw this client, was added again since and no longer holds what it saw" + clientOfflineUnknown
			return e
		}
		if reason := s.unreadableWitness(sightings[i].device, sightings[i].ClientSighting, now, false); reason != "" {
			e.Reason = reason + clientOfflineUnknown
			return e
		}
		if name := witnessName(sightings[i].device); !slices.Contains(witnesses, name) {
			witnesses = append(witnesses, name)
		}
		// A read that failed and recovered since the last evaluation is a gap
		// in what this witness proved: the hold starts again from its first
		// answer after the failure (or from the failure, if a clock step put
		// that answer earlier).
		holdFrom = max(holdFrom, sightings[i].Failed, sightings[i].Recovered)
	}
	e.Known, e.Value, e.ObservedAt, e.HoldFrom = true, 1, at, holdFrom
	verb := "sees"
	if len(witnesses) > 1 {
		verb = "see"
	}
	e.Reason = "No managed device sees this client now, and " + joinWitnesses(witnesses) +
		", which last saw it, can still be read and no longer " + verb + " it"
	return e
}

// unreadableWitness says why a device source cannot tell whether a client is
// there (present) or gone (otherwise), or returns "" when it can.
func (s *Server) unreadableWitness(d *store.Device, k collector.ClientSighting, now time.Time, present bool) string {
	name := witnessName(d)
	if d.Paused() {
		return name + ", which last saw this client, is paused"
	}
	if _, tracked := s.Fleet.Tier(d.ID); !tracked || s.Fleet.Quiesced(d.ID) {
		return name + ", which last saw this client, is not being polled right now"
	}
	switch status := s.viewDevice(d, now).Status; {
	case status == "offline" || status == "online" && d.PollState == "backoff":
		return name + ", which last saw this client, cannot be reached"
	case status != "online":
		return name + ", which last saw this client, has not answered a poll yet"
	}
	source := presenceSourceWords(k.Source)
	if k.Failed >= k.Answered && k.Failed > 0 {
		return name + " could not read its " + source + " on its last attempt"
	}
	// The association list is read on every poll; the neighbour and bridge
	// tables only every TopologyInterval.
	fresh := s.deviceOfflineAfter(d)
	if k.Source != topology.SourceAssociations {
		fresh += collector.TopologyInterval
	}
	if now.Sub(time.Unix(k.Answered, 0)) > fresh {
		return name + " has not read its " + source + " recently"
	}
	if !present && k.Answered <= k.Seen {
		return name + " has not read its " + source + " since it last saw this client"
	}
	return ""
}

func presenceSourceWords(source string) string {
	switch source {
	case topology.SourceAssociations:
		return "Wi-Fi association list"
	case topology.SourceNeighbors(4):
		return "IPv4 neighbour table"
	case topology.SourceNeighbors(6):
		return "IPv6 neighbour table"
	case topology.SourceBridgeFDB:
		return "bridge forwarding table"
	}
	return source
}

// joinWitnesses is "A", "A and B", or "A, B and N other devices": the
// reason is stored within 512 bytes, and device names may be 120 each.
func joinWitnesses(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	case 3:
		return names[0] + ", " + names[1] + " and 1 other device"
	}
	return names[0] + ", " + names[1] + " and " + strconv.Itoa(len(names)-2) + " other devices"
}
