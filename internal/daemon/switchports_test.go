package daemon

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

func linkOf(ports []api.SwitchPort) map[string]string {
	out := map[string]string{}
	for _, p := range ports {
		out[p.Name] = p.Link
	}
	return out
}

// A report is built from a snapshot while polls keep writing: under -race this fails if the snapshot shares a map
// the poller writes in place (runningAt is read for a switched-off port and written for every port with carrier).
func TestPortSnapshotIsIsolatedFromLaterPolls(t *testing.T) {
	var m portsStore
	t0 := time.Unix(400_000, 0)
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Answered: true},
		NetDevs:     []collector.PortNetDev{{Name: "lan1", DevType: "dsa", AdminUp: ptr(false), Carrier: ptr(false)}},
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i <= 200; i++ {
			name := "lan" + strconv.Itoa(i%7+1)
			m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Duration(i) * time.Second), NetDevsFresh: true,
				Interfaces: map[string]collector.Interface{name: {Carrier: true, CarrierKnown: true}}})
		}
	}()
	for i := 0; i < 200; i++ {
		h, _ := m.get(1)
		dsaPorts(h, t0.Add(time.Minute))
	}
	<-done
}

// Admin-down is "disabled" whatever the carrier says; netifd's newer status
// freshens the carrier of the ports it carries; a failed later read makes
// ports netifd does not carry unknown rather than keeping their old state.
func TestDSAPortLinkComesFromTheNewestReadAndNeverOutlivesAFailure(t *testing.T) {
	now := time.Unix(100_000, 0)
	read := now.Add(-4 * time.Minute)
	var m portsStore
	m.put(collector.Snapshot{DeviceID: 1, At: read, SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Answered: true},
		NetDevs: []collector.PortNetDev{
			{Name: "lan1", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(false)},
			{Name: "lan2", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true)},
			{Name: "lan3", DevType: "dsa", AdminUp: ptr(false), Carrier: ptr(false)},
			{Name: "lan4", DevType: "dsa", AdminUp: ptr(true)},
			{Name: "eth0", DevType: "ethernet", AdminUp: ptr(true), Carrier: ptr(true)},
		},
	}})
	h, _ := m.get(1)
	ports, _ := dsaPorts(h, now)
	if got := linkOf(ports); len(got) != 4 || got["lan1"] != "down" || got["lan2"] != "up" ||
		got["lan3"] != "disabled" || got["lan4"] != "unknown" {
		t.Fatalf("links = %v", got)
	}
	// A later poll: network.device status carries lan1 (now up) in the same batch as a refused port read. The
	// inventory failed, so netifd does not stand in for it: every port is unknown until LuCI answers again.
	later := now.Add(-time.Minute)
	m.put(collector.Snapshot{DeviceID: 1, At: later, NetDevsFresh: true,
		Interfaces: map[string]collector.Interface{"lan1": {Up: true, Carrier: true, CarrierKnown: true}},
		SwitchPorts: &collector.SwitchPortsRead{
			NetDevsPart: collector.PortsPart{Asked: true, Cause: collector.CausePermission, Err: "denied"},
		}})
	h, _ = m.get(1)
	ports, _ = dsaPorts(h, now)
	got := linkOf(ports)
	if got["lan1"] != "unknown" || got["lan2"] != "unknown" || got["lan3"] != "unknown" {
		t.Fatalf("after failure links = %v", got)
	}
	// Nor does a later status-only poll.
	m.put(collector.Snapshot{DeviceID: 1, At: later.Add(30 * time.Second), NetDevsFresh: true,
		Interfaces: map[string]collector.Interface{"lan1": {Up: true, Carrier: true, CarrierKnown: true}}})
	h, _ = m.get(1)
	if again, _ := dsaPorts(h, now); linkOf(again)["lan1"] != "unknown" {
		t.Fatalf("status-only poll after a failed inventory: %v", linkOf(again))
	}
	for _, p := range ports {
		if p.Name == "lan2" && !strings.Contains(p.LinkReason, "access denied") {
			t.Fatalf("lan2 reason = %q", p.LinkReason)
		}
	}
	// Long after: nothing is shown as known.
	ports, _ = dsaPorts(h, later.Add(portsStaleAfter+time.Minute))
	for _, p := range ports {
		if p.Link != "unknown" || p.RxBytes != nil {
			t.Fatalf("stale port = %+v", p)
		}
	}
}

