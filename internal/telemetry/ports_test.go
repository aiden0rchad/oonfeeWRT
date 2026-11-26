package telemetry

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
)

// Phase 28b. Each port gets one reading per poll from the source the ports view reads; a reading the source did not
// give records nothing (no zero), an error counter that went backwards is a reset, LuCI's 0 for a failed read is a gap
// that keeps the baseline, and netifd stands in for LuCI only while the ports view would let it.
func TestPortSeriesRecordOnlyWhatTheReadingsSay(t *testing.T) {
	s := testStore()
	ctx := context.Background()
	b := func(v bool) *bool { return &v }
	u := func(v uint64) *uint64 { return &v }
	n := func(v int) *int { return &v }
	netifd := func(rx int64) collector.Interface {
		i := collector.Interface{Up: true, Carrier: true, CarrierKnown: true, SpeedMbps: n(1000)}
		i.Stats.RxErrors, i.Stats.RxErrorsKnown = rx, true
		return i
	}
	answered := collector.PortsPart{Asked: true, Answered: true}

	// Window 60: both sources in one poll; netifd's counter is taken, LuCI's carrier, one sample each.
	first := snapshot(1, 100, 1000)
	first.NetDevsFresh = true
	first.Interfaces = map[string]collector.Interface{"lan1": netifd(10)}
	first.SwitchPorts = &collector.SwitchPortsRead{
		NetDevsPart: answered,
		NetDevs: []collector.PortNetDev{
			{Name: "lan1", DevType: "dsa", AdminUp: b(true), Carrier: b(true), SpeedMbps: n(1000), RxErrors: u(99), TxErrors: u(2)},
			// LuCI's false without a stated IFF_UP=true is not "no link": missing, or switched off.
			{Name: "lan2", DevType: "dsa", Carrier: b(false)},
			{Name: "lan4", DevType: "dsa", AdminUp: b(false), Carrier: b(false)},
			{Name: "lan3", DevType: "dsa", AdminUp: b(true), Carrier: b(false), SpeedMbps: n(100)},
			{Name: "eth0", DevType: "ethernet", AdminUp: b(true), Carrier: b(true), RxErrors: u(5)},
		},
		ListPart:    answered,
		SwitchNames: []string{"switch0", "switch1", "switch3"},
		Switches: []collector.SwconfigSwitch{{Name: "switch0", Part: answered, Ports: []collector.SwconfigPort{
			{Num: 0, Link: collector.LinkUp, SpeedMbps: n(100)}, {Num: 1, Link: collector.LinkDown}, {Num: 2, Link: collector.LinkUnknown},
			{Num: 6, Link: collector.LinkUp, SpeedMbps: n(1000)}, // board.json's CPU port: never drawn, never recorded
			{Num: 3, Link: collector.LinkUp, SpeedMbps: n(1000)}, // linked, but board.json leaves it out: not drawn
		}}, {Name: "switch1", Part: collector.PortsPart{Asked: true, Cause: collector.CauseDecode}, Ports: []collector.SwconfigPort{
			{Num: 0, Link: collector.LinkUp},
		}}, {Name: "switch2", Part: answered, Ports: []collector.SwconfigPort{ // gone from the same poll's list
			{Num: 0, Link: collector.LinkUp},
		}}, {Name: "switch3", Part: answered, Ports: []collector.SwconfigPort{ // board.json does not name it
			{Num: 5, Link: collector.LinkUp, FixedCPU: true}, // ip17xx's fixed CPU string, never a reading
			{Num: 1, Link: collector.LinkDown},
		}}},
		BoardPart: answered,
		Board:     map[string][]collector.BoardSwitchPort{"switch0": {{Num: 0, Role: "lan"}, {Num: 1, Role: "lan"}, {Num: 6, CPU: true, Device: "eth0"}}},
	}
	s.Observe(ctx, first)

	// Window 120: between port-list reads, netifd's status stands in for the ports the last list named.
	second := snapshot(1, 160, 1060)
	second.NetDevsFresh = true
	eth0 := collector.Interface{Up: true, Carrier: true, CarrierKnown: true}
	eth0.Stats.RxErrors, eth0.Stats.RxErrorsKnown = 9, true
	second.Interfaces = map[string]collector.Interface{"lan1": netifd(14), "eth0": eth0}
	s.Observe(ctx, second)

	// Window 180: LuCI's 0 for a failed sysfs read records nothing and keeps the baseline of 14.
	third := snapshot(1, 220, 1120)
	third.SwitchPorts = &collector.SwitchPortsRead{NetDevsPart: answered,
		NetDevs: []collector.PortNetDev{{Name: "lan1", DevType: "dsa", AdminUp: b(true), Carrier: b(false), RxErrors: u(0), TxErrors: u(2)}}}
	s.Observe(ctx, third)

	// Window 240: the next real reading counts from 14, not from the 0.
	fourth := snapshot(1, 280, 1180)
	fourth.SwitchPorts = &collector.SwitchPortsRead{NetDevsPart: answered,
		NetDevs: []collector.PortNetDev{{Name: "lan1", DevType: "dsa", AdminUp: b(true), Carrier: b(true), RxErrors: u(15)}}}
	s.Observe(ctx, fourth)

	// Windows 300 and 360: a refused port list ends netifd's stand-in, in that poll and after it.
	fifth := snapshot(1, 340, 1240)
	fifth.NetDevsFresh = true
	fifth.Interfaces = map[string]collector.Interface{"lan1": netifd(20)}
	fifth.SwitchPorts = &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Cause: collector.CausePermission}}
	s.Observe(ctx, fifth)
	sixth := snapshot(1, 400, 1300)
	sixth.NetDevsFresh = true
	sixth.Interfaces = map[string]collector.Interface{"lan1": netifd(25)}
	s.Observe(ctx, sixth)

	type pt struct {
		kind Kind
		key  string
		ts   int64
	}
	type val struct {
		avg float64
		cnt int
	}
	got := map[pt]val{}
	for _, r := range s.Flush(at(600)) {
		if len(r.Kind) > 5 && r.Kind[:5] == "port_" {
			got[pt{r.Kind, r.Key, r.TS}] = val{r.Avg, r.Cnt}
		}
	}
	want := map[pt]float64{
		{KindPortCarrier, "lan1", 60}: 1, {KindPortSpeed, "lan1", 60}: 1000,
		{KindPortCarrier, "lan3", 60}:      0,
		{KindPortCarrier, "switch0:0", 60}: 1, {KindPortSpeed, "switch0:0", 60}: 100,
		{KindPortCarrier, "switch0:1", 60}: 0, {KindPortCarrier, "switch3:1", 60}: 0,
		{KindPortCarrier, "lan1", 120}: 1, {KindPortSpeed, "lan1", 120}: 1000, {KindPortRxErrors, "lan1", 120}: 4,
		{KindPortCarrier, "lan1", 180}: 0, {KindPortTxErrors, "lan1", 180}: 0,
		{KindPortCarrier, "lan1", 240}: 1, {KindPortRxErrors, "lan1", 240}: 1,
	}
	for k, w := range want {
		if v, ok := got[k]; !ok || v.avg != w || v.cnt != 1 {
			t.Errorf("%+v = %+v (present %v), want avg %v from one sample", k, v, ok, w)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected sample %+v = %+v", k, got[k])
		}
	}
}

