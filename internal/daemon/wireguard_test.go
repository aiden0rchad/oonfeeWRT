package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

const wgTestKey = "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA="

func wgSnapshot(dev *store.Device, at time.Time, handshakeAgo time.Duration) collector.Snapshot {
	stamp := at.Add(-handshakeAgo).Unix() * 1000
	rx, tx := int64(1000), int64(2000)
	sameClock := int64(0)
	return collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: at, WireGuard: &collector.WireGuardRead{
		State: collector.WireGuardPeers, RouterClockOffset: &sameClock,
		Interfaces: []integrations.WireGuardInterface{{Name: "wg0", Peers: []integrations.WireGuardPeer{{
			PublicKey: wgTestKey, LastHandshake: &stamp, HandshakeState: "observed", RXBytes: &rx, TXBytes: &tx}}}},
	}}
}

func wgEvents(t *testing.T, d *Daemon) []string {
	t.Helper()
	rows, err := d.Store.SQL().Query(`SELECT event FROM events WHERE event LIKE 'wireguard.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// The report says "not read" until a poll carries the reads, then the read
// with each peer judged; a failed poll makes it unavailable rather than
// showing the last peers as current. Handshake events are written only while
// the device has an enabled stale-handshake rule and the peer a threshold,
// and only for a change seen between two judged reads: never on the first,
// never because of an unavailable read in between, and a rule turned off
// forgets every state.
func TestWireGuardReportAndHandshakeEventsFollowTheRule(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	dev := seedAP(t, d, "02:00:00:00:33:01", "wg-router", "192.0.2.33", capability.Present)
	report := func() string {
		t.Helper()
		res, err := d.WireGuardPeersReport(ctx, dev.ID)
		if err != nil {
			t.Fatal(err)
		}
		return res.State
	}
	if got := report(); got != "not_read" {
		t.Fatalf("before any read: %s", got)
	}
	// A first attempt that fails is unavailable, not "not read yet".
	d.recordWireGuard(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: time.Now().Add(-5 * time.Minute), Err: errors.New("timeout")})
	if got := report(); got != "unavailable" {
		t.Fatalf("after a failed first poll: %s", got)
	}
	now := time.Now()
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-4*time.Minute), time.Hour))
	res, err := d.WireGuardPeersReport(ctx, dev.ID)
	if err != nil || res.State != "peers" || res.RuleActive || res.Interfaces[0].Peers[0].Judgement != "off" {
		t.Fatalf("first read: %+v %v", res, err)
	}

	owner, err := d.Store.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	fifteen := 15
	if _, _, err := d.Store.SetWireGuardPeerSetting(ctx, store.AccountActor{AdminID: owner.ID, Username: owner.Username},
		dev.ID, dev.MAC, store.WireGuardPeerKey{Interface: "wg0", PublicKey: wgTestKey}, 0, &fifteen); err != nil {
		t.Fatal(err)
	}
	// Stale, then fresh, with no rule: nothing is written.
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-3*time.Minute), time.Hour))
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-170*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 0 {
		t.Fatalf("events without a rule: %v", got)
	}
	state, err := d.Store.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rule := alerts.RuleRecord{Rule: alerts.Rule{Config: alerts.Config{Name: "wg", DeviceID: dev.ID, Condition: alerts.WireGuardStale,
		HoldSeconds: 300, CooldownSeconds: 3600, Enabled: true, Urgency: alerts.UrgencyWarning}, Category: alerts.CategoryDevice, ID: 1, State: "unknown"},
		TargetIdentity: dev.MAC}
	state.Rules, state.NextRuleID = append(state.Rules, rule), 1
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	// Fresh (the baseline, silent), unavailable (changes nothing), stale
	// (one event), fresh (one event).
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-160*time.Second), time.Minute))
	unavailable := wgSnapshot(dev, now.Add(-150*time.Second), 0)
	unavailable.WireGuard = &collector.WireGuardRead{State: collector.WireGuardUnavailable, Reason: collector.WireGuardAccessReason, Cause: collector.CausePermission}
	d.recordWireGuard(ctx, unavailable)
	if got := wgEvents(t, d); len(got) != 0 {
		t.Fatalf("events from a baseline or an unavailable read: %v", got)
	}
	if res, _ := d.WireGuardPeersReport(ctx, dev.ID); res.State != "unavailable" || res.Reason[0] != 'T' || len(res.Interfaces) != 0 || !res.RuleActive {
		t.Fatalf("unavailable read: %+v", res)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-140*time.Second), time.Hour))
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-130*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 2 || got[0] != wireGuardStaleEvent || got[1] != wireGuardResumedEvent {
		t.Fatalf("events = %v", got)
	}
	// A threshold change judges the same handshake against a new limit: the
	// peer's state re-seeds silently, it is not a handshake event.
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-125*time.Second), 10*time.Minute)) // within 15 min
	five := 5
	if _, _, err := d.Store.SetWireGuardPeerSetting(ctx, store.AccountActor{AdminID: owner.ID, Username: owner.Username},
		dev.ID, dev.MAC, store.WireGuardPeerKey{Interface: "wg0", PublicKey: wgTestKey}, 1, &five); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-124*time.Second), 10*time.Minute)) // past 5 min, same handshake
	if got := wgEvents(t, d); len(got) != 2 {
		t.Fatalf("a threshold edit wrote a handshake event: %v", got)
	}
	// The rule off forgets the state: turning it on again starts silently.
	state.Rules[0].Enabled = false
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-120*time.Second), time.Hour))
	state.Rules[0].Enabled = true
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-110*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 2 {
		t.Fatalf("events after the rule was off: %v", got)
	}
	// Disabled and enabled again through the alert manager between two
	// reads, with no read while it was off: the old baseline is not reused.
	if _, err := d.routes(); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-100*time.Second), time.Minute)) // baseline: fresh
	for _, on := range []bool{false, true} {
		if _, err := d.api.Alerts.SetRuleEnabled(ctx, 1, on); err != nil {
			t.Fatal(err)
		}
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-90*time.Second), time.Hour))
	if got := wgEvents(t, d); len(got) != 2 {
		t.Fatalf("a re-enabled rule reused its old baseline: %v", got)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-80*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 3 || got[2] != wireGuardResumedEvent {
		t.Fatalf("after a re-enable the next change is an event again: %v", got)
	}
	// The judgement and its events are written under the alert manager's
	// lock: while a rule change holds it, a read's events wait.
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = d.api.Alerts.WithRules(ctx, func([]alerts.RuleRecord) error { close(held); <-release; return nil })
	}()
	<-held
	done := make(chan struct{})
	go func() { d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-75*time.Second), time.Hour)); close(done) }()
	select {
	case <-done:
		t.Fatal("a read was judged while a rule change held the alert manager")
	case <-time.After(100 * time.Millisecond):
	}
	if got := wgEvents(t, d); len(got) != 3 {
		t.Fatalf("an event was written while a rule change held the alert manager: %v", got)
	}
	close(release)
	<-done
	if got := wgEvents(t, d); len(got) != 4 || got[3] != wireGuardStaleEvent {
		t.Fatalf("events once the lock was released: %v", got)
	}
	// A rule saved for another device's MAC (a removed device whose ID was
	// reused) opts nothing in: no rule is active and no event is written.
	state, err = d.Store.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Rules[0].TargetIdentity = "02:00:00:00:99:99"
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-70*time.Second), time.Minute))
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-65*time.Second), time.Hour))
	if res, _ := d.WireGuardPeersReport(ctx, dev.ID); res.RuleActive {
		t.Fatal("a rule saved for another device's MAC is reported active")
	}
	if got := wgEvents(t, d); len(got) != 4 {
		t.Fatalf("a rule saved for another device wrote events: %v", got)
	}

	failed := collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: now.Add(-time.Minute), Err: errors.New("unreachable")}
	d.recordWireGuard(ctx, failed)
	if got := report(); got != "unavailable" {
		t.Fatalf("after a failed poll: %s", got)
	}
	// A poll the controller could not make is not blamed on the router.
	notMade := collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: now.Add(-50 * time.Second), Err: collector.NotAsked(errors.New("no session"))}
	d.recordWireGuard(ctx, notMade)
	if res, err := d.WireGuardPeersReport(ctx, dev.ID); err != nil || res.State != "unavailable" || !strings.Contains(res.Reason, "controller could not make") {
		t.Fatalf("after a poll not made: %+v, %v", res, err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-30*time.Second), time.Minute))
	if got := report(); got != "peers" {
		t.Fatalf("after a good read: %s", got)
	}
	// An answered batch with a required answer refused is not "did not answer".
	d.wireGuard.mu.Lock()
	d.wireGuard.byID[dev.ID].pollFailedAt, d.wireGuard.byID[dev.ID].failure = now.Add(-20*time.Second), collector.PollAnswered
	d.wireGuard.mu.Unlock()
	if res, _ := d.WireGuardPeersReport(ctx, dev.ID); res.State != "unavailable" || strings.Contains(res.Reason, "did not answer") || !strings.Contains(res.Reason, "answered the last poll") {
		t.Fatalf("after an answered but unusable poll: %+v", res)
	}
	// A read from another router under this ID (removed, ID reused before
	// the old read was forgotten) is never shown as this device's peers.
	other := wgSnapshot(dev, now.Add(-10*time.Second), time.Minute)
	other.MAC = "02:00:00:00:99:99"
	d.recordWireGuard(ctx, other)
	if got := report(); got != "not_read" {
		t.Fatalf("another router's read shown under this ID: %s", got)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-5*time.Second), time.Minute))
	if got := report(); got != "peers" {
		t.Fatalf("this router's read after the other's: %s", got)
	}
	d.wireGuard.forget(dev.ID)
	if got := report(); got != "not_read" {
		t.Fatalf("after an access refresh: %s", got)
	}
}

// The tunnel map's input is the held reads only: two routers whose reads
// list each other's own keys resolve, addresses follow the newest netifd
// read whether or not it carried WireGuard and expire on their own (they
// then stop being evidence), a router whose last poll failed offers its
// addresses but no peers or keys, one on the Phase 34 ACL says why no peer
// can be bound to it, and one on the Phase 33 ACL says why its peers are
// not drawn. Reading it calls no router (the daemon runs no collector).
func TestWireGuardTunnelsReportFromHeldReads(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	if d.collectorRef() != nil {
		t.Fatal("test daemon unexpectedly runs a collector")
	}
	a := seedAP(t, d, "02:00:00:00:34:01", "office", "192.0.2.41", capability.Present)
	b := seedAP(t, d, "02:00:00:00:34:02", "branch", "192.0.2.42", capability.Present)
	keyA, keyB := wgTestKey, "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc="
	snap := func(dev *store.Device, wan, wg, ownKey, peerKey, peerEndpoint, peerWG string) collector.Snapshot {
		s := wgSnapshot(dev, time.Now().Add(-time.Minute), time.Minute)
		s.WireGuard.Interfaces[0].Peers[0].PublicKey = peerKey
		s.Networks = []collector.Network{{Name: "wan", CIDR: wan, Upstream: true, Device: "eth1"}, {Name: "wg0", CIDR: wg, Device: "wg0"}}
		s.NetworksAt = s.At
		s.WireGuard.Routes = collector.WireGuardRoutes{Peers: map[collector.WireGuardPeerID]collector.WireGuardRoute{
			{Interface: "wg0", PublicKey: peerKey}: {Endpoint: netip.MustParseAddrPort(peerEndpoint),
				AllowedIPs: []netip.Prefix{netip.MustParsePrefix(peerWG)}},
		}}
		s.WireGuard.Keys = collector.WireGuardOwnKeys{ByInterface: map[string]string{"wg0": ownKey}}
		return s
	}
	links := func() []topology.TunnelLink {
		t.Helper()
		held, err := d.WireGuardTunnelsReport(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return topology.InferTunnels(topology.TunnelInput{At: time.Now().Unix(), Devices: held.Devices})
	}
	from := func(id int64) topology.TunnelLink {
		t.Helper()
		for _, link := range links() {
			if *link.Edge.ParentDeviceID == id {
				return link
			}
		}
		t.Fatalf("no tunnel from %d", id)
		return topology.TunnelLink{}
	}
	hasEndpoint := func(link topology.TunnelLink) bool {
		for _, e := range link.Edge.Evidence {
			if e.Kind == topology.EvidenceTunnelEndpoint {
				return true
			}
		}
		return false
	}
	aSnap := snap(a, "198.51.100.10/24", "10.66.0.1/24", keyA, keyB, "198.51.100.20:51820", "10.66.0.2/32")
	d.recordWireGuard(ctx, aSnap)
	bSnap := snap(b, "198.51.100.20/24", "10.66.0.2/24", keyB, keyA, "198.51.100.10:51820", "10.66.0.1/32")
	d.recordWireGuard(ctx, bSnap)
	held, err := d.WireGuardTunnelsReport(ctx)
	if err != nil || len(held.Devices) != 2 || !held.Devices[1].KeysRead || held.Devices[1].DeviceID != a.ID || held.Devices[1].OwnKeys["wg0"] != keyA {
		t.Fatalf("report = %+v, %v", held, err)
	}
	if !from(a.ID).Resolved || !from(b.ID).Resolved || !hasEndpoint(from(b.ID)) {
		t.Fatalf("links = %+v, want both directions resolved with the endpoint as evidence", links())
	}
	// The handshake reaches the map in the router's unix seconds, as the
	// peers view gives it (ParseWireGuard holds milliseconds).
	if hs := held.Devices[0].Peers[0].LatestHandshake; hs < time.Now().Add(-time.Hour).Unix() || hs > time.Now().Unix() {
		t.Errorf("latest handshake = %d, want unix seconds near now", hs)
	}

	// A is renumbered and a later poll without a WireGuard read sees it:
	// the map uses the new WAN address at once, so B's endpoint at the old
	// one is no longer evidence (the key still binds).
	renumbered := collector.Snapshot{DeviceID: a.ID, MAC: a.MAC, At: time.Now(),
		Networks:   []collector.Network{{Name: "wan", CIDR: "198.51.100.99/24", Upstream: true, Device: "eth1"}, {Name: "wg0", CIDR: "10.66.0.1/24", Device: "wg0"}},
		NetworksAt: time.Now()}
	d.recordWireGuard(ctx, renumbered)
	if l := from(b.ID); !l.Resolved || hasEndpoint(l) {
		t.Errorf("B's peer after A's renumbering = %+v, want resolved by key without the old endpoint", l)
	}
	d.recordWireGuard(ctx, aSnap)
	if hasEndpoint(from(b.ID)) {
		t.Errorf("an older netifd read carried with a WireGuard read replaced a newer one: %+v", links())
	}

	// A's netifd refresh has failed for longer than the address window:
	// its addresses expire and stop being evidence.
	d.wireGuard.forget(a.ID)
	old := aSnap
	old.NetworksAt = time.Now().Add(-collector.TunnelAddressesStaleAfter - time.Minute)
	d.recordWireGuard(ctx, old)
	if hasEndpoint(from(b.ID)) {
		t.Errorf("B's endpoint matched A's expired addresses: %+v", links())
	}
	d.wireGuard.forget(a.ID)
	aSnap.At, aSnap.NetworksAt = time.Now(), time.Now()
	d.recordWireGuard(ctx, aSnap)
	if !hasEndpoint(from(b.ID)) {
		t.Fatalf("after a fresh read of A: %+v", links())
	}

	// B's next poll fails: its read is no longer current, so it draws no
	// tunnel and names no one, and its recent keys still veto a match by the
	// same key; A's peer becomes an unresolved leaf.
	d.recordWireGuard(ctx, collector.Snapshot{DeviceID: b.ID, MAC: b.MAC, At: time.Now(), Err: errors.New("timeout")})
	if l := links(); len(l) != 1 || l[0].Resolved || !strings.Contains(l[0].Reason, "at its last read, which is not current") {
		t.Fatalf("after B's failed poll: %+v", l)
	}

	// B on the Phase 34 ACL: peers and routes current, own keys refused.
	bSnap.At = time.Now()
	bSnap.WireGuard.Keys = collector.WireGuardOwnKeys{Reason: collector.WireGuardKeysAccessReason, Cause: collector.CausePermission}
	d.recordWireGuard(ctx, bSnap)
	held, _ = d.WireGuardTunnelsReport(ctx)
	for i, state := range held.States {
		if state.DeviceID == b.ID && (!strings.Contains(state.KeysReason, "refreshing controller access") || !held.Devices[i].Read || held.Devices[i].KeysRead) {
			t.Errorf("B on the Phase 34 ACL = %+v / %+v", state, held.Devices[i])
		}
	}
	// B's keys from its last successful own-key read, within the address
	// window, still veto: a refused key read never makes a shared key unique.
	if l := from(a.ID); l.Resolved || !strings.Contains(l.Reason, "at its last read, which is not current") {
		t.Errorf("A's peer of B without B's keys = %+v", l)
	}
	if l := from(b.ID); !l.Resolved {
		t.Errorf("B's peer of A (A's keys read) = %+v, want resolved", l)
	}

	// B on the Phase 33 ACL: peers current, routes and keys refused.
	bSnap.WireGuard.Routes = collector.WireGuardRoutes{Reason: collector.WireGuardRoutesAccessReason, Cause: collector.CausePermission}
	d.recordWireGuard(ctx, bSnap)
	held, _ = d.WireGuardTunnelsReport(ctx)
	for i, state := range held.States {
		if state.DeviceID == b.ID && (state.State != "peers" || !strings.Contains(state.RoutesReason, "refreshing controller access") || held.Devices[i].Read) {
			t.Errorf("B on the Phase 33 ACL = %+v / %+v", state, held.Devices[i])
		}
	}

	// C holds B's key too. C's next WireGuard read fails as a whole and an
	// access refresh drops C's held state: C's last own keys still veto, so
	// A's peer with that key, which two routers hold, names neither.
	bSnap = snap(b, "198.51.100.20/24", "10.66.0.2/24", keyB, keyA, "198.51.100.10:51820", "10.66.0.1/32")
	bSnap.At = time.Now()
	d.recordWireGuard(ctx, bSnap)
	if !from(a.ID).Resolved {
		t.Fatalf("A's peer of B before C = %+v", from(a.ID))
	}
	c := seedAP(t, d, "02:00:00:00:34:03", "annex", "192.0.2.43", capability.Present)
	cSnap := snap(c, "198.51.100.30/24", "10.67.0.1/24", keyB, keyA, "198.51.100.10:51820", "10.67.0.2/32")
	cSnap.At = time.Now()
	d.recordWireGuard(ctx, cSnap)
	failed := cSnap
	failed.WireGuard = &collector.WireGuardRead{State: collector.WireGuardUnavailable, Reason: "the router gave no answer"}
	d.recordWireGuard(ctx, failed)
	d.wireGuard.forget(c.ID)
	if l := from(a.ID); l.Resolved {
		t.Errorf("A's peer whose key B and C hold, after C's failed read and refresh = %+v", l)
	}
}

// A client far end comes only from the router's recently confirmed
// neighbour entries: static (PERMANENT) and possibly old (STALE) entries,
// and the host list, never reach the map; a neighbour read that fails drops
// the table rather than keeping the old one; and the table expires.
func TestWireGuardTunnelNeighborsAreRecentObservations(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	gw := seedAP(t, d, "02:00:00:00:34:11", "gateway", "192.0.2.51", capability.Present)
	s := wgSnapshot(gw, time.Now(), time.Minute)
	s.Networks = []collector.Network{{Name: "lan", CIDR: "192.168.1.1/24", Device: "br-lan"}}
	s.NetworksAt = s.At
	s.Hosts = []collector.Host{{MAC: "aa:bb:cc:00:00:44", Name: "NAS", IPv4: []string{"192.168.1.50"}},
		{MAC: "aa:bb:cc:00:00:55", Name: "Printer", IPv4: []string{"192.168.1.60"}}}
	observed := func(state model.TopologySourceState) []model.TopologySourceObservation {
		return []model.TopologySourceObservation{{Source: topology.SourceNeighbors(4), State: state}}
	}
	// The table as the collector holds it: parsed from `ip neigh show` by the real parser (states lower-case).
	parsed, err := topology.ParseNeighbors(4, []byte("192.168.1.50 dev br-lan lladdr aa:bb:cc:00:00:44 ref 1 used 0/0/0 probes 1 REACHABLE\n"+
		"192.168.1.80 dev br-lan lladdr aa:bb:cc:00:00:77 ref 1 used 0/0/0 probes 1 DELAY\n"+
		"192.168.1.60 dev br-lan lladdr aa:bb:cc:00:00:55 PERMANENT\n"+
		"192.168.1.70 dev br-lan lladdr aa:bb:cc:00:00:66 ref 0 used 4000/4000/4000 probes 0 STALE\n"))
	if err != nil {
		t.Fatal(err)
	}
	s.Topology = collector.TopologySnapshot{Cycle: true, Sources: observed(model.TopologySourceObserved),
		Neighbors: map[int][]topology.Neighbor{4: parsed}}
	neighbors := func() []topology.TunnelClient {
		t.Helper()
		held, err := d.WireGuardTunnelsReport(ctx)
		if err != nil || len(held.Devices) != 1 {
			t.Fatalf("report = %+v, %v", held, err)
		}
		return held.Devices[0].Neighbors
	}
	d.recordWireGuard(ctx, s)
	if got := neighbors(); len(got) != 1 || got[0].Name != "NAS" || got[0].Device != "br-lan" || got[0].Address != netip.MustParseAddr("192.168.1.50") {
		t.Errorf("neighbors = %+v, want only the reachable NAS", got)
	}

	// The next topology cycle's neighbour read is refused.
	failed := s
	failed.At = time.Now()
	failed.Topology = collector.TopologySnapshot{Cycle: true, Sources: observed(model.TopologySourceError)}
	d.recordWireGuard(ctx, failed)
	if got := neighbors(); len(got) != 0 {
		t.Errorf("neighbors after a failed read = %+v, want none", got)
	}

	// The whole poll fails, then a poll without the topology step answers: the old table is not used again.
	d.recordWireGuard(ctx, s)
	d.recordWireGuard(ctx, collector.Snapshot{DeviceID: gw.ID, MAC: gw.MAC, At: time.Now(), Err: errors.New("timeout")})
	wgOnly := s
	wgOnly.At, wgOnly.Topology = time.Now(), collector.TopologySnapshot{}
	d.recordWireGuard(ctx, wgOnly)
	if got := neighbors(); len(got) != 0 {
		t.Errorf("neighbors after a failed poll and a poll without the topology step = %+v, want none", got)
	}

	// A table older than the address window is not used.
	d.wireGuard.forget(gw.ID)
	old := s
	old.At = time.Now().Add(-collector.TunnelAddressesStaleAfter - time.Minute)
	d.recordWireGuard(ctx, old)
	fresh := s
	fresh.At, fresh.Topology = time.Now(), collector.TopologySnapshot{}
	d.recordWireGuard(ctx, fresh)
	if got := neighbors(); len(got) != 0 {
		t.Errorf("neighbors from an expired table = %+v, want none", got)
	}
}

// The live helper check makes no router call when this controller runs no
// collector (controller mode), while the device is paused, or while a change
// holds it (quiesced).
func TestWireGuardLiveCheckMakesNoCallWithoutPolling(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	d := openDaemon(t)
	if d.collectorRef() != nil {
		t.Fatal("test daemon unexpectedly runs a collector")
	}
	dev := seedAP(t, d, "02:00:00:00:33:02", "wg-live", strings.TrimPrefix(srv.URL, "http://"), capability.Present)
	res, err := d.ReadWireGuard(context.Background(), dev.ID)
	if err != nil || res.State != "unavailable" || calls.Load() != 0 {
		t.Fatalf("controller mode: %+v, %v, %d router calls", res, err, calls.Load())
	}
	// A registered collector that is never started: no poll of its own.
	fleet := collector.New(d.sink(), collector.Options{Log: quietLogger()})
	fleet.Add(d.target(dev))
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()
	release := fleet.Quiesce(dev.ID)
	res, err = d.ReadWireGuard(context.Background(), dev.ID)
	release()
	if err != nil || res.State != "unavailable" || calls.Load() != 0 {
		t.Fatalf("quiesced: %+v, %v, %d router calls", res, err, calls.Load())
	}
	at := time.Now().Unix()
	if _, err := d.Store.SetDevicePaused(context.Background(), dev.ID, &at); err != nil {
		t.Fatal(err)
	}
	res, err = d.ReadWireGuard(context.Background(), dev.ID)
	if err != nil || res.State != "unavailable" || calls.Load() != 0 {
		t.Fatalf("paused: %+v, %v, %d router calls", res, err, calls.Load())
	}
}

// A pause that commits while a live check's router call is in flight waits
// for that call to finish, and no call starts after it commits.
func TestWireGuardLiveCheckAndPauseAreOrdered(t *testing.T) {
	var calls atomic.Int32
	entered, unblock := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		select {
		case entered <- struct{}{}:
			<-unblock
		default:
		}
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	var once sync.Once
	free := func() { once.Do(func() { close(unblock) }) }
	defer free() // before srv.Close, which waits for the held handler
	d := openDaemon(t)
	dev := seedAP(t, d, "02:00:00:00:33:03", "wg-live-pause", strings.TrimPrefix(srv.URL, "http://"), capability.Present)
	fleet := collector.New(d.sink(), collector.Options{Log: quietLogger()})
	fleet.Add(d.target(dev))
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = d.ReadWireGuard(context.Background(), dev.ID)
	}()
	<-entered // the live check's router call is in flight
	paused := make(chan struct{})
	go func() {
		defer close(paused)
		// What the pause endpoint does around its commit.
		release := d.livePause.holdForPause(dev.ID)
		at := time.Now().Unix()
		_, err := d.Store.SetDevicePaused(context.Background(), dev.ID, &at)
		release()
		if err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-paused:
		t.Fatal("the pause committed while a live router call was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	free()
	<-done
	<-paused
	before := calls.Load()
	if res, err := d.ReadWireGuard(context.Background(), dev.ID); err != nil || res.State != "unavailable" || calls.Load() != before {
		t.Fatalf("after the pause: %+v, %v, %d new router calls", res, err, calls.Load()-before)
	}
}

// The tunnel report reads the roster with the WireGuard store held, so a read published meanwhile waits for the copy;
// and a router whose row is gone but whose own keys are still held (its purge follows the commit) fails the report
// rather than leave the other holder of its key named alone.
func TestWireGuardTunnelsReportSeesEveryKeyHolder(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	a := seedAP(t, d, "02:00:00:00:41:01", "office", "192.0.2.51", capability.Present)
	c := seedAP(t, d, "02:00:00:00:41:03", "cabin", "192.0.2.53", capability.Present)
	withKey := func(dev *store.Device) collector.Snapshot {
		s := wgSnapshot(dev, time.Now(), time.Minute)
		s.WireGuard.Keys = collector.WireGuardOwnKeys{ByInterface: map[string]string{"wg0": "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc="}}
		return s
	}
	d.recordWireGuard(ctx, withKey(a))

	// A publication that starts while the roster is read lands only after the copy.
	published := make(chan struct{})
	fleet, err := d.wireGuard.fleetWith(func() error {
		go func() { d.wireGuard.put(withKey(c)); close(published) }()
		select {
		case <-published:
			t.Error("a read was published while the roster was read")
		case <-time.After(20 * time.Millisecond):
		}
		return nil
	})
	<-published
	if err != nil || len(fleet.byID) != 1 {
		t.Fatalf("copy = %+v, %v; want only the read published before it", fleet.byID, err)
	}

	// C's row is deleted and its held keys not yet purged: the report does not resolve without them.
	if _, err := d.Store.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=?`, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.WireGuardTunnelsReport(ctx); err == nil || !strings.Contains(err.Error(), "removed router") {
		t.Fatalf("report with C's keys held and C gone = %v, want an error", err)
	}
	d.wireGuard.remove(c.ID)
	if held, err := d.WireGuardTunnelsReport(ctx); err != nil || len(held.Devices) != 1 {
		t.Fatalf("report after the purge = %+v, %v", held, err)
	}
}

// Only keys that could veto a match make the report wait: an empty key map or keys read before the veto window at the
// report's own time cannot hide another holder, so they never blank the map.
func TestOrphanedWireGuardCountsOnlyLiveKeys(t *testing.T) {
	now := time.Unix(900_000, 0)
	key := map[string]string{"wg0": "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc="}
	old := now.Add(-collector.TunnelAddressesStaleAfter - time.Second)
	read := func(keys map[string]string) *collector.WireGuardRead {
		return &collector.WireGuardRead{Keys: collector.WireGuardOwnKeys{ByInterface: keys}}
	}
	for name, tc := range map[string]struct {
		fleet wireGuardFleet
		want  int
	}{
		"live read":   {wireGuardFleet{byID: map[int64]heldWireGuard{7: {read: read(key), at: now, mac: "02:00:00:00:41:07"}}}, 1},
		"live saved":  {wireGuardFleet{keys: map[int64]heldKeys{7: {mac: "02:00:00:00:41:07", keys: key, at: now}}}, 1},
		"empty read":  {wireGuardFleet{byID: map[int64]heldWireGuard{7: {read: read(map[string]string{}), at: now, mac: "02:00:00:00:41:07"}}}, 0},
		"empty saved": {wireGuardFleet{keys: map[int64]heldKeys{7: {mac: "02:00:00:00:41:07", keys: map[string]string{}, at: now}}}, 0},
		"old read":    {wireGuardFleet{byID: map[int64]heldWireGuard{7: {read: read(key), at: old, mac: "02:00:00:00:41:07"}}}, 0},
		"old saved":   {wireGuardFleet{keys: map[int64]heldKeys{7: {mac: "02:00:00:00:41:07", keys: key, at: old}}}, 0},
	} {
		if got := orphanedWireGuard(tc.fleet, nil, now); got != tc.want {
			t.Errorf("%s: %d orphans, want %d", name, got, tc.want)
		}
	}
}