// The cable check (Phase 41) moves a cable only between ports whose configured VLANs are known to match. They come
// from netifd's status of the bridge (bridge.c bridge_dump_info): a bridge with filtering off and no VLANs makes
// every port alike; with bridge-vlans each port has its entries and its PVID ("*", or its one untagged VLAN). Two
// untagged VLANs with no PVID mark, an 802.1q device on the port itself, a port netifd does not list, 802.1X on the
// port, a missing table or a stale status leave it unknown. The FDB coverage is per bridge, and IFF_UP is explicit.
func TestPortVLANsComeFromTheCurrentNetifdStatusOfTheBridge(t *testing.T) {
	now := time.Unix(100_000, 0)
	up, down := true, false
	netdevs := []collector.PortNetDev{
		{Name: "lan1", DevType: "dsa", Master: "br-lan", AdminUp: &up, Carrier: &up},
		{Name: "lan2", DevType: "dsa", Master: "br-lan", AdminUp: &up, Carrier: &down},
		{Name: "lan3", DevType: "dsa", Master: "br-lan", Carrier: &down},
		{Name: "lan4", DevType: "dsa", Master: "br-lan", AdminUp: &up, Carrier: &down},
		{Name: "lan5", DevType: "dsa", Master: "br-lan", AdminUp: &up, Carrier: &down},
		{Name: "lan6", DevType: "dsa", Master: "br-lan", AdminUp: &up, Carrier: &down},
		{Name: "lan5.30", DevType: "vlan", Parent: "lan5"}, {Name: "br-lan", DevType: "bridge"},
		{Name: "iot", DevType: "vlan", Parent: "lan6"},
	}
	members := []string{"lan1", "lan2", "lan3", "lan4", "lan5"}
	poll := func(at time.Time, br *collector.NetifdBridge, auth bool) heldPorts {
		var m portsStore
		ifaces := map[string]collector.Interface{"br-lan": {Bridge: br}}
		for _, name := range []string{"lan1", "lan2", "lan3", "lan4", "lan5", "lan6"} {
			ifaces[name] = collector.Interface{Up: true, Auth: auth && name == "lan4"}
		}
		m.put(collector.Snapshot{DeviceID: 1, At: at, NetDevsFresh: true,
			Interfaces:  ifaces,
			SwitchPorts: &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Answered: true}, NetDevs: netdevs},
			Topology: collector.TopologySnapshot{Cycle: true, Bridges: []topology.BridgeObservation{
				{Bridge: "br-lan", FDBRead: true, Entries: []topology.FDBEntry{{Port: 1, MAC: "02:00:00:00:00:01"}, {Port: 7, Local: true}},
					STP: &topology.STPState{Bridge: "br-lan", Ports: []topology.STPPort{{Name: "lan1", Port: 1}}}},
				{Bridge: "br-guest", FDBRead: true, Entries: []topology.FDBEntry{{Port: 2, MAC: "02:00:00:00:00:02"}},
					STP: &topology.STPState{Bridge: "br-guest"}},
				{Bridge: "br-iot", STP: &topology.STPState{Bridge: "br-iot"}},
			}}})
		h, _ := m.get(1)
		return h
	}
	vlans := heldPortVLANs

	h := poll(now, &collector.NetifdBridge{Members: members, AttributesKnown: true}, false)
	got := vlans(h, now)
	if v := got["lan1"]; !v.Known || !v.Unfiltered || !api.SameVLANs(v, got["lan2"]) {
		t.Fatalf("unfiltered lan1 = %+v, lan2 = %+v", v, got["lan2"])
	}
	for name, why := range map[string]string{"lan5": "802.1q device", "lan6": "802.1q device"} {
		if v := got[name]; v.Known || !strings.Contains(v.Reason, why) {
			t.Errorf("%s = %+v", name, v)
		}
	}
	// A dotted name alone does not place a VLAN device: without a reported
	// parent it may sit on any port.
	if got := vlanDeviceParents([]collector.PortNetDev{{Name: "lan1.10", DevType: "vlan"}}); !got[""] || got["lan1"] {
		t.Errorf("parentless VLAN device = %v", got)
	}
	if got := vlans(poll(now, &collector.NetifdBridge{Members: members, AttributesKnown: true}, true), now); got["lan4"].Known {
		t.Errorf("802.1X port = %+v", got["lan4"])
	}
	if got := vlans(h, now.Add(portsStaleAfter+time.Second)); got["lan1"].Known {
		t.Errorf("stale status = %+v", got["lan1"])
	}
	if got := vlans(poll(now, &collector.NetifdBridge{Members: members}, false), now); got["lan1"].Known {
		t.Errorf("no bridge-attributes = %+v", got["lan1"])
	}
	if got := vlans(poll(now, &collector.NetifdBridge{Members: members, AttributesKnown: true, VLANFiltering: true}, false), now); got["lan1"].Known {
		t.Errorf("filtering with no VLANs = %+v", got["lan1"])
	}

	// A held entry dropped (ACL refresh, reprobe) and read again never gives a gen an earlier holding had.
	var store portsStore
	put := func() uint64 {
		store.put(collector.Snapshot{DeviceID: 1, At: now, NetDevsFresh: true,
			SwitchPorts: &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Answered: true}, NetDevs: netdevs}})
		held, _ := store.get(1)
		return held.gen
	}
	first := put()
	store.forget(1)
	if again := put(); again == first {
		t.Errorf("gen %d reused after forget", again)
	}

	// A carrier seen before a reset still counts after it, until 24 hours pass, for the same router only; a removed
	// router keeps nothing.
	var carriers portsStore
	read := func(at time.Time, mac string, carrier bool) map[string]time.Time {
		nd := []collector.PortNetDev{{Name: "lan2", DevType: "dsa", Master: "br-lan", AdminUp: &up, Carrier: &carrier}}
		carriers.put(collector.Snapshot{DeviceID: 1, MAC: mac, At: at,
			SwitchPorts: &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Answered: true}, NetDevs: nd}})
		held, _ := carriers.get(1)
		return held.carrierAt
	}
	read(now, "02:00:00:00:00:aa", true)
	carriers.forget(1)
	if got := read(now.Add(time.Minute), "02:00:00:00:00:AA", false); !got["lan2"].Equal(now) {
		t.Errorf("carrier after a reset = %v", got)
	}
	if got := read(now.Add(25*time.Hour), "02:00:00:00:00:aa", false); !got["lan2"].IsZero() {
		t.Errorf("carrier a day old = %v", got)
	}
	read(now, "02:00:00:00:00:aa", true)
	if got := read(now.Add(time.Minute), "02:00:00:00:00:bb", false); !got["lan2"].IsZero() {
		t.Errorf("another router's carrier = %v", got)
	}
	read(now, "02:00:00:00:00:bb", true)
	carriers.remove(1)
	if got := read(now.Add(time.Minute), "02:00:00:00:00:bb", false); !got["lan2"].IsZero() {
		t.Errorf("carrier after removal = %v", got)
	}
	// After a reset, a failed poll, then one carrying netifd's carrier with no port read due, then a LuCI down read:
	// the netifd positive still counts, though no port read was held when it came.
	carriers.forget(1)
	carriers.put(collector.Snapshot{DeviceID: 1, MAC: "02:00:00:00:00:bb", At: now.Add(time.Minute), Err: errors.New("timeout")})
	carriers.put(collector.Snapshot{DeviceID: 1, MAC: "02:00:00:00:00:bb", At: now.Add(2 * time.Minute), NetDevsFresh: true,
		Interfaces: map[string]collector.Interface{"lan2": {Carrier: true, CarrierKnown: true}}})
	if got := read(now.Add(3*time.Minute), "02:00:00:00:00:bb", false); !got["lan2"].Equal(now.Add(2 * time.Minute)) {
		t.Errorf("netifd carrier after a reset and a failed poll = %v", got)
	}

	// A learned address the read could not place: showstp failed, or named the port number twice. A conflicting map
	// is never coverage, even with no learned address at all.
	entry := []topology.FDBEntry{{Port: 3, MAC: "02:00:00:00:00:03"}}
	twice := &topology.STPState{Bridge: "br-lan", Ports: []topology.STPPort{{Name: "lan3", Port: 3}, {Name: "lan4", Port: 3}}}
	for name, tc := range map[string]struct {
		b        topology.BridgeObservation
		unmapped bool
	}{
		"no showstp":        {topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, Entries: entry}, true},
		"named twice":       {topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, Entries: entry, STP: twice}, true},
		"named twice empty": {topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, STP: twice}, false},
		// A learned address on a port number only one port has: placed, so not unmapped, though the bridge is not covered.
		"named twice elsewhere": {topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, STP: &topology.STPState{Bridge: "br-lan",
			Ports: append(slices.Clone(twice.Ports), topology.STPPort{Name: "lan5", Port: 5})},
			Entries: []topology.FDBEntry{{Port: 5, MAC: "02:00:00:00:00:05"}}}, false},
		"two numbers": {topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, STP: &topology.STPState{Bridge: "br-lan",
			Ports: []topology.STPPort{{Name: "lan3", Port: 3}, {Name: "lan3", Port: 4}}}}, false},
		// BusyBox showmacs prints only the low byte of a port number: 257 reads as 1.
		"ports 1 and 257": {topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, Entries: []topology.FDBEntry{{Port: 1, MAC: "02:00:00:00:00:01"}},
			STP: &topology.STPState{Bridge: "br-lan", Ports: []topology.STPPort{{Name: "lan1", Port: 1}, {Name: "lan9", Port: 257}}}}, true},
	} {
		covered, _, unmapped := fdbCoverage([]topology.BridgeObservation{tc.b})
		if unmapped != tc.unmapped || covered["br-lan"] != nil {
			t.Errorf("%s: covered %v unmapped %v", name, covered, unmapped)
		}
	}

	filtered := &collector.NetifdBridge{Members: members, AttributesKnown: true, VLANFiltering: true, VLANs: []collector.NetifdBridgeVLAN{
		{ID: 1, Ports: []collector.NetifdVLANPort{{Name: "lan1", PVID: true}, {Name: "lan2"}, {Name: "lan3", PVID: true}}},
		{ID: 10, Ports: []collector.NetifdVLANPort{{Name: "lan1", Tagged: true}, {Name: "lan2", Tagged: true}, {Name: "lan3"}}},
	}}
	got = vlans(poll(now, filtered, false), now)
	want := []api.PortVLAN{{ID: 1}, {ID: 10, Tagged: true}}
	if v := got["lan1"]; !v.Known || v.Unfiltered || v.PVID != 1 || !slices.Equal(v.Members, want) {
		t.Fatalf("lan1 = %+v", v)
	}
	// lan2's one untagged VLAN is its PVID, as netifd applies it: the same membership as lan1.
	if !api.SameVLANs(got["lan1"], got["lan2"]) {
		t.Fatalf("lan2 = %+v", got["lan2"])
	}
	// lan3 is untagged in VLANs 1 and 10; the "*" on 1 settles its PVID, but it is still not lan1's membership.
	if v := got["lan3"]; !v.Known || v.PVID != 1 || api.SameVLANs(got["lan1"], v) {
		t.Fatalf("lan3 = %+v", v)
	}
	// netifd keeps an explicit vlan_filtering=0 beside bridge-vlan entries: neither filtered nor plainly unfiltered.
	explicitOff := *filtered
	explicitOff.VLANFiltering = false
	if v := vlans(poll(now, &explicitOff, false), now)["lan1"]; v.Known || !strings.Contains(v.Reason, "filtering off") {
		t.Fatalf("filtering off with VLAN entries = %+v", v)
	}
	filtered.VLANs[0].Ports[2].PVID = false
	if v := vlans(poll(now, filtered, false), now)["lan3"]; v.Known || !strings.Contains(v.Reason, "more than one VLAN") {
		t.Fatalf("lan3 with two untagged VLANs and no PVID = %+v", v)
	}
	// A port listed twice in one VLAN (netifd applies whichever it finds first) is not known.
	filtered.VLANs[0].Ports = append(filtered.VLANs[0].Ports, collector.NetifdVLANPort{Name: "lan1", Tagged: true})
	if v := vlans(poll(now, filtered, false), now)["lan1"]; v.Known || !strings.Contains(v.Reason, "twice in VLAN 1") {
		t.Fatalf("lan1 listed twice = %+v", v)
	}
	// netifd prints 802.1X only for a port that is up, so a port it does not report up is not known.
	notUp := poll(now, &collector.NetifdBridge{Members: members, AttributesKnown: true}, false)
	notUp.status["lan2"] = collector.Interface{}
	if v := vlans(notUp, now)["lan2"]; v.Known {
		t.Fatalf("port not up = %+v", v)
	}

	// IFF_UP only where the current list says so; the FDB covers a bridge only with every learned address named,
	// and only the ports its showstp named.
	ports, _ := dsaPorts(h, now)
	if !ports[1].AdminUp || ports[2].AdminUp {
		t.Fatalf("admin = %v %v", ports[1].AdminUp, ports[2].AdminUp)
	}
	if len(h.fdbCovered) != 1 || !maps.Equal(h.fdbCovered["br-lan"], map[string]bool{"lan1": true}) || !h.fdbOccupied["br-lan"]["lan1"] ||
		len(h.fdbOccupied["br-lan"]) != 1 {
		t.Fatalf("coverage = %v, occupied = %v", h.fdbCovered, h.fdbOccupied)
	}
}

