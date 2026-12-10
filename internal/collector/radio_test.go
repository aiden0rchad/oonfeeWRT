package collector

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

func TestRadioFrequencyCallsUseStableKeyDedupeAPPreferenceAndSlowCadence(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	p := &poller{c: c, target: Target{DeviceID: 1}, radiosKnown: true,
		radios: []radio.LiveState{
			{InventoryRadio: radio.InventoryRadio{Key: "radio1", Interfaces: []radio.Interface{
				{Name: "phy1-mesh0", Mode: "mesh"},
			}}},
			{InventoryRadio: radio.InventoryRadio{Key: "radio0", Interfaces: []radio.Interface{
				{Name: "phy0-ap2", Mode: "ap"},
				{Name: "phy0-mesh0", Mode: "mesh"},
				{Name: "phy0-ap0", Mode: "ap"},
			}}},
		}}

	assert := func(want map[string]string) {
		t.Helper()
		got := map[string]string{}
		for _, spec := range p.buildCalls(Baseline, nil, nil) {
			if spec.inv.Method == "scan" {
				t.Fatal("a periodic poll scheduled disruptive iwinfo.scan")
			}
			if spec.inv.Object == "iwinfo" && spec.inv.Method == "freqlist" {
				if _, duplicate := got[spec.radioKey]; duplicate {
					t.Fatalf("stable radio %q scheduled more than once", spec.radioKey)
				}
				got[spec.radioKey] = argDevice(spec.inv.Args)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("freqlist targets=%v, want %v", got, want)
		}
		for key, iface := range want {
			if got[key] != iface {
				t.Fatalf("freqlist[%s]=%q, want %q", key, got[key], iface)
			}
		}
	}

	assert(map[string]string{"radio0": "phy0-ap0", "radio1": "phy1-mesh0"})
	assert(map[string]string{})
	now = now.Add(rediscoverInterval - time.Second)
	assert(map[string]string{})
	now = now.Add(time.Second)
	assert(map[string]string{"radio0": "phy0-ap0", "radio1": "phy1-mesh0"})
}

func TestReplacingTargetUpdatesAirtimeCapabilityWithoutRestart(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	c.Add(Target{DeviceID: 7})
	p := c.pollers[7]
	c.Add(Target{DeviceID: 7, AirtimeSplit: true})

	p.mu.Lock()
	proved := p.target.AirtimeSplit
	p.mu.Unlock()
	if c.pollers[7] != p || !proved {
		t.Fatalf("target replacement restarted=%v airtime_split=%v", c.pollers[7] != p, proved)
	}
}

func TestRadioCacheRetainsOfflineLastKnownValuesAndMarksThemStale(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	c.Add(Target{DeviceID: 9})
	p := c.pollers[9]
	snap := Snapshot{At: now, radioInventory: []radio.InventoryRadio{{Key: "radio0", Band: "5g"}}}
	p.reconcileRadios(&snap)
	p.succeed(snap)
	status, known := c.RadioStatus(9)
	if !known || status.Stale || !status.LastPollOK || status.ObservedAt != now.UnixMilli() {
		t.Fatalf("fresh status=%+v known=%v", status, known)
	}

	now = now.Add(time.Minute)
	p.fail(context.Background(), Snapshot{DeviceID: 9, At: now, Err: errors.New("offline")})
	status, known = c.RadioStatus(9)
	states, statesKnown := c.Radios(9)
	if !known || !status.Stale || status.LastPollOK || status.ConsecutiveFailures != 1 ||
		!statesKnown || len(states) != 1 || states[0].Key != "radio0" ||
		states[0].InventoryObservedAt != time.Unix(100, 0).UnixMilli() {
		t.Fatalf("offline status=%+v states=%+v known=%v/%v", status, states, known, statesKnown)
	}
}

// mockPoll drives one poller through tick against the mock, so the decode,
// the caches and the next batch are the production ones.
type mockPoll struct {
	t     *testing.T
	ctx   context.Context
	admin *ubus.Client
	p     *poller
	rec   *recorder
}

func newMockPoll(t *testing.T) *mockPoll {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	m := &mockPoll{t: t, ctx: ctx, admin: admin, rec: newRecorder()}
	m.call("reset", nil)
	t.Cleanup(func() { _ = admin.Call(ctx, "__test", "reset", nil, nil) })
	m.p = newPoller(New(m.rec, fastOptions()), Target{DeviceID: 1, MAC: "aa", Name: "ap", Connect: mockConnect(t)})
	return m
}

func (m *mockPoll) call(method string, args any) {
	m.t.Helper()
	if err := m.admin.Call(m.ctx, "__test", method, args, nil); err != nil {
		m.t.Fatalf("__test.%s: %v", method, err)
	}
}

func (m *mockPoll) denyWirelessDevices(deny bool) {
	m.t.Helper()
	pairs := []map[string]string{}
	if deny {
		pairs = append(pairs, map[string]string{"object": "luci-rpc", "method": "getWirelessDevices"})
	}
	m.call("set_acl_gap", map[string]any{"pairs": pairs})
}

// discovery makes the next poll run both discovery reads, or neither (no
// cadence, apply re-read or inventory retry due).
func (m *mockPoll) discovery(due bool) {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	if due {
		m.p.ifaceAt = time.Time{}
		return
	}
	m.p.ifaceAt, m.p.ifaceRefetchAt, m.p.inventoryRetryAt = time.Now(), time.Time{}, time.Time{}
}

func (m *mockPoll) poll() Snapshot {
	m.t.Helper()
	m.p.tick(m.ctx)
	snap := m.rec.next(m.t, 5*time.Second)
	if snap.Err != nil {
		m.t.Fatalf("poll failed: %v", snap.Err)
	}
	return snap
}

func radioSplit(s Snapshot) (map[string]int, bool) {
	got, ok := s.RadioClients()
	out := map[string]int{}
	for _, r := range got {
		out[r.Key] = r.Clients
	}
	return out, ok
}

func askedAP(s Snapshot, iface string) bool {
	for _, ap := range s.APs {
		if ap.Iface == iface {
			return true
		}
	}
	return false
}

// steadyPerBSS polls past first discovery and returns the mock's clients per
// BSS, with wlan0 on radio0 and wlan1 on radio1 each counted once. Each BSS
// lists its own stations (distinct_bss_stations), so a BSS added later adds
// its clients rather than repeating a roaming station.
func (m *mockPoll) steadyPerBSS() (Snapshot, int) {
	m.t.Helper()
	m.call("distinct_bss_stations", map[string]any{"on": true})
	m.poll() // discovery: nothing cached yet, so no hostapd reads
	steady := m.poll()
	got, ok := radioSplit(steady)
	if !ok || got["radio0"] == 0 {
		m.t.Fatalf("steady poll split = %v known=%v", got, ok)
	}
	return steady, got["radio0"]
}

// A BSS that only getWirelessDevices names (iwinfo.devices is refused on the
// poll that finds it) is asked about from the next poll on, including a poll
// that runs neither discovery read, and no poll in between publishes a count
// short of it.
func TestBSSNamedOnlyByWirelessDevicesIsCountedFromTheNextPoll(t *testing.T) {
	m := newMockPoll(t)
	_, n := m.steadyPerBSS()

	m.call("add_wifi_iface", map[string]any{
		"radio": "radio1", "ifname": "wlan1-1", "section": "guest", "mode": "ap",
	})
	m.call("set_acl_gap", map[string]any{
		"pairs": []map[string]string{{"object": "iwinfo", "method": "devices"}},
	})
	m.discovery(true)
	found := m.poll()
	if askedAP(found, "wlan1-1") {
		t.Fatal("the batch asked about a BSS before any discovery named it")
	}
	if got, ok := found.RadioClients(); ok {
		t.Fatalf("discovery poll published %v, short of the BSS it just found", got)
	}
	if total, ok := found.ClientCount(); ok {
		t.Fatalf("discovery poll published a total of %d, short of the BSS it just found", total)
	}

	// The next poll runs no discovery read: only the caches say wlan1-1 exists.
	m.call("set_acl_gap", map[string]any{"pairs": []any{}})
	m.discovery(false)
	next := m.poll()
	if next.radioInventoryAsked || next.IfacesFresh {
		t.Fatal("fixture: the follow-up poll was meant to skip both discovery reads")
	}
	if !askedAP(next, "wlan1-1") {
		t.Fatalf("the follow-up poll did not ask hostapd.wlan1-1 (asked %v)", next.APs)
	}
	if got, ok := radioSplit(next); !ok || got["radio0"] != n || got["radio1"] != 2*n {
		t.Fatalf("follow-up split = %v known=%v, want radio0=%d and radio1=%d with wlan1-1 counted", got, ok, n, 2*n)
	}
	if total, ok := next.ClientCount(); !ok || total != 3*n {
		t.Fatalf("follow-up total = %d known=%v, want %d", total, ok, 3*n)
	}
}

// A station reconfigured as an AP under the same runtime name, on a poll
// whose getWirelessDevices read fails while iwinfo.devices answers. The old
// "sta" mode must not exclude it from later polls that run no discovery read:
// that skipped the BSS and published the rest as the whole count (zero, when
// it was the only one).
func TestStaleStationModeDoesNotHideAnAPUnderTheSameName(t *testing.T) {
	m := newMockPoll(t)
	m.call("add_wifi_iface", map[string]any{
		"radio": "radio1", "ifname": "wlan1-1", "section": "uplink", "mode": "sta",
	})
	steady, n := m.steadyPerBSS()
	if askedAP(steady, "wlan1-1") {
		t.Fatal("fixture: a known station was asked of hostapd")
	}

	m.call("set_wifi_iface_mode", map[string]any{"ifname": "wlan1-1", "mode": "ap"})
	m.denyWirelessDevices(true)
	m.discovery(true)
	failed := m.poll()
	if !failed.IfacesFresh || failed.radioInventoryOK {
		t.Fatal("fixture: iwinfo.devices was meant to answer and getWirelessDevices to fail")
	}
	if total, ok := failed.ClientCount(); ok {
		t.Fatalf("the poll that listed wlan1-1 without asking it published a total of %d", total)
	}
	m.p.mu.Lock()
	retry := m.p.inventoryRetryAt
	m.p.mu.Unlock()
	if retry.IsZero() {
		t.Fatal("a failed inventory read after a good one scheduled no retry")
	}

	// A poll that runs neither discovery read, as one would if the retry
	// were not due yet.
	m.denyWirelessDevices(false)
	m.discovery(false)
	next := m.poll()
	if next.radioInventoryAsked || next.IfacesFresh {
		t.Fatal("fixture: the follow-up poll was meant to skip both discovery reads")
	}
	if !askedAP(next, "wlan1-1") {
		t.Fatalf("the stale station mode still kept hostapd.wlan1-1 out of the batch (asked %v)", next.APs)
	}
	if total, ok := next.ClientCount(); !ok || total != 3*n {
		t.Fatalf("follow-up total = %d known=%v, want %d with wlan1-1 counted", total, ok, 3*n)
	}
	if got, ok := radioSplit(next); ok {
		t.Fatalf("follow-up published split %v from an inventory whose last read failed", got)
	}

	// The retry re-reads the inventory alone (no topology cycle), once, and
	// brings the split back.
	m.p.mu.Lock()
	m.p.inventoryRetryAt = retry
	m.p.mu.Unlock()
	retried := m.poll()
	if !retried.radioInventoryOK || retried.Topology.Cycle {
		t.Fatalf("the scheduled retry: inventory read=%v, topology cycle=%v; want the inventory alone",
			retried.radioInventoryOK, retried.Topology.Cycle)
	}
	m.p.mu.Lock()
	pending := m.p.inventoryRetryAt
	m.p.mu.Unlock()
	if !pending.IsZero() {
		t.Fatal("the retry was not consumed by its attempt")
	}
	if got, ok := radioSplit(retried); !ok || got["radio0"] != n || got["radio1"] != 2*n {
		t.Fatalf("split after the retry = %v known=%v, want radio0=%d radio1=%d", got, ok, n, 2*n)
	}
}

// The same station turned AP, on a poll whose discovery reads BOTH fail. That
// batch was built from the cached modes, which still call wlan1-1 a station,
// so it was not asked; nothing on the poll can vouch for leaving it out, and
// the total (zero, when it is the only BSS) must not be published.
func TestFailedDiscoveryDoesNotVouchForACachedModeExclusion(t *testing.T) {
	both := []map[string]string{
		{"object": "iwinfo", "method": "devices"},
		{"object": "luci-rpc", "method": "getWirelessDevices"},
	}
	t.Run("short total", func(t *testing.T) {
		m := newMockPoll(t)
		m.call("add_wifi_iface", map[string]any{
			"radio": "radio1", "ifname": "wlan1-1", "section": "uplink", "mode": "sta",
		})
		steady, n := m.steadyPerBSS()
		if total, ok := steady.ClientCount(); !ok || total != 2*n || askedAP(steady, "wlan1-1") {
			t.Fatalf("fixture: steady total = %d known=%v, want %d without the station", total, ok, 2*n)
		}
		m.call("set_wifi_iface_mode", map[string]any{"ifname": "wlan1-1", "mode": "ap"})
		m.call("set_acl_gap", map[string]any{"pairs": both})
		m.discovery(true)
		failed := m.poll()
		if failed.IfacesFresh || failed.radioInventoryOK || !failed.APsFresh || askedAP(failed, "wlan1-1") {
			t.Fatal("fixture: both discovery reads were meant to fail, the asked BSSes to answer, wlan1-1 to be skipped")
		}
		if total, ok := failed.ClientCount(); ok {
			t.Fatalf("published a total of %d, short of the BSS the cached mode skipped", total)
		}
		if got, ok := failed.RadioClients(); ok {
			t.Fatalf("published split %v, short of the BSS the cached mode skipped", got)
		}
		if _, complete := failed.LiveStations(); complete {
			t.Fatal("live stations claimed complete, short of the BSS the cached mode skipped")
		}
	})
	t.Run("false zero", func(t *testing.T) {
		m := newMockPoll(t)
		m.call("disable_radios", nil)
		m.call("add_wifi_iface", map[string]any{
			"radio": "radio1", "ifname": "wlan1-1", "section": "uplink", "mode": "sta",
		})
		m.poll() // discovery
		steady := m.poll()
		if total, ok := steady.ClientCount(); !ok || total != 0 || askedAP(steady, "wlan1-1") {
			t.Fatalf("fixture: a station-only device's total = %d known=%v, want a known 0", total, ok)
		}
		m.call("set_wifi_iface_mode", map[string]any{"ifname": "wlan1-1", "mode": "ap"})
		m.call("set_acl_gap", map[string]any{"pairs": both})
		m.discovery(true)
		failed := m.poll()
		if failed.IfacesFresh || failed.radioInventoryOK || askedAP(failed, "wlan1-1") {
			t.Fatal("fixture: both discovery reads were meant to fail and wlan1-1 to be skipped")
		}
		if total, ok := failed.ClientCount(); ok {
			t.Fatalf("published a known total of %d for an AP nobody asked", total)
		}
		if got, ok := failed.RadioClients(); ok {
			t.Fatalf("published split %v for an AP nobody asked", got)
		}
	})
}

// A device whose iwinfo.devices once answered with an empty list (radios
// off) and whose getWirelessDevices is refused: its first BSS comes up, and
// at the next scheduled discovery both reads fail. The batch, built from the
// empty cache, asks no hostapd object; that is not "asked, and there are
// none", so neither a zero nor an empty split may be published.
func TestFailedDiscoveryDoesNotTurnACachedEmptyListIntoZero(t *testing.T) {
	m := newMockPoll(t)
	m.call("disable_radios", nil)
	m.denyWirelessDevices(true)
	m.poll() // discovery: an empty interface list
	steady := m.poll()
	if total, ok := steady.ClientCount(); !ok || total != 0 {
		t.Fatalf("fixture: a device with no BSS = %d known=%v, want a known 0", total, ok)
	}
	m.call("add_wifi_iface", map[string]any{
		"radio": "radio1", "ifname": "wlan1-1", "section": "guest", "mode": "ap",
	})
	m.call("set_acl_gap", map[string]any{"pairs": []map[string]string{
		{"object": "iwinfo", "method": "devices"},
		{"object": "luci-rpc", "method": "getWirelessDevices"},
	}})
	// Due by its cadence: the empty list is old, not forgotten.
	m.p.mu.Lock()
	m.p.ifaceAt = time.Now().Add(-rediscoverInterval - time.Second)
	m.p.mu.Unlock()
	failed := m.poll()
	if !failed.ifacesAsked || failed.IfacesFresh || failed.radioInventoryOK || !failed.APsFresh || len(failed.APs) != 0 {
		t.Fatal("fixture: both discovery reads were meant to be asked and fail, with no hostapd read in the batch")
	}
	if total, ok := failed.ClientCount(); ok {
		t.Fatalf("published a known total of %d from a list nothing re-checked", total)
	}
	if got, ok := failed.RadioClients(); ok {
		t.Fatalf("published split %v from a list nothing re-checked", got)
	}
	if _, complete := failed.LiveStations(); complete {
		t.Fatal("live stations claimed complete from a list nothing re-checked")
	}
}

// The same empty cache, with the failed discovery made due by an apply's
// settle deadline. That deadline is consumed by the attempt, and the poll
// after it is not due any discovery by cadence: it must still not turn the
// unconfirmed empty list into a known zero. It re-asks discovery, and once
// iwinfo.devices answers the next batch counts the new BSS.
func TestFailedSettleDiscoveryKeepsCountsUnknownUntilARead(t *testing.T) {
	m := newMockPoll(t)
	m.call("disable_radios", nil)
	m.denyWirelessDevices(true)
	m.poll() // discovery: an empty interface list
	m.discovery(false)
	steady := m.poll()
	if total, ok := steady.ClientCount(); !ok || total != 0 {
		t.Fatalf("fixture: a device with no BSS = %d known=%v, want a known 0", total, ok)
	}
	m.call("add_wifi_iface", map[string]any{
		"radio": "radio1", "ifname": "wlan1-1", "section": "guest", "mode": "ap",
	})
	refuseBoth := []map[string]string{
		{"object": "iwinfo", "method": "devices"},
		{"object": "luci-rpc", "method": "getWirelessDevices"},
	}
	m.call("set_acl_gap", map[string]any{"pairs": refuseBoth})
	m.p.mu.Lock()
	m.p.ifaceRefetchAt = time.Now().Add(-time.Second)
	m.p.mu.Unlock()
	settled := m.poll()
	if !settled.ifacesAsked || settled.IfacesFresh || settled.radioInventoryOK {
		t.Fatal("fixture: the settle re-read was meant to ask both discovery reads and have both fail")
	}
	if _, ok := settled.ClientCount(); ok {
		t.Fatal("the failed settle poll published a known total")
	}

	next := m.poll()
	if total, ok := next.ClientCount(); ok {
		t.Fatalf("the poll after a failed settle read published a known total of %d", total)
	}
	if got, ok := next.RadioClients(); ok {
		t.Fatalf("the poll after a failed settle read published split %v", got)
	}
	if _, complete := next.LiveStations(); complete {
		t.Fatal("the poll after a failed settle read claimed complete stations")
	}
	if !next.ifacesAsked {
		t.Fatal("an unconfirmed list was not re-asked")
	}
	// The second consecutive failure starts a backoff: the poll in it asks
	// neither discovery read, and coverage is still unknown, not assumed.
	cooling := m.poll()
	if cooling.ifacesAsked || cooling.radioInventoryAsked {
		t.Fatal("a discovery read was re-asked during the backoff after two failures")
	}
	if total, ok := cooling.ClientCount(); ok {
		t.Fatalf("a poll during the discovery backoff published a known total of %d", total)
	}
	if got, ok := cooling.RadioClients(); ok {
		t.Fatalf("a poll during the discovery backoff published split %v", got)
	}

	m.call("set_acl_gap", map[string]any{"pairs": refuseBoth[1:]})
	m.p.mu.Lock()
	m.p.discoveryRetryAt = time.Now().Add(-time.Second) // the backoff has run out
	m.p.mu.Unlock()
	if found := m.poll(); !found.IfacesFresh {
		t.Fatal("fixture: iwinfo.devices was meant to answer")
	}
	counted := m.poll()
	if !askedAP(counted, "wlan1-1") {
		t.Fatal("the BSS iwinfo.devices found was not asked")
	}
	if _, ok := counted.ClientCount(); !ok {
		t.Fatal("a batch asking every listed BSS after discovery answered left the total unknown")
	}
}

// The same empty cache, with the only discovery read due being the scheduled
// getWirelessDevices retry, and the batch carrying it failing whole (here, a
// held call running past the poll's deadline). The retry is consumed by that
// attempt, so without the failed attempt recorded the next successful poll
// would be due no discovery, ask no BSS and publish a known zero.
func TestFailedBatchCarryingDiscoveryKeepsCountsUnknown(t *testing.T) {
	m := newMockPoll(t)
	m.call("disable_radios", nil)
	m.poll() // discovery: an empty interface list
	m.discovery(false)
	steady := m.poll()
	if total, ok := steady.ClientCount(); !ok || total != 0 {
		t.Fatalf("fixture: a device with no BSS = %d known=%v, want a known 0", total, ok)
	}
	m.call("add_wifi_iface", map[string]any{
		"radio": "radio1", "ifname": "wlan1-1", "section": "guest", "mode": "ap",
	})
	m.p.mu.Lock()
	before := map[string]int64{}
	for _, r := range m.p.radios {
		before[r.Key] = r.InterfacesSince
	}
	m.p.inventoryRetryAt = time.Now().Add(-time.Second)
	m.p.mu.Unlock()
	if len(before) == 0 {
		t.Fatal("fixture: no radio span before the failed batch")
	}
	m.call("hold", map[string]any{"object": "luci-rpc", "method": "getWirelessDevices"})
	short, cancel := context.WithTimeout(m.ctx, 300*time.Millisecond)
	m.p.tick(short)
	cancel()
	m.call("release_hold", nil)
	if failed := m.rec.next(t, 5*time.Second); failed.Err == nil || !failed.radioInventoryAsked {
		t.Fatalf("fixture: the batch carrying the inventory retry was meant to fail whole: err=%v asked=%v",
			failed.Err, failed.radioInventoryAsked)
	}

	next := m.poll()
	if total, ok := next.ClientCount(); ok {
		t.Fatalf("the poll after a failed batch published a known total of %d", total)
	}
	if got, ok := next.RadioClients(); ok {
		t.Fatalf("the poll after a failed batch published split %v", got)
	}
	if _, complete := next.LiveStations(); complete {
		t.Fatal("the poll after a failed batch claimed complete stations")
	}
	if !next.ifacesAsked || !next.IfacesFresh {
		t.Fatal("the list the failed batch left unconfirmed was not re-read")
	}
	counted := m.poll()
	if !askedAP(counted, "wlan1-1") {
		t.Fatal("the BSS the re-read found was not asked")
	}
	if _, ok := counted.ClientCount(); !ok {
		t.Fatal("a batch asking every listed BSS left the total unknown")
	}
	// The inventory read after the failed batch starts every radio's mapping
	// span afresh: the failed batch cannot vouch for the mapping across it.
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	for _, r := range m.p.radios {
		if old, ok := before[r.Key]; ok && old > 0 && r.InterfacesSince == old {
			t.Errorf("%s: the mapping span from %d bridged the failed batch", r.Key, old)
		}
	}
}

// The second look after an apply is attempted once. With iwinfo.devices
// refused it never answers, and that must not keep the topology reads due on
// every poll after it.
func TestApplySettleReReadIsConsumedWhenAttempted(t *testing.T) {
	m := newMockPoll(t)
	m.steadyPerBSS()
	m.call("set_acl_gap", map[string]any{"pairs": []map[string]string{{"object": "iwinfo", "method": "devices"}}})
	m.p.mu.Lock()
	m.p.ifaceRefetchAt = time.Now().Add(-time.Second)
	m.p.mu.Unlock()
	settled := m.poll()
	if !settled.Topology.Cycle || settled.IfacesFresh {
		t.Fatal("fixture: the settle re-read was meant to run the topology reads with iwinfo.devices refused")
	}
	if next := m.poll(); next.Topology.Cycle {
		t.Fatal("the topology reads ran again on the poll after the settle re-read")
	}
}

// The reverse: an AP reconfigured as a station under the same name. The
// discovery poll's batch was built from the old modes and asks it; once the
// same poll's getWirelessDevices reply says it is a station, nothing its
// hostapd object answered may count, carry a band or reach telemetry. Run on
// the focused tier, so the per-client assoclist answer (Stations) and its
// completeness record (AssocAnswered) must be withdrawn too.
func TestFreshStationModeWithholdsAnAPReadUnderTheOldMode(t *testing.T) {
	m := newMockPoll(t)
	m.call("add_wifi_iface", map[string]any{
		"radio": "radio1", "ifname": "wlan1-1", "section": "guest", "mode": "ap",
	})
	release := m.p.addFocus()
	defer release()
	focusedOn := func(s Snapshot, iface string) (stations, answered bool) {
		for _, st := range s.Stations {
			stations = stations || st.Iface == iface
		}
		return stations, s.AssocAnswered[iface]
	}
	steady, n := m.steadyPerBSS()
	if total, ok := steady.ClientCount(); !ok || total != 3*n || !askedAP(steady, "wlan1-1") {
		t.Fatalf("fixture: steady total = %d known=%v, want %d with wlan1-1 asked", total, ok, 3*n)
	}
	if stations, answered := focusedOn(steady, "wlan1-1"); !stations || !answered {
		t.Fatalf("fixture: the focused poll was meant to read wlan1-1's assoclist: stations=%v answered=%v", stations, answered)
	}

	m.call("set_wifi_iface_mode", map[string]any{"ifname": "wlan1-1", "mode": "sta"})
	m.discovery(true)
	changed := m.poll()
	if !changed.radioInventoryOK || !changed.apsContradicted {
		t.Fatal("fixture: the discovery poll was meant to read modes and still get an answer from hostapd.wlan1-1")
	}
	if stations, answered := focusedOn(changed, "wlan1-1"); stations || answered {
		t.Fatalf("the focused read of a BSS this poll calls a station survived: stations=%v answered=%v", stations, answered)
	}
	if askedAP(changed, "wlan1-1") {
		t.Fatal("the snapshot kept the answer of a BSS this poll calls a station")
	}
	if total, ok := changed.ClientCount(); ok {
		t.Fatalf("published a total of %d with a BSS this poll calls a station", total)
	}
	if got, ok := changed.RadioClients(); ok {
		t.Fatalf("published split %v with a BSS this poll calls a station", got)
	}
	stations, complete := changed.LiveStations()
	if complete {
		t.Fatal("live stations claimed complete with a contradicted BSS")
	}
	for mac, sightings := range stations {
		for _, st := range sightings {
			if st.Iface == "wlan1-1" {
				t.Fatalf("%s was sighted on a BSS this poll calls a station", mac)
			}
		}
	}

	next := m.poll()
	if askedAP(next, "wlan1-1") {
		t.Fatal("the poll after the mode change still asked the station")
	}
	if total, ok := next.ClientCount(); !ok || total != 2*n {
		t.Fatalf("next total = %d known=%v, want %d", total, ok, 2*n)
	}
}

func TestDeniedRadioInventoryRefreshIsStaleDespiteHealthyRequiredPoll(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	c.Add(Target{DeviceID: 10})
	p := c.pollers[10]
	initial := Snapshot{At: now, radioInventoryAsked: true, radioInventoryOK: true,
		radioInventory: []radio.InventoryRadio{{Key: "radio0", Band: "5g"}}}
	p.reconcileRadios(&initial)
	p.succeed(initial)

	now = now.Add(time.Minute)
	denied := Snapshot{At: now, radioInventoryAsked: true}
	p.reconcileRadios(&denied)
	p.succeed(denied)
	if !denied.RadiosStale {
		t.Fatal("snapshot carrying the failed optional refresh claimed current radio mapping")
	}

	status, known := c.RadioStatus(10)
	states, statesKnown := c.Radios(10)
	if !known || !statesKnown || len(states) != 1 || states[0].Key != "radio0" {
		t.Fatalf("last-known inventory was not retained: status=%+v states=%+v", status, states)
	}
	if !status.LastPollOK || status.ConsecutiveFailures != 0 || !status.Stale ||
		status.LastSourceAttemptOK || status.LastSourceAttemptAt != now.UnixMilli() ||
		status.ObservedAt != time.Unix(100, 0).UnixMilli() {
		t.Fatalf("optional source failure collapsed into required poll status: %+v", status)
	}
}

func TestSnapshotMarksOverdueRadioInventoryStale(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	p := &poller{c: c}
	fresh := Snapshot{At: now, radioInventory: []radio.InventoryRadio{{Key: "radio0"}}}
	p.reconcileRadios(&fresh)
	if fresh.RadiosStale {
		t.Fatal("fresh inventory marked stale")
	}
	now = now.Add(rediscoverInterval)
	overdue := Snapshot{At: now}
	p.reconcileRadios(&overdue)
	if !overdue.RadiosStale || len(overdue.Radios) != 1 {
		t.Fatalf("overdue snapshot stale=%v radios=%+v", overdue.RadiosStale, overdue.Radios)
	}
}

// InterfacesSince stays at the first of consecutive reads that agree on a
// radio's interface names, and restarts when they change.
func TestRadioInterfacesSinceRestartsWhenTheNamesChange(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	p := &poller{c: c}
	read := func(names ...string) radio.LiveState {
		item := radio.InventoryRadio{Key: "radio0", Band: "5g"}
		for _, name := range names {
			item.Interfaces = append(item.Interfaces, radio.Interface{Name: name, Mode: "ap"})
		}
		snap := Snapshot{At: now, radioInventory: []radio.InventoryRadio{item}}
		p.reconcileRadios(&snap)
		return p.radios[0]
	}
	first := read("phy0-ap0", "phy0-ap1")
	now = now.Add(rediscoverInterval)
	same := read("phy0-ap1", "phy0-ap0")
	if same.InterfacesSince != first.InventoryObservedAt || same.InventoryObservedAt != now.UnixMilli() {
		t.Fatalf("unchanged names: since %d observed %d, want since %d", same.InterfacesSince, same.InventoryObservedAt, first.InventoryObservedAt)
	}
	now = now.Add(rediscoverInterval)
	if moved := read("phy1-ap0", "phy0-ap1"); moved.InterfacesSince != now.UnixMilli() {
		t.Fatalf("changed names: since %d, want %d", moved.InterfacesSince, now.UnixMilli())
	}
}

// A failed inventory read, or a radio added or removed, restarts every radio's
// span: neither can vouch for the mapping across the change.
func TestRadioInterfacesSinceRestartsAfterAFailedReadOrARadioSetChange(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	p := &poller{c: c}
	item := func(key, iface string) radio.InventoryRadio {
		return radio.InventoryRadio{Key: key, Band: "5g", Interfaces: []radio.Interface{{Name: iface, Mode: "ap"}}}
	}
	read := func(items ...radio.InventoryRadio) int64 {
		snap := Snapshot{At: now, radioInventoryAsked: true, radioInventoryOK: true, radioInventory: items}
		p.reconcileRadios(&snap)
		return p.radios[0].InterfacesSince
	}
	both := []radio.InventoryRadio{item("radio0", "phy0-ap0"), item("radio1", "phy1-ap0")}
	start := read(both...)
	now = now.Add(rediscoverInterval)
	if since := read(both...); since != start {
		t.Fatalf("unchanged: since %d, want %d", since, start)
	}

	now = now.Add(rediscoverInterval)
	failed := Snapshot{At: now, radioInventoryAsked: true}
	p.reconcileRadios(&failed)
	now = now.Add(rediscoverInterval)
	if since := read(both...); since != now.UnixMilli() {
		t.Fatalf("after a failed read: since %d, want %d", since, now.UnixMilli())
	}

	now = now.Add(rediscoverInterval)
	if since := read(both[0]); since != now.UnixMilli() {
		t.Fatalf("radio1 removed: radio0 since %d, want %d", since, now.UnixMilli())
	}
	now = now.Add(rediscoverInterval)
	if since := read(both...); since != now.UnixMilli() {
		t.Fatalf("radio1 added back: radio0 since %d, want %d", since, now.UnixMilli())
	}
}

func TestRadioCachePreservesSuccessBetweenCadencesAndFailureBecomesUnknown(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	c.Add(Target{DeviceID: 7})
	p := c.pollers[7]

	first := Snapshot{radioInventory: []radio.InventoryRadio{{
		Key: "radio0", Band: "5g", Interfaces: []radio.Interface{{Name: "phy0-ap0", Mode: "ap"}},
	}}}
	p.reconcileRadios(&first)
	states, known := c.Radios(7)
	if !known || len(states) != 1 || states[0].Key != "radio0" || states[0].FrequenciesKnown {
		t.Fatalf("initial cache=%+v known=%v; want stable radio with unknown channels", states, known)
	}

	unrestricted := false
	success := Snapshot{
		radioFrequencyAsked: map[string]bool{"radio0": true},
		radioFrequencies: map[string][]radio.Frequency{"radio0": {{
			Band: "5g", Channel: 36, MHz: 5180, Restricted: &unrestricted,
		}}},
	}
	p.reconcileRadios(&success)
	states, _ = c.Radios(7)
	if !states[0].FrequenciesKnown || len(states[0].Frequencies) != 1 {
		t.Fatalf("successful frequency cache=%+v", states[0])
	}

	// A normal poll with no slow radio work carries the last proved answer.
	var ordinary Snapshot
	p.reconcileRadios(&ordinary)
	states, _ = c.Radios(7)
	if !states[0].FrequenciesKnown || len(states[0].Frequencies) != 1 {
		t.Fatalf("ordinary poll discarded cached frequencies: %+v", states[0])
	}

	// API callers get a deep copy, not aliases into the poller's cache.
	*states[0].Frequencies[0].Restricted = true
	states[0].Interfaces[0].Name = "mutated"
	states, _ = c.Radios(7)
	if *states[0].Frequencies[0].Restricted || states[0].Interfaces[0].Name != "phy0-ap0" {
		t.Fatalf("caller mutated radio cache: %+v", states[0])
	}

	// The next slow attempt was unavailable: absence is unknown, not an empty
	// list and not a stale enabled-channel verdict.
	failed := Snapshot{radioFrequencyAsked: map[string]bool{"radio0": true}}
	p.reconcileRadios(&failed)
	states, _ = c.Radios(7)
	if states[0].FrequenciesKnown || len(states[0].Frequencies) != 0 {
		t.Fatalf("unavailable freqlist did not become unknown: %+v", states[0])
	}

	empty := Snapshot{radioInventory: []radio.InventoryRadio{}}
	p.reconcileRadios(&empty)
	if states, known = c.Radios(7); !known || len(states) != 0 {
		t.Fatalf("proved empty inventory=%+v known=%v", states, known)
	}
}