// The DSA port history keeps to the ports view's membership rules: netifd stands in for the newest answered port list
// only within the view's freshness limit (both sides tested), not after a failed poll or a re-probe, and its "no link"
// counts only for a port the list stated switched on. A port that leaves the list, or any port after a re-probe,
// counts its errors from its own next first reading.
func TestPortHistoryMembershipFollowsThePortsView(t *testing.T) {
	s := testStore()
	ctx := context.Background()
	b := func(v bool) *bool { return &v }
	u := func(v uint64) *uint64 { return &v }
	snap := func(ts int64) collector.Snapshot { return snapshot(1, ts, 1000+ts) }
	list := func(ts int64, ports ...collector.PortNetDev) {
		sn := snap(ts)
		sn.SwitchPorts = &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Answered: true}, NetDevs: ports}
		s.Observe(ctx, sn)
	}
	status := func(ts int64, carrier bool, rx int64) {
		sn := snap(ts)
		sn.NetDevsFresh = true
		lan1 := collector.Interface{Up: true, Carrier: carrier, CarrierKnown: true}
		lan1.Stats.RxErrors, lan1.Stats.RxErrorsKnown = rx, true
		sn.Interfaces = map[string]collector.Interface{"lan1": lan1, "lan2": {CarrierKnown: true}}
		s.Observe(ctx, sn)
	}
	lan1 := func(rx uint64) collector.PortNetDev {
		return collector.PortNetDev{Name: "lan1", DevType: "dsa", AdminUp: b(true), Carrier: b(true), RxErrors: u(rx)}
	}
	lan2 := collector.PortNetDev{Name: "lan2", DevType: "dsa", AdminUp: b(false), Carrier: b(false)}

	list(100, lan1(10), lan2)
	status(160, false, 12) // lan1 no link and 2 errors; lan2 is switched off, so netifd's no-carrier records nothing
	failed := snap(220)
	failed.Err = errors.New("timeout")
	s.Observe(ctx, failed)
	status(280, true, 13) // after a failed poll: no stand-in until the list answers again
	list(340, lan1(20), lan2)
	// The last second the list counts; lan1's previous error reading is 20 minutes old, so no count spans the gap.
	status(340+int64(collector.SwitchPortsStaleAfter/time.Second), true, 21)
	status(341+int64(collector.SwitchPortsStaleAfter/time.Second)+59, true, 22) // past it: nothing
	list(1660, lan2)                                                            // lan1 leaves the list: its baseline goes
	list(1720, lan1(100))                                                       // back: a first reading, not 79 errors
	list(1780, lan1(105))                                                       // 5
	s.ForgetSwitchPorts(1)                                                      // a re-probe
	list(1840, lan1(110))                                                       // a first reading again

	type pt struct {
		kind Kind
		key  string
		ts   int64
	}
	got := map[pt]float64{}
	for _, r := range s.Flush(at(3000)) {
		if r.Kind == KindPortCarrier || r.Kind == KindPortRxErrors {
			got[pt{r.Kind, r.Key, r.TS}] = r.Avg
		}
	}
	want := map[pt]float64{
		{KindPortCarrier, "lan1", 60}:  1,
		{KindPortCarrier, "lan1", 120}: 0, {KindPortRxErrors, "lan1", 120}: 2,
		{KindPortCarrier, "lan1", 300}: 1, {KindPortRxErrors, "lan1", 300}: 8,
		{KindPortCarrier, "lan1", 1500}: 1,
		{KindPortCarrier, "lan1", 1680}: 1,
		{KindPortCarrier, "lan1", 1740}: 1, {KindPortRxErrors, "lan1", 1740}: 5,
		{KindPortCarrier, "lan1", 1800}: 1,
	}
	for k, w := range want {
		if v, ok := got[k]; !ok || v != w {
			t.Errorf("%+v = %v (present %v), want %v", k, v, ok, w)
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected sample %+v = %v", k, v)
		}
	}
}