// A port the bridge blocks usually has no learned MAC, so no topology edge carries its spanning-tree state; the
// state comes from the bridge read itself, and an old read stops being shown.
func TestDSAPortSpanningTreeStateComesFromTheBridgeReadNotFromEdges(t *testing.T) {
	now := time.Unix(300_000, 0)
	var m portsStore
	snap := collector.Snapshot{DeviceID: 1, At: now, SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Answered: true},
		NetDevs: []collector.PortNetDev{
			{Name: "lan1", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true)},
			{Name: "lan2", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true)},
		},
	}}
	snap.Topology.Cycle = true
	snap.Topology.Bridges = []topology.BridgeObservation{{Bridge: "br-lan", STP: &topology.STPState{Bridge: "br-lan",
		Ports: []topology.STPPort{{Name: "lan1", Port: 1, State: "forwarding"}, {Name: "lan2", Port: 2, State: "blocking"}}}}}
	m.put(snap)
	// A later poll that is not a topology cycle keeps the held state.
	m.put(collector.Snapshot{DeviceID: 1, At: now.Add(time.Minute)})
	h, _ := m.get(1)
	ports, _ := dsaPorts(h, now.Add(time.Minute))
	stp := map[string]string{}
	for _, p := range ports {
		stp[p.Name] = p.STPState
	}
	if stp["lan1"] != "forwarding" || stp["lan2"] != "blocking" {
		t.Fatalf("stp = %v", stp)
	}
	// Past the limit the link is unknown too, and no spanning-tree state is shown beside it.
	ports, _ = dsaPorts(h, now.Add(stpStaleAfter+time.Minute))
	for _, p := range ports {
		if p.STPState != "" {
			t.Fatalf("old stp shown: %+v", p)
		}
	}
}

