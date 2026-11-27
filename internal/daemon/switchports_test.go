package daemon

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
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

// The proposed cabling (Phase 40) moves a cable only inside a bridge with no VLAN device on it, so a VLAN device on
// the bridge or on one of its ports marks the bridge, and a failed or stale port list is not a reading at all.
func TestBridgeVLANsComeOnlyFromACurrentDeviceList(t *testing.T) {
	now := time.Unix(100_000, 0)
	var m portsStore
	m.put(collector.Snapshot{DeviceID: 1, At: now.Add(-time.Minute), SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Answered: true},
		NetDevs: []collector.PortNetDev{
			{Name: "lan1", DevType: "dsa", Master: "br-lan"}, {Name: "lan2", DevType: "dsa", Master: "br-guest"},
			{Name: "lan3", DevType: "dsa", Master: "br-iot"}, {Name: "br-lan", DevType: "bridge"},
			{Name: "br-guest.20", DevType: "vlan"}, {Name: "lan3.30", DevType: "vlan"}, {Name: "eth0.2", DevType: "vlan"},
		},
	}})
	h, _ := m.get(1)
	read, got := bridgeVLANs(h, now)
	if !read || got["br-lan"] || !got["br-guest"] || !got["br-iot"] {
		t.Fatalf("read=%v bridges=%v", read, got)
	}
	if read, _ := bridgeVLANs(h, now.Add(portsStaleAfter)); read {
		t.Fatal("a stale device list counted as a reading")
	}
	m.put(collector.Snapshot{DeviceID: 1, At: now, SwitchPorts: &collector.SwitchPortsRead{
		NetDevsPart: collector.PortsPart{Asked: true, Cause: collector.CausePermission, Err: "denied"}}})
	h, _ = m.get(1)
	if read, _ := bridgeVLANs(h, now); read {
		t.Fatal("a failed device list counted as a reading")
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