// A LuCI 0 is never a baseline, a port that leaves the list after a failure still loses its baseline, and a failed
// auxiliary poll (which the ports view ignores) does not end netifd's stand-in.
func TestPortErrorBaselinesNeedARealReading(t *testing.T) {
	s := testStore()
	ctx := context.Background()
	b := func(v bool) *bool { return &v }
	u := func(v uint64) *uint64 { return &v }
	list := func(ts int64, ports ...collector.PortNetDev) {
		sn := snapshot(1, ts, 1000+ts)
		sn.SwitchPorts = &collector.SwitchPortsRead{NetDevsPart: collector.PortsPart{Asked: true, Answered: true}, NetDevs: ports}
		s.Observe(ctx, sn)
	}
	luci := func(name string, rx uint64) collector.PortNetDev {
		return collector.PortNetDev{Name: name, DevType: "dsa", AdminUp: b(true), Carrier: b(true), RxErrors: u(rx)}
	}
	list(100, luci("lan1", 0), luci("lan2", 7)) // lan1: LuCI's failed read; lan2's baseline is 7
	list(160, luci("lan1", 15), luci("lan2", 8))
	list(220, luci("lan1", 16), luci("lan2", 9)) // lan1: 1, from the first real reading
	failed := snapshot(1, 280, 1280)
	failed.Err = errors.New("timeout")
	s.Observe(ctx, failed)
	list(340, luci("lan1", 17))                   // lan2 left the list while the stand-in had ended
	list(400, luci("lan1", 18), luci("lan2", 50)) // back: a first reading, not 41
	aux := snapshot(1, 460, 1460)
	aux.WANOnly, aux.Err = true, errors.New("timeout")
	s.Observe(ctx, aux)
	status := snapshot(1, 520, 1520)
	status.NetDevsFresh = true
	lan1 := collector.Interface{Up: true, Carrier: true, CarrierKnown: true}
	lan1.Stats.RxErrors, lan1.Stats.RxErrorsKnown = 20, true
	status.Interfaces = map[string]collector.Interface{"lan1": lan1}
	s.Observe(ctx, status) // still stood in for: 2

	got := map[string]float64{}
	for _, r := range s.Flush(at(3000)) {
		if r.Kind == KindPortRxErrors {
			got[fmt.Sprintf("%s@%d", r.Key, r.TS)] = r.Avg
		}
	}
	want := map[string]float64{"lan2@120": 1, "lan2@180": 1, "lan1@180": 1, "lan1@300": 1, "lan1@360": 1, "lan1@480": 2}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("receive error counts = %v, want %v", got, want)
	}
}