// What the reviewers found could show a definite state without current evidence. Each case must be unknown,
// or take the newest reading, never a default.
func TestDSAPortNeverTurnsMissingOrOlderEvidenceIntoAState(t *testing.T) {
	now := time.Unix(200_000, 0)
	t0 := now.Add(-4 * time.Minute)
	answered := func(devs ...collector.PortNetDev) *collector.SwitchPortsRead {
		return &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Answered: true}, NetDevs: devs}
	}
	links := func(m *portsStore, at time.Time) map[string]string {
		h, _ := m.get(1)
		ports, _ := dsaPorts(h, at)
		return linkOf(ports)
	}

	// A newer netifd row without carrier (omitted or null) does not become "no link".
	var m portsStore
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: answered(
		collector.PortNetDev{Name: "lan1", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true)})})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Minute), NetDevsFresh: true,
		Interfaces: map[string]collector.Interface{"lan1": {Up: true}}})
	if got := links(&m, now); got["lan1"] != "up" {
		t.Fatalf("status row without carrier: %v, want the LuCI reading (up)", got)
	}

	// A cached netifd reply never hides a later failed port read.
	m = portsStore{}
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: answered(
		collector.PortNetDev{Name: "lan1", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true)})})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Minute), NetDevsFresh: true,
		Interfaces: map[string]collector.Interface{"lan1": {Carrier: true, CarrierKnown: true}}})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(2 * time.Minute), SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Cause: collector.CausePermission, Err: "denied"}}})
	if got := links(&m, now); got["lan1"] != "unknown" {
		t.Fatalf("cached status after a later denial: %v, want unknown", got)
	}

	// A fresh netifd carrier of true supersedes an older IFF_UP=false, and retires it: when carrier then drops,
	// the port is unknown, not "disabled" again. A flag nothing has contradicted stands.
	m = portsStore{}
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: answered(
		collector.PortNetDev{Name: "lan1", DevType: "dsa", AdminUp: ptr(false), Carrier: ptr(false)},
		collector.PortNetDev{Name: "lan2", DevType: "dsa", AdminUp: ptr(false), Carrier: ptr(false)})})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Minute), NetDevsFresh: true, Interfaces: map[string]collector.Interface{
		"lan1": {Carrier: true, CarrierKnown: true}, "lan2": {CarrierKnown: true}}})
	if got := links(&m, now); got["lan1"] != "up" || got["lan2"] != "disabled" {
		t.Fatalf("admin flag beside fresh carrier: %v, want lan1 up, lan2 disabled", got)
	}
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(2 * time.Minute), NetDevsFresh: true, Interfaces: map[string]collector.Interface{
		"lan1": {CarrierKnown: true}, "lan2": {CarrierKnown: true}}})
	if got := links(&m, now); got["lan1"] != "unknown" || got["lan2"] != "disabled" {
		t.Fatalf("carrier dropped after running: %v, want lan1 unknown, lan2 disabled", got)
	}
	// The port list itself expires: a fresh netifd carrier for a name does not keep an old list current.
	later := t0.Add(portsStaleAfter + time.Minute)
	m.put(collector.Snapshot{DeviceID: 1, At: later, NetDevsFresh: true, Interfaces: map[string]collector.Interface{
		"lan1": {Carrier: true, CarrierKnown: true}}})
	if got := links(&m, later); got["lan1"] != "unknown" || got["lan2"] != "unknown" {
		t.Fatalf("expired port list: %v, want all unknown", got)
	}
	// A status reply that does not come back drops the carriers it gave before.
	m = portsStore{}
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: answered(
		collector.PortNetDev{Name: "lan1", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(false)})})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Minute), NetDevsFresh: true, Interfaces: map[string]collector.Interface{
		"lan1": {Carrier: true, CarrierKnown: true}}})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(2 * time.Minute)})
	if got := links(&m, now); got["lan1"] != "down" {
		t.Fatalf("after a status refusal: %v, want the port read (down), not the dropped status", got)
	}

	// LuCI's carrier=false is also what a failed sysfs read gives; without IFF_UP it is not "no link".
	m = portsStore{}
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: answered(
		collector.PortNetDev{Name: "lan1", DevType: "dsa", Carrier: ptr(false)},
		collector.PortNetDev{Name: "lan2", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(false)})})
	if got := links(&m, now); got["lan1"] != "unknown" || got["lan2"] != "down" {
		t.Fatalf("LuCI false: %v, want lan1 unknown, lan2 down", got)
	}

	// A poll that fails as a whole makes every held state unknown until a poll answers again.
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Minute), Err: errors.New("dial: refused")})
	h, _ := m.get(1)
	if got := links(&m, now); got["lan2"] != "unknown" {
		t.Fatalf("after a failed poll: %v, want unknown", got)
	}
	out := &api.SwitchPortsResult{Kind: "dsa"}
	out.Ports, _ = dsaPorts(h, now)
	summarisePorts(out, h, t0, now)
	if out.State != "unreadable" || !strings.Contains(out.Reason, "did not answer the last poll") {
		t.Fatalf("summary after a failed poll = %s %q", out.State, out.Reason)
	}
	// A later poll that answers but does not read the ports again brings nothing back; a port read does.
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(2 * time.Minute)})
	if got := links(&m, now); got["lan2"] != "unknown" {
		t.Fatalf("after an unrelated answered poll: %v, want unknown", got)
	}
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(3 * time.Minute), SwitchPorts: answered(
		collector.PortNetDev{Name: "lan2", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(false)})})
	if got := links(&m, now); got["lan2"] != "down" {
		t.Fatalf("after a new port read: %v, want down", got)
	}

	// An empty inventory is "ok" only while it is current.
	m = portsStore{}
	m.put(collector.Snapshot{DeviceID: 1, At: t0, SwitchPorts: answered()})
	m.put(collector.Snapshot{DeviceID: 1, At: t0.Add(time.Minute), SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Cause: collector.CauseTransport, Err: "timeout"}}})
	h, _ = m.get(1)
	out = &api.SwitchPortsResult{Kind: "dsa"}
	summarisePorts(out, h, t0, now)
	if out.State != "unreadable" {
		t.Fatalf("empty inventory after a failed read = %s", out.State)
	}
}

// board.json names the ports and hides the CPU port; without board.json
// every shown port is drawn by number. A failed show keeps the port list
// with every port unknown.
func TestSwconfigPortsAreLabelledByBoardAndUnknownAfterAFailedShow(t *testing.T) {
	now := time.Unix(100_000, 0)
	var m portsStore
	show := []collector.SwconfigPort{{Num: 0, Link: "up"}, {Num: 1, Link: "down"}, {Num: 5, Link: "down"}, {Num: 6, Link: "up"}}
	m.put(collector.Snapshot{DeviceID: 2, At: now.Add(-time.Minute), SwitchPorts: &collector.SwitchPortsRead{
		ListPart: collector.PortsPart{Asked: true, Answered: true}, SwitchNames: []string{"switch0"},
		Switches: []collector.SwconfigSwitch{{Name: "switch0", Ports: show, Part: collector.PortsPart{Asked: true, Answered: true}}},
	}})
	h, _ := m.get(2)
	ports, _ := swconfigPorts(h, now)
	if len(ports) != 4 || ports[0].Name != "port 0" || ports[0].Key != "switch0:0" {
		t.Fatalf("unlabelled = %+v", ports)
	}
	m.put(collector.Snapshot{DeviceID: 2, At: now.Add(-time.Minute), SwitchPorts: &collector.SwitchPortsRead{
		BoardPart: collector.PortsPart{Asked: true, Answered: true},
		Board: map[string][]collector.BoardSwitchPort{"switch0": {
			{Num: 0, Role: "lan", Index: ptr(2)}, {Num: 1, Role: "lan", Index: ptr(1)},
			{Num: 4, Role: "wan"}, {Num: 6, CPU: true, Device: "eth0"},
		}},
	}})
	h, _ = m.get(2)
	ports, _ = swconfigPorts(h, now)
	sortPorts(ports)
	names := []string{}
	for _, p := range ports {
		names = append(names, p.Name+"="+p.Link)
	}
	// wan first; port 4 is on the board but not in the show; port 5 is in
	// the show but not on the board, port 6 is the CPU: neither is drawn.
	if strings.Join(names, ",") != "wan=unknown,lan1=down,lan2=up" {
		t.Fatalf("labelled = %v", names)
	}
	m.put(collector.Snapshot{DeviceID: 2, At: now, SwitchPorts: &collector.SwitchPortsRead{
		Switches: []collector.SwconfigSwitch{{Name: "switch0",
			Part: collector.PortsPart{Asked: true, Cause: collector.CauseDecode, Err: "decode"}}},
	}})
	h, _ = m.get(2)
	ports, _ = swconfigPorts(h, now)
	for _, p := range ports {
		if p.Link != "unknown" || !strings.Contains(p.LinkReason, "not in the expected form") {
			t.Fatalf("after failed show = %+v", p)
		}
	}
}

func TestDefaultPortOrderIsWANFirstThenNumbersAsNumbers(t *testing.T) {
	ports := []api.SwitchPort{{Name: "lan10"}, {Name: "lan2"}, {Name: "wan", WAN: true}, {Name: "lan1"}, {Name: "sfp"}}
	sortPorts(ports)
	var got []string
	for _, p := range ports {
		got = append(got, p.Name)
	}
	if strings.Join(got, ",") != "wan,lan1,lan2,lan10,sfp" {
		t.Fatalf("order = %v", got)
	}
}

// Phase 28b. A port's speed and duplex come from the reading behind its link and only for a link that is up; netifd's
// 'F' is never a reading of full, not even beside an older LuCI "full"; a stale or failed read shows neither.
func TestPortSpeedFollowsTheReadingBehindAnUpLinkAndExpiresWithIt(t *testing.T) {
	now := time.Unix(200_000, 0)
	read := now.Add(-4 * time.Minute)
	var m portsStore
	m.put(collector.Snapshot{DeviceID: 1, At: read, SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Answered: true},
		NetDevs: []collector.PortNetDev{
			{Name: "lan1", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true), SpeedMbps: ptr(1000), Duplex: "full"},
			{Name: "lan2", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true)},
			{Name: "lan3", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(false), SpeedMbps: ptr(100), Duplex: "half"},
			{Name: "lan4", DevType: "dsa", AdminUp: ptr(true), Carrier: ptr(true), SpeedMbps: ptr(100)},
		},
	}})
	speedOf := func(ports []api.SwitchPort) map[string]string {
		out := map[string]string{}
		for _, p := range ports {
			s, d := "-", "-"
			if p.SpeedMbps != nil {
				s = strconv.Itoa(*p.SpeedMbps)
			}
			if p.Duplex != nil {
				d = *p.Duplex
			}
			if (p.SpeedMbps == nil || p.Duplex == nil) && p.Link == "up" && p.SpeedReason == "" {
				t.Errorf("%s lacks a speed or duplex without a reason", p.Name)
			}
			out[p.Name] = s + " " + d
		}
		return out
	}
	h, _ := m.get(1)
	ports, _ := dsaPorts(h, now)
	if got := speedOf(ports); got["lan1"] != "1000 full" || got["lan2"] != "- -" || got["lan3"] != "- -" || got["lan4"] != "100 -" {
		t.Fatalf("from LuCI = %v", got)
	}
	// A newer status: lan1 renegotiated to 100 half ('H' is a reading); lan4's 'F' is not a reading of full.
	m.put(collector.Snapshot{DeviceID: 1, At: now.Add(-time.Minute), NetDevsFresh: true, Interfaces: map[string]collector.Interface{
		"lan1": {Up: true, Carrier: true, CarrierKnown: true, SpeedMbps: ptr(100), DuplexHalf: true},
		"lan4": {Up: true, Carrier: true, CarrierKnown: true, SpeedMbps: ptr(1000)},
	}})
	h, _ = m.get(1)
	ports, _ = dsaPorts(h, now)
	if got := speedOf(ports); got["lan1"] != "100 half" || got["lan4"] != "1000 -" {
		t.Fatalf("from netifd = %v", got)
	}
	m.put(collector.Snapshot{DeviceID: 1, At: now, NetDevsFresh: true, Interfaces: map[string]collector.Interface{
		"lan1": {Up: true, Carrier: true, CarrierKnown: true, SpeedMbps: ptr(1000)},
	}})
	h, _ = m.get(1)
	ports, _ = dsaPorts(h, now)
	if got := speedOf(ports); got["lan1"] != "1000 -" {
		t.Fatalf("netifd F after an H, beside LuCI's older full = %v", got)
	}
	ports, _ = dsaPorts(h, read.Add(portsStaleAfter+time.Second))
	for _, p := range ports {
		if p.SpeedMbps != nil || p.Duplex != nil {
			t.Fatalf("stale port keeps a speed: %+v", p)
		}
	}

	var sw portsStore
	sw.put(collector.Snapshot{DeviceID: 2, At: now.Add(-time.Minute), SwitchPorts: &collector.SwitchPortsRead{
		ListPart: collector.PortsPart{Asked: true, Answered: true}, SwitchNames: []string{"switch0"},
		Switches: []collector.SwconfigSwitch{{Name: "switch0", Part: collector.PortsPart{Asked: true, Answered: true}, Ports: []collector.SwconfigPort{
			{Num: 0, Link: "up", SpeedMbps: ptr(10), Duplex: "half"}, {Num: 1, Link: "up", Duplex: "full"}, {Num: 2, Link: "down"},
		}}},
	}})
	hs, _ := sw.get(2)
	sports, _ := swconfigPorts(hs, now)
	got := speedOf(sports)
	if got["port 0"] != "10 half" || got["port 1"] != "- full" || got["port 2"] != "- -" {
		t.Fatalf("swconfig = %v", got)
	}
	sw.put(collector.Snapshot{DeviceID: 2, At: now, SwitchPorts: &collector.SwitchPortsRead{
		Switches: []collector.SwconfigSwitch{{Name: "switch0", Part: collector.PortsPart{Asked: true, Cause: collector.CauseDecode, Err: "decode"}}},
	}})
	hs, _ = sw.get(2)
	sports, _ = swconfigPorts(hs, now)
	for _, p := range sports {
		if p.SpeedMbps != nil || p.Duplex != nil {
			t.Fatalf("after a failed show: %+v", p)
		}
	}
}

// The cable check asks the last topology cycle's LLDP read, not a link's kept evidence, what LLDP saw on a port: each
// cycle replaces it, and a cycle whose LLDP read failed leaves none.
func TestHeldLLDPSampleIsTheLastCyclesSuccessfulRead(t *testing.T) {
	var m portsStore
	cycle := func(at time.Time, state model.TopologySourceState, links ...topology.LLDPLink) heldPorts {
		m.put(collector.Snapshot{DeviceID: 1, At: at, SwitchPorts: &collector.SwitchPortsRead{},
			Topology: collector.TopologySnapshot{Cycle: true, LLDP: links,
				Sources: []model.TopologySourceObservation{{DeviceID: 1, Source: topology.SourceLLDP, State: state}}}})
		h, _ := m.get(1)
		return h
	}
	t0 := time.Unix(500_000, 0)
	h := cycle(t0, model.TopologySourceObserved, topology.LLDPLink{DeviceID: 1, Port: "lan1", RemoteMAC: "02:AA:00:00:00:01"},
		topology.LLDPLink{DeviceID: 1, Port: "lan1", RemoteMAC: "02:aa:00:00:00:02"})
	if !h.lldpAt.Equal(t0) || len(h.lldp["lan1"]) != 2 || !h.lldp["lan1"]["02:aa:00:00:00:01"] {
		t.Fatalf("first read: at %v, %v", h.lldpAt, h.lldp)
	}
	if h = cycle(t0.Add(time.Minute), model.TopologySourceError); h.lldp != nil || !h.lldpAt.IsZero() {
		t.Fatalf("after a failed read: at %v, %v", h.lldpAt, h.lldp)
	}
	if h = cycle(t0.Add(2*time.Minute), model.TopologySourceEmpty); h.lldp == nil || len(h.lldp) != 0 {
		t.Fatalf("a read that saw no one: %v", h.lldp)
	}
}

// get hands a report a copy to read without the lock. put writes fdbSeen in place on every clean topology cycle,
// so a copy that shares the map is iterated by the Ports view, the topology map, the cable check or an alert tick
// while the poll sink writes it: a data race, and outside the race detector a runtime fatal ("concurrent map
// iteration and map write") that ends the daemon. Any DSA switch with a learned address reaches it.
func TestHeldPortsCopyDoesNotShareTheFDBSightings(t *testing.T) {
	var m portsStore
	seen := topology.BridgeObservation{Bridge: "br-lan", FDBRead: true,
		STP:     &topology.STPState{Bridge: "br-lan", Ports: []topology.STPPort{{Name: "lan1", Port: 1}}},
		Entries: []topology.FDBEntry{{Port: 1, MAC: "02:00:00:00:00:01"}}}
	put := func(at time.Time) {
		m.put(collector.Snapshot{DeviceID: 1, At: at, SwitchPorts: &collector.SwitchPortsRead{},
			Topology: collector.TopologySnapshot{Cycle: true,
				NetworkDevices: []topology.NetworkDevice{{Name: "br-lan", BridgeOf: []string{"lan1"}}},
				Sources: []model.TopologySourceObservation{
					{DeviceID: 1, Source: collector.TopologySourceNetworkDevices, State: model.TopologySourceObserved},
					{DeviceID: 1, Source: topology.SourceBridgeFDB, State: model.TopologySourceObserved},
					{DeviceID: 1, Source: collector.TopologySourceBridgeSTP, State: model.TopologySourceObserved},
				},
				Bridges: []topology.BridgeObservation{seen}}})
	}
	t0 := time.Unix(600_000, 0)
	put(t0)
	held, ok := m.get(1)
	if !ok || !held.fdbSeen["lan1"].Equal(t0) {
		t.Fatalf("lan1's sighting was not held: %v", held.fdbSeen)
	}
	// The next clean cycle writes the sighting in place. A copy taken before it must not move.
	put(t0.Add(5 * time.Minute))
	if !held.fdbSeen["lan1"].Equal(t0) {
		t.Fatalf("a copy handed to a report changed under it: lan1 seen %v, want %v — it shares the live map",
			held.fdbSeen["lan1"], t0)
	}
	if now, _ := m.get(1); !now.fdbSeen["lan1"].Equal(t0.Add(5 * time.Minute)) {
		t.Fatalf("the store did not record the new sighting: %v", now.fdbSeen)
	}
}

// The cable check trusts the day's link history only inside an unbroken run of topology cycles that read every
// bridge's forwarding table with every address placed: an address the inference could not place (showstp failed
// beside a working showmacs) never reaches that history, and the next clean read must not hide it. So does a cycle
// whose bridge inventory or a showstp failed, or one that did not ask a bridge the inventory names. A port the table
// placed an address on is remembered for the run, and forgotten with it.
func TestHeldFDBCleanRunStartsAgainAfterAnUnplacedAddress(t *testing.T) {
	var m portsStore
	stp := &topology.STPState{Bridge: "br-lan", Ports: []topology.STPPort{{Name: "lan1", Port: 1}, {Name: "lan13", Port: 258}}}
	sources := func(stpState model.TopologySourceState) []model.TopologySourceObservation {
		return []model.TopologySourceObservation{
			{DeviceID: 1, Source: collector.TopologySourceNetworkDevices, State: model.TopologySourceObserved},
			{DeviceID: 1, Source: topology.SourceBridgeFDB, State: model.TopologySourceObserved},
			{DeviceID: 1, Source: collector.TopologySourceBridgeSTP, State: stpState},
		}
	}
	inventory := []topology.NetworkDevice{{Name: "br-lan", BridgeOf: []string{"lan1", "lan13"}}}
	put := func(at time.Time, snap collector.TopologySnapshot) heldPorts {
		snap.Cycle = true
		m.put(collector.Snapshot{DeviceID: 1, At: at, SwitchPorts: &collector.SwitchPortsRead{}, Topology: snap})
		h, _ := m.get(1)
		return h
	}
	cycle := func(at time.Time, b topology.BridgeObservation) time.Time {
		return put(at, collector.TopologySnapshot{NetworkDevices: inventory, Sources: sources(model.TopologySourceObserved),
			Bridges: []topology.BridgeObservation{b}}).fdbCleanSince
	}
	t0 := time.Unix(600_000, 0)
	clean := topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, STP: stp}
	seenLan1 := topology.BridgeObservation{Bridge: "br-lan", FDBRead: true, STP: stp,
		Entries: []topology.FDBEntry{{Port: 1, MAC: "02:00:00:00:00:01"}}}
	if got := cycle(t0, seenLan1); !got.Equal(t0) {
		t.Fatalf("first clean read: run since %v", got)
	}
	if got := cycle(t0.Add(5*time.Minute), clean); !got.Equal(t0) {
		t.Fatalf("second clean read moved the run to %v", got)
	}
	if h, _ := m.get(1); !h.fdbSeen["lan1"].Equal(t0) {
		t.Fatalf("lan1's sighting not kept through an empty read: %v", h.fdbSeen)
	}
	// showmacs answered with an address on lan13 (printed as 2), showstp did not.
	if got := cycle(t0.Add(10*time.Minute), topology.BridgeObservation{Bridge: "br-lan", FDBRead: true,
		Entries: []topology.FDBEntry{{Port: 2, MAC: "02:00:00:00:00:13"}}}); !got.IsZero() {
		t.Fatalf("unplaced address left the run at %v", got)
	}
	if h, _ := m.get(1); h.fdbSeen["lan1"] != (time.Time{}) {
		t.Fatalf("a broken run kept lan1's sighting: %v", h.fdbSeen)
	}
	if got := cycle(t0.Add(15*time.Minute), clean); !got.Equal(t0.Add(15 * time.Minute)) {
		t.Fatalf("clean read after it: run since %v, want it to start again", got)
	}
	// A gap between cycles longer than a reading stays current: what happened in it was not read.
	later := t0.Add(15*time.Minute + stpStaleAfter + time.Second)
	if got := cycle(later, clean); !got.Equal(later) {
		t.Fatalf("clean read after a gap: run since %v", got)
	}
	if got := cycle(later.Add(time.Minute), topology.BridgeObservation{Bridge: "br-lan", STP: stp}); !got.IsZero() {
		t.Fatalf("failed showmacs left the run at %v", got)
	}
	broken := map[string]collector.TopologySnapshot{
		// The inventory names a bridge the cycle never asked (the calls follow the previous cycle's list).
		"unasked bridge": {NetworkDevices: append(slices.Clone(inventory), topology.NetworkDevice{Name: "br-guest", BridgeOf: []string{"lan2"}}),
			Sources: sources(model.TopologySourceObserved), Bridges: []topology.BridgeObservation{clean}},
		// A showstp of the cycle failed on another bridge whose two reads both failed, so it left no observation.
		"failed showstp": {NetworkDevices: inventory, Sources: sources(model.TopologySourceError), Bridges: []topology.BridgeObservation{clean}},
		"no inventory":   {Sources: sources(model.TopologySourceObserved)[1:], Bridges: []topology.BridgeObservation{clean}},
	}
	at := later.Add(2 * time.Minute)
	for name, snap := range broken {
		if got := cycle(at, clean); !got.Equal(at) {
			t.Fatalf("%s: clean read before it: run since %v", name, got)
		}
		at = at.Add(time.Minute)
		if h := put(at, snap); !h.fdbCleanSince.IsZero() {
			t.Errorf("%s left the run at %v", name, h.fdbCleanSince)
		}
		at = at.Add(time.Minute)
	}
}
