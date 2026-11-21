package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/render"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// The whole report from the site model and the last poll: desired comes from
// the renderer (so a WPA2-PSK WLAN without the 802.11r acknowledgement wants r
// off), read back from getWirelessDevices, and nothing contacts the device. A
// section the controller owns and the render no longer wants is listed as
// pending removal while the device still reports it, and drifts.
func TestRoamingStatusReportFromSiteAndPoll(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	caps := capability.NewRegistry()
	caps.Radios = []capability.Radio{{Section: "radio0", Device: "radio0", Band: "5g"}}
	blob, _ := json.Marshal(caps)
	at := int64(1)
	// Unreachable on purpose: the report must not need the device.
	dev := &store.Device{MAC: "02:00:00:00:0e:01", Host: "127.0.0.1:1", Name: "lounge", Scheme: "http",
		Role: "ap", AdoptedAt: &at, CapsJSON: string(blob)}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	net := &model.Network{Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Enabled: true}
	if err := d.Store.SaveNetwork(ctx, net); err != nil {
		t.Fatal(err)
	}
	grp := &model.APGroup{Name: "aps", DeviceIDs: []int64{dev.ID}}
	if err := d.Store.SaveGroup(ctx, grp); err != nil {
		t.Fatal(err)
	}
	w := &model.WLAN{SSID: "Home", NetworkID: net.ID, GroupID: grp.ID, Enabled: true,
		Bands:    []model.Band{model.Band5G},
		Security: model.Security{Mode: model.SecPSK2, Key: "long-enough-key"},
		Roaming:  model.Roaming{FT: true, KV: true}}
	if err := d.Store.SaveWLAN(ctx, w); err != nil {
		t.Fatal(err)
	}
	// Disabled since its last apply: the section is still on the device.
	gone := &model.WLAN{SSID: "Old", NetworkID: net.ID, GroupID: grp.ID, Enabled: false,
		Bands:    []model.Band{model.Band5G},
		Security: model.Security{Mode: model.SecPSK2, Key: "long-enough-key"},
		Roaming:  model.Roaming{KV: true}}
	if err := d.Store.SaveWLAN(ctx, gone); err != nil {
		t.Fatal(err)
	}
	section := render.NamePrefix + "_wlan" + strconv.Itoa(w.ID) + "_radio0"
	goneSection := render.NamePrefix + "_wlan" + strconv.Itoa(gone.ID) + "_radio0"
	// A WLAN deleted from the settings since its last apply: its section is
	// still on the device and owned, so it stays listed under the SSID the
	// device reports for it.
	deletedSection := render.NamePrefix + "_wlan99_radio0"
	if err := d.Store.RecordOwned(ctx, []store.OwnedSection{
		{DeviceID: dev.ID, Config: "wireless", Section: section, AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: goneSection, AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: deletedSection, AppliedAt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	d.roaming.put(collector.Snapshot{DeviceID: dev.ID, At: time.Now(),
		WirelessRoaming: map[string]collector.RoamingConfig{
			section:        {FT: collector.FlagOff, RRM: collector.FlagOff, BTM: collector.FlagOn, SSID: "Home", Radio: "radio0", Mode: "ap"},
			goneSection:    {FT: collector.FlagOff, RRM: collector.FlagOn, BTM: collector.FlagOn, SSID: "Old", Radio: "radio0", Mode: "ap", Owned: true},
			deletedSection: {FT: collector.FlagOff, RRM: collector.FlagOn, BTM: collector.FlagOn, SSID: "Attic", Radio: "radio0", Mode: "ap"},
		},
		IfaceSections: map[string]string{"wlan0": section, "wlan0-1": goneSection},
		IfaceRadios:   map[string]string{"wlan0": "radio0", "wlan0-1": "radio0"}})

	res, err := d.RoamingStatusReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SSIDs) != 3 || len(res.SSIDs[0].APs) != 1 || len(res.SSIDs[1].APs) != 1 || len(res.SSIDs[2].APs) != 1 {
		t.Fatalf("report = %+v", res)
	}
	s := res.SSIDs[0]
	row := s.APs[0]
	if row.Desired != (api.RoamingFlags{R: flagOff, K: flagOn, V: flagOn}) || s.DesiredNote == "" {
		t.Errorf("desired %+v note %q", row.Desired, s.DesiredNote)
	}
	if row.ReadBack != (api.RoamingFlags{R: flagOff, K: flagOff, V: flagOn}) || row.Iface != "wlan0" || row.Band != "5g" {
		t.Errorf("read back %+v iface %q band %q", row.ReadBack, row.Iface, row.Band)
	}
	if s.Drift != driftYes || row.DriftReason != "Read back has k off; desired has k on." {
		t.Errorf("drift %q: %q", s.Drift, row.DriftReason)
	}

	old := res.SSIDs[1]
	if old.SSID != "Old" || !old.APs[0].PendingRemoval || old.Drift != driftYes || old.APs[0].Band != "5g" ||
		old.APs[0].Radio != "radio0" {
		t.Errorf("pending removal not reported: %+v", old)
	}
	if old.Desired != (api.RoamingFlags{R: flagUnknown, K: flagUnknown, V: flagUnknown}) || old.DesiredTally.Of != 0 {
		t.Errorf("a section the settings no longer want has desired values: %+v %+v", old.Desired, old.DesiredTally)
	}
	// No ownership marker in the read back: the section may have been
	// replaced by hand, so removal is not asserted.
	deleted := res.SSIDs[2]
	if deleted.WLANID != 99 || deleted.SSID != "Attic" || !deleted.APs[0].PendingRemoval || deleted.Drift != driftUnknown ||
		deleted.DesiredNote == "" {
		t.Errorf("a deleted WLAN's section still on the device was dropped or its removal asserted: %+v", deleted)
	}
}

// A device whose render leaves a WLAN undecided, or that owns a WLAN section
// the device does not list, makes that WLAN's comparison incomplete: another
// access point's match cannot become the SSID's "no".
func TestRoamingStatusReportIncompleteCoverage(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	caps := capability.NewRegistry()
	caps.Radios = []capability.Radio{{Section: "radio0", Device: "radio0", Band: "5g"}}
	blob, _ := json.Marshal(caps)
	at := int64(1)
	var devs []*store.Device
	for i, name := range []string{"hall", "loft"} {
		dev := &store.Device{MAC: "02:00:00:00:0e:0" + strconv.Itoa(i+1), Host: "127.0.0.1:1", Name: name,
			Scheme: "http", Role: "ap", AdoptedAt: &at, CapsJSON: string(blob)}
		if err := d.Store.UpsertDevice(ctx, dev); err != nil {
			t.Fatal(err)
		}
		devs = append(devs, dev)
	}
	net := &model.Network{Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Enabled: true}
	if err := d.Store.SaveNetwork(ctx, net); err != nil {
		t.Fatal(err)
	}
	// Only hall is in the group; loft carried the WLAN before and still owns
	// its section, which its read-back does not list.
	grp := &model.APGroup{Name: "aps", DeviceIDs: []int64{devs[0].ID}}
	if err := d.Store.SaveGroup(ctx, grp); err != nil {
		t.Fatal(err)
	}
	w := &model.WLAN{SSID: "Home", NetworkID: net.ID, GroupID: grp.ID, Enabled: true,
		Bands:    []model.Band{model.Band5G},
		Security: model.Security{Mode: model.SecSAE, Key: "long-enough-key"},
		Roaming:  model.Roaming{FT: true, KV: true}}
	if err := d.Store.SaveWLAN(ctx, w); err != nil {
		t.Fatal(err)
	}
	section := render.NamePrefix + "_wlan" + strconv.Itoa(w.ID) + "_radio0"
	if err := d.Store.RecordOwned(ctx, []store.OwnedSection{
		{DeviceID: devs[1].ID, Config: "wireless", Section: section, AppliedAt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	on := collector.RoamingConfig{FT: collector.FlagOn, RRM: collector.FlagOn, BTM: collector.FlagOn, SSID: "Home",
		Radio: "radio0", Mode: "ap"}
	d.roaming.put(collector.Snapshot{DeviceID: devs[0].ID, At: time.Now(),
		WirelessRoaming: map[string]collector.RoamingConfig{section: on}})
	d.roaming.put(collector.Snapshot{DeviceID: devs[1].ID, At: time.Now(),
		WirelessRoaming: map[string]collector.RoamingConfig{}})

	res, err := d.RoamingStatusReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SSIDs) != 1 {
		t.Fatalf("report = %+v", res)
	}
	s := res.SSIDs[0]
	if s.APs[0].Drift != driftNo {
		t.Fatalf("hall should match: %+v", s.APs[0])
	}
	if s.Drift != driftUnknown || len(s.NotCompared) != 1 || s.NotCompared[0].DeviceName != "loft" ||
		!strings.Contains(s.NotCompared[0].Reason, "does not list") {
		t.Errorf("an owned section the device does not list left the SSID at %q, not compared %+v", s.Drift, s.NotCompared)
	}
}

// A WLAN deleted from the settings whose only access point could not be
// compared is still listed, by its ID, as not compared there: skipping the
// device must not make the network it still carries vanish from the report.
func TestRoamingStatusReportListsADeletedWLANWhoseOnlyAPWasSkipped(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	at := int64(1)
	// No capability record: the report skips the device before it reads
	// anything back from it.
	dev := &store.Device{MAC: "02:00:00:00:0e:31", Host: "127.0.0.1:1", Name: "attic", Scheme: "http",
		Role: "ap", AdoptedAt: &at}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if err := d.Store.RecordOwned(ctx, []store.OwnedSection{
		{DeviceID: dev.ID, Config: "wireless", Section: render.NamePrefix + "_wlan77_radio0", AppliedAt: 1},
	}); err != nil {
		t.Fatal(err)
	}

	res, err := d.RoamingStatusReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].DeviceName != "attic" ||
		!strings.Contains(res.Skipped[0].Reason, "no capability record") {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	if len(res.SSIDs) != 1 {
		t.Fatalf("the deleted WLAN was dropped with its only access point: %+v", res.SSIDs)
	}
	s := res.SSIDs[0]
	if s.WLANID != 77 || s.SSID != "Deleted WLAN 77" || len(s.APs) != 0 || s.Drift != driftUnknown ||
		s.DesiredNote == "" {
		t.Errorf("deleted WLAN row = %+v", s)
	}
	if len(s.NotCompared) != 1 || s.NotCompared[0].DeviceName != "attic" ||
		s.NotCompared[0].Reason != res.Skipped[0].Reason {
		t.Errorf("not compared = %+v, want attic with the skip reason", s.NotCompared)
	}
}

// roamingSnap is one answered poll of wlan0. Its uptime keeps pace with the
// clock (booted at the epoch), so successive polls are one boot.
func roamingSnap(at time.Time, bssid string, nr *uint64) collector.Snapshot {
	ap := collector.AP{Iface: "wlan0", BSSID: bssid, SSID: "Home"}
	if nr != nil {
		ap.RRM = &collector.RRMCounters{NeighborReportTx: *nr}
	}
	return collector.Snapshot{DeviceID: 1, At: at, AnsweredBy: at, APs: []collector.AP{ap}, Uptime: at.Unix()}
}

// A reboot between two answered polls ends every run: the counter restarted
// and may have climbed back past its old value.
func TestRoamingStoreEndsRunsAtAReboot(t *testing.T) {
	t0 := time.Unix(100_000, 0)
	poll := func(after time.Duration, uptime int64, nr uint64) collector.Snapshot {
		s := roamingSnap(t0.Add(after), "b1", u64(nr))
		s.UptimeUnknown, s.Uptime = false, uptime
		return s
	}
	var m roamingStore
	m.put(poll(0, 5_000, 9))
	m.put(poll(time.Minute, 5_060, 10))
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Fatal("fixture: the rise was not counted")
	}
	// Rebooted 30 s ago and already past the old count.
	m.put(poll(2*time.Minute, 30, 12))
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.rrm.NeighborReportTx != 12 {
		t.Errorf("a rise survived a reboot, or the new baseline was not kept: %+v", b)
	}
	// Uptime that keeps pace with the clock is the same boot.
	m.put(poll(3*time.Minute, 90, 13))
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Error("a rise within one boot after the reboot was not counted")
	}

	// A second reboot inside the slack: the boot time moves by 25 s, under the
	// slack, but the uptime went down.
	m.put(poll(3*time.Minute+20*time.Second, 85, 14))
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.rrm.NeighborReportTx != 14 {
		t.Errorf("a rise survived an uptime that went down: %+v", b)
	}

	// A quick reboot whose uptime still rose: 25 s after an uptime of 8 s, an
	// uptime of 12 s. The boot time moved by 21 s, under the slack, but the
	// device has not been up since the last poll.
	m = roamingStore{}
	m.put(poll(0, 5, 9))
	m.put(poll(3*time.Second, 8, 10))
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Fatal("fixture: the rise within one boot was not counted")
	}
	m.put(poll(28*time.Second, 12, 15))
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.rrm.NeighborReportTx != 15 {
		t.Errorf("a rise survived a reboot whose uptime rose: %+v", b)
	}

	// A reboot four seconds after the last sample, 60 s before the next one,
	// which reads 56 s: the uptime rose, covers the gap with the old slop and
	// moved the boot time by under the slack. The latest boot it allows is
	// after the last poll began.
	m = roamingStore{}
	m.put(poll(-10*time.Second, 10, 8))
	m.put(poll(0, 20, 9))
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Fatal("fixture: the rise within one boot was not counted")
	}
	m.put(poll(time.Minute, 56, 15))
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.rrm.NeighborReportTx != 15 {
		t.Errorf("a rise survived a reboot just after the last sample: %+v", b)
	}

	// The same boot, read late: a slow batch answers system.info 9 s after
	// the poll began. The run goes on.
	m = roamingStore{}
	m.put(poll(0, 1_000, 9))
	slow := poll(time.Minute, 1_069, 10)
	slow.Duration, slow.AnsweredBy = 10*time.Second, slow.At.Add(10*time.Second)
	m.put(slow)
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Error("a slow poll on the same boot ended the run")
	}
	// Rebooted a second after the last sample, and read late in a slow poll:
	// 68 s, boot time moved 12 s. Only the time the batch returned shows the
	// boot came after the last poll began.
	m = roamingStore{}
	m.put(poll(0, 20, 9))
	late := poll(time.Minute, 68, 15)
	late.Duration, late.AnsweredBy = 10*time.Second, late.At.Add(10*time.Second)
	m.put(late)
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() {
		t.Errorf("a rise survived a reboot read late in a slow poll: %+v", b)
	}
	// The same, with the delay before the batch was sent rather than inside
	// it: booted 20 s before the last poll began, rebooted 3.2 s after it; the
	// next poll begins at 60 s, waits 5 s, and its 200 ms batch reads an
	// uptime of 64 s. The uptime rose and the boot time moved 16 s, inside
	// the slack; only the batch's return time (latest boot +3.2 s, where
	// At+Duration gives -1.8 s) shows the reboot.
	m = roamingStore{}
	m.put(poll(0, 20, 9))
	delayed := poll(time.Minute, 64, 15)
	delayed.Duration, delayed.AnsweredBy = 200*time.Millisecond, delayed.At.Add(5200*time.Millisecond)
	m.put(delayed)
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.rrm.NeighborReportTx != 15 {
		t.Errorf("a rise survived a reboot read after a delay before the batch: %+v", b)
	}
	// A successful poll that does not say when its batch returned cannot
	// bound the boot either.
	m = roamingStore{}
	m.put(poll(0, 5_000, 9))
	unknown := poll(time.Minute, 5_060, 10)
	unknown.AnsweredBy = time.Time{}
	m.put(unknown)
	if _, kept := m.get(1).bss["wlan0"]; kept {
		t.Error("a poll without its answer time kept the run")
	}

	// A successful poll without uptime cannot show there was no reboot: it
	// ends the run and is no baseline, so the next poll's higher count is not
	// a rise either, though it is one boot with the poll after it.
	m = roamingStore{}
	m.put(poll(0, 5_000, 9))
	m.put(poll(time.Minute, 5_060, 10))
	blind := roamingSnap(t0.Add(2*time.Minute), "b1", u64(11))
	blind.UptimeUnknown, blind.Uptime = true, 0
	m.put(blind)
	if _, kept := m.get(1).bss["wlan0"]; kept {
		t.Error("a poll without uptime kept the run or became a baseline")
	}
	m.put(poll(3*time.Minute, 5_180, 12))
	if !m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Error("a step from before a poll without uptime counted as a rise")
	}
	m.put(poll(4*time.Minute, 5_240, 13))
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Error("a rise after uptime returned was not counted")
	}
}

// The run carries its radio: the same interface name on another radio (a
// section moved) starts again.
func TestRoamingStoreEndsARunWhenTheRadioChanges(t *testing.T) {
	t0 := time.Unix(1_000, 0)
	readBack := func(at time.Time, radio string) collector.Snapshot {
		return collector.Snapshot{DeviceID: 1, At: at, AnsweredBy: at, Uptime: at.Unix(),
			WirelessRoaming: map[string]collector.RoamingConfig{"s": {RRM: collector.FlagOn}},
			IfaceSections:   map[string]string{"wlan0": "s"}, IfaceRadios: map[string]string{"wlan0": radio}}
	}
	var m roamingStore
	m.put(readBack(t0, "radio0"))
	m.put(roamingSnap(t0.Add(time.Minute), "b1", u64(9)))
	m.put(readBack(t0.Add(2*time.Minute), "radio1"))
	m.put(roamingSnap(t0.Add(3*time.Minute), "b1", u64(10)))
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.radio != "radio1" {
		t.Errorf("a step across a radio change counted as a rise: %+v", b)
	}
}

func u64(v uint64) *uint64 { return &v }

// Runtime k rests on the neighbour report counter RISING within one counting
// run of one BSS, between two polls close enough to date the rise. A first
// sighting, a reset, a new BSSID or SSID, a counter that vanished, a missed
// get_status answer or a long gap is a new run and carries no evidence over.
func TestRoamingStoreCountsOnlyARiseWithinOneRun(t *testing.T) {
	t0 := time.Unix(1_000, 0)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	renamed := roamingSnap(at(2*time.Minute), "b1", u64(11))
	renamed.APs[0].SSID = "Other"
	missed := collector.Snapshot{DeviceID: 1, At: at(2 * time.Minute), AnsweredBy: at(2 * time.Minute), Uptime: at(2 * time.Minute).Unix(), APs: []collector.AP{{Iface: "wlan0"}}}
	cases := []struct {
		name  string
		polls []collector.Snapshot
		rose  bool
	}{
		{"first sighting of a non-zero count", []collector.Snapshot{roamingSnap(t0, "b1", u64(9))}, false},
		{"unchanged", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b1", u64(9))}, false},
		{"rose", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b1", u64(10))}, true},
		{"rose then held", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b1", u64(10)),
			roamingSnap(at(2*time.Minute), "b1", u64(10))}, true},
		{"rose then reset", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b1", u64(10)),
			roamingSnap(at(2*time.Minute), "b1", u64(0))}, false},
		{"new BSSID", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b2", u64(10))}, false},
		{"counter vanished", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b1", u64(10)),
			roamingSnap(at(2*time.Minute), "b1", nil)}, false},
		{"rose across a long gap", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)),
			roamingSnap(at(neighbourReportMaxGap+time.Second), "b1", u64(10))}, false},
		{"rose across the longest gap allowed", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)),
			roamingSnap(at(neighbourReportMaxGap), "b1", u64(10))}, true},
		{"SSID changed", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)), roamingSnap(at(time.Minute), "b1", u64(10)),
			renamed}, false},
		{"get_status missed an answer", []collector.Snapshot{roamingSnap(t0, "b1", u64(9)),
			roamingSnap(at(time.Minute), "b1", u64(10)), missed, roamingSnap(at(3*time.Minute), "b1", u64(10))}, false},
	}
	for _, c := range cases {
		var m roamingStore
		for _, s := range c.polls {
			m.put(s)
		}
		if got := !m.get(1).bss["wlan0"].roseAt.IsZero(); got != c.rose {
			t.Errorf("%s: rose = %v, want %v", c.name, got, c.rose)
		}
	}

	var m roamingStore
	m.put(roamingSnap(t0, "b1", u64(9)))
	m.put(roamingSnap(at(time.Minute), "b1", u64(10)))
	if b := m.get(1).bss["wlan0"]; !b.roseFrom.Equal(t0) || !b.roseAt.Equal(at(time.Minute)) {
		t.Errorf("rise bounded by %v..%v, want the two polls", b.roseFrom, b.roseAt)
	}
	// A poll that asked every BSS and did not hear from this one: it is gone.
	m.put(collector.Snapshot{DeviceID: 1, At: at(2 * time.Minute), AnsweredBy: at(2 * time.Minute), Uptime: at(2 * time.Minute).Unix(), APsFresh: true})
	if _, ok := m.get(1).bss["wlan0"]; ok {
		t.Error("a BSS missing from a complete poll was kept")
	}
}

// A change of k in the configuration may be reloaded in place with the
// counter kept, so a rise from before it is dropped.
func TestRoamingStoreDropsARiseWhenKChanges(t *testing.T) {
	t0 := time.Unix(1_000, 0)
	readBack := func(at time.Time, k collector.ConfigFlag) collector.Snapshot {
		return collector.Snapshot{DeviceID: 1, At: at, AnsweredBy: at, Uptime: at.Unix(),
			WirelessRoaming: map[string]collector.RoamingConfig{"s": {RRM: k}},
			IfaceSections:   map[string]string{"wlan0": "s"}, IfaceRadios: map[string]string{"wlan0": "radio0"}}
	}
	var m roamingStore
	m.put(readBack(t0, collector.FlagOn))
	m.put(roamingSnap(t0.Add(time.Minute), "b1", u64(9)))
	m.put(roamingSnap(t0.Add(2*time.Minute), "b1", u64(10)))
	m.put(readBack(t0.Add(3*time.Minute), collector.FlagOn))
	if m.get(1).bss["wlan0"].roseAt.IsZero() {
		t.Fatal("an unchanged read-back dropped the evidence")
	}
	m.put(readBack(t0.Add(4*time.Minute), collector.FlagOff))
	if _, kept := m.get(1).bss["wlan0"]; kept {
		t.Error("k turned off in the configuration and the old run, baseline included, was kept")
	}

	// The change and a counter step in the same poll: the step is measured
	// from a sample taken before the change, so it is not a rise. The answer
	// in that poll is the new baseline.
	m = roamingStore{}
	m.put(readBack(t0, collector.FlagOn))
	m.put(roamingSnap(t0.Add(time.Minute), "b1", u64(10)))
	both := readBack(t0.Add(2*time.Minute), collector.FlagOff)
	both.APs = roamingSnap(both.At, "b1", u64(11)).APs
	m.put(both)
	if b := m.get(1).bss["wlan0"]; !b.roseAt.IsZero() || b.rrm == nil || b.rrm.NeighborReportTx != 11 {
		t.Errorf("a step across the k change counted, or the new baseline was not kept: %+v", b)
	}
	m.put(roamingSnap(t0.Add(3*time.Minute), "b1", u64(12)))
	if b := m.get(1).bss["wlan0"]; !b.roseFrom.Equal(t0.Add(2 * time.Minute)) {
		t.Errorf("a rise after the change was not measured from the new baseline: %+v", b)
	}
}

// A failed poll, or a get_status that failed or did not decode, is a break
// in the evidence: the run ends even when no AP entry says so.
func TestRoamingStoreEndsRunsOnFailedPolls(t *testing.T) {
	t0 := time.Unix(1_000, 0)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	failed := collector.Snapshot{DeviceID: 1, At: at(2 * time.Minute), Err: errors.New("unreachable")}
	degraded := collector.Snapshot{DeviceID: 1, At: at(2 * time.Minute), AnsweredBy: at(2 * time.Minute), Uptime: at(2 * time.Minute).Unix(),
		Degraded: []collector.Degradation{{Object: "hostapd.wlan0", Method: "get_status"}}}
	otherBSS := collector.Snapshot{DeviceID: 1, At: at(2 * time.Minute), AnsweredBy: at(2 * time.Minute), Uptime: at(2 * time.Minute).Unix(),
		Degraded: []collector.Degradation{{Object: "hostapd.wlan1", Method: "get_status"}}}
	for _, c := range []struct {
		name string
		gap  collector.Snapshot
		kept bool
	}{
		{"whole poll failed", failed, false},
		{"get_status for this BSS failed", degraded, false},
		{"get_status for another BSS failed", otherBSS, true},
	} {
		var m roamingStore
		m.put(roamingSnap(t0, "b1", u64(9)))
		m.put(roamingSnap(at(time.Minute), "b1", u64(10)))
		m.put(c.gap)
		if _, kept := m.get(1).bss["wlan0"]; kept != c.kept {
			t.Errorf("%s: run kept = %v, want %v", c.name, kept, c.kept)
		}
	}

	// The configuration read back is not runtime evidence and survives.
	var m roamingStore
	m.put(collector.Snapshot{DeviceID: 1, At: t0,
		WirelessRoaming: map[string]collector.RoamingConfig{"s": {RRM: collector.FlagOn}}})
	m.put(failed)
	if m.get(1).readBack["s"].RRM != collector.FlagOn {
		t.Error("a failed poll erased the read-back")
	}
}

// An interface two radios claim maps to no section, so neither claim's
// hostapd answer is attributed to one.
func TestRoamingStoreDropsContestedInterfaces(t *testing.T) {
	var m roamingStore
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(10, 0),
		WirelessRoaming: map[string]collector.RoamingConfig{"s": {}, "t": {}},
		IfaceSections:   map[string]string{"wlan0": "s", "wlan1": "t"},
		IfaceRadios:     map[string]string{"wlan1": "radio1"}})
	if f := m.get(1); f.sections["wlan0"] != "" || f.sections["wlan1"] != "t" {
		t.Errorf("sections = %v, want only the uncontested wlan1", f.sections)
	}
}

// The read-back rides the slow cadence: a poll without it keeps the last one.
func TestRoamingStoreCarriesReadBackForward(t *testing.T) {
	var m roamingStore
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(10, 0),
		WirelessRoaming: map[string]collector.RoamingConfig{"s": {RRM: collector.FlagOn}},
		IfaceSections:   map[string]string{"wlan0": "s"}, IfaceRadios: map[string]string{"wlan0": "radio0"}})
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(70, 0)})
	f := m.get(1)
	if f.readBack["s"].RRM != collector.FlagOn || f.sections["wlan0"] != "s" || !f.readBackAt.Equal(time.Unix(10, 0)) {
		t.Errorf("read-back not carried forward: %+v", f)
	}
}

func wifiSection(name, r, k, v string) render.Section {
	return render.Section{Config: "wireless", Type: "wifi-iface", Name: name,
		Values: map[string]string{"device": "radio0", "ssid": "Home", "ieee80211r": r, "ieee80211k": k, "bss_transition": v}}
}

func TestRoamingRowDrift(t *testing.T) {
	now := time.Unix(10_000, 0)
	sec := wifiSection("oowrt_wlan1_radio0", "1", "1", "1")
	managed := wifiSection("oowrt_wlan1_radio0", "1", "1", "1")
	managed.Values["rrm_neighbor_report"] = "1"
	on := collector.RoamingConfig{FT: collector.FlagOn, RRM: collector.FlagOn, BTM: collector.FlagOn, SSID: "Home",
		Radio: "radio0", Mode: "ap"}
	with := func(edit func(*collector.RoamingConfig)) roamingFacts {
		c := on
		edit(&c)
		return roamingFacts{readBack: map[string]collector.RoamingConfig{sec.Name: c}}
	}
	cases := []struct {
		name   string
		sec    render.Section
		facts  roamingFacts
		drift  string
		reason string
	}{
		{"never read", sec, roamingFacts{}, driftUnknown, ""},
		{"matches", sec, roamingFacts{readBack: map[string]collector.RoamingConfig{sec.Name: on}}, driftNo, ""},
		{"k and v off on the device", sec, with(func(c *collector.RoamingConfig) { c.RRM, c.BTM = collector.FlagOff, collector.FlagOff }),
			driftYes, "Read back has k off and v off; desired has k on and v on."},
		{"option not set", sec, with(func(c *collector.RoamingConfig) { c.BTM = collector.FlagNotSet }), driftUnknown, ""},
		// netifd leaves a disabled section out of its status, so absence is
		// not evidence the section is missing.
		{"section not listed", sec, roamingFacts{readBack: map[string]collector.RoamingConfig{}}, driftUnknown, ""},
		// The same flags on another network are not this SSID's.
		{"rename not applied", sec, with(func(c *collector.RoamingConfig) { c.SSID = "Old" }), driftYes, `configured with SSID "Old"`},
		{"section on another radio", sec, with(func(c *collector.RoamingConfig) { c.Radio = "radio1" }), driftYes, "on radio1"},
		{"no SSID in the read back", sec, with(func(c *collector.RoamingConfig) { c.SSID = "" }), driftUnknown, "no SSID"},
		{"a station, not an access point", sec, with(func(c *collector.RoamingConfig) { c.Mode = "sta" }), driftYes, "configured as sta"},
		{"no mode in the read back", sec, with(func(c *collector.RoamingConfig) { c.Mode = "" }), driftUnknown, "no mode"},
		{"listed under two radios", sec, with(func(c *collector.RoamingConfig) { *c = collector.RoamingConfig{Ambiguous: true} }),
			driftUnknown, "more than one radio"},
		// k on, neighbour reports turned off explicitly: the renderer writes
		// both, so that is drift.
		{"neighbour reports off under k on", managed, with(func(c *collector.RoamingConfig) { c.NeighborReport = collector.FlagOff }),
			driftYes, "rrm_neighbor_report off"},
		{"neighbour reports defaulting to k", managed, roamingFacts{readBack: map[string]collector.RoamingConfig{sec.Name: on}}, driftNo, ""},
	}
	for _, c := range cases {
		row := roamingRow(c.sec, c.facts, now)
		if row.Drift != c.drift || !strings.Contains(row.DriftReason, c.reason) {
			t.Errorf("%s: drift %q (%q), want %q containing %q", c.name, row.Drift, row.DriftReason, c.drift, c.reason)
		}
		if row.Runtime.R != flagUnknown || row.Runtime.V != flagUnknown {
			t.Errorf("%s: runtime r/v claimed %+v", c.name, row.Runtime)
		}
		// Another network's values never stand as this SSID's read back.
		if cfg, ok := c.facts.readBack[sec.Name]; ok {
			if other, _, _ := readBackIdentity(cfg, "radio0", "Home"); other != "" &&
				row.ReadBack != (api.RoamingFlags{R: flagUnknown, K: flagUnknown, V: flagUnknown}) {
				t.Errorf("%s: read back %+v taken from another network", c.name, row.ReadBack)
			}
		}
	}
}

// Runtime k is "on" only on a recent rise observed for this very section and
// SSID, and never "off".
func TestRoamingRowRuntimeK(t *testing.T) {
	now := time.Unix(100_000, 0)
	sec := wifiSection("s", "1", "1", "1")
	nr := &collector.RRMCounters{NeighborReportTx: 40}
	rose := func(ago time.Duration) bssRoaming {
		return bssRoaming{bssid: "b", ssid: "Home", section: "s", radio: "radio0", at: now, rrm: nr,
			roseFrom: now.Add(-ago - time.Minute), roseAt: now.Add(-ago)}
	}
	moved, renamed, otherRadio := rose(0), rose(0), rose(0)
	moved.section = "t"
	renamed.ssid = "Old"
	otherRadio.radio = "radio1"
	for _, c := range []struct {
		name     string
		sections map[string]string
		bss      *bssRoaming
		want     string
	}{
		{"no answer yet", nil, nil, flagUnknown},
		{"no counter", nil, &bssRoaming{bssid: "b", ssid: "Home", section: "s", radio: "radio0", at: now}, flagUnknown},
		{"counter never rose", nil, &bssRoaming{bssid: "b", ssid: "Home", section: "s", radio: "radio0", at: now, rrm: nr}, flagUnknown},
		{"rose recently", nil, ptr(rose(neighbourReportFresh)), flagOn},
		{"rose long ago", nil, ptr(rose(neighbourReportFresh + time.Second)), flagUnknown},
		{"observed under another section", nil, &moved, flagUnknown},
		{"observed under another SSID", nil, &renamed, flagUnknown},
		// The section moved to radio1: a rise there is not this radio's.
		{"observed on another radio", nil, &otherRadio, flagUnknown},
		{"two interfaces claim the section", map[string]string{"wlan0": "s", "wlan1": "s"}, ptr(rose(0)), flagUnknown},
	} {
		f := roamingFacts{sections: map[string]string{"wlan0": "s"}, bss: map[string]bssRoaming{}}
		if c.sections != nil {
			f.sections = c.sections
		}
		if c.bss != nil {
			f.bss["wlan0"] = *c.bss
		}
		row := roamingRow(sec, f, now)
		if row.Runtime.K != c.want {
			t.Errorf("%s: runtime k = %q, want %q (%s)", c.name, row.Runtime.K, c.want, row.RuntimeNote)
		}
		if row.RuntimeNote == "" {
			t.Errorf("%s: runtime has no note", c.name)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestRoamingSSIDFolds(t *testing.T) {
	ap := func(name, k, rk, drift string) api.RoamingAP {
		return api.RoamingAP{DeviceName: name,
			Desired:  api.RoamingFlags{R: flagOn, K: flagOn, V: flagOn},
			ReadBack: api.RoamingFlags{R: flagOn, K: k, V: flagOn},
			Runtime:  api.RoamingFlags{R: flagUnknown, K: rk, V: flagUnknown}, Drift: drift}
	}
	w := model.WLAN{ID: 1, SSID: "Home", Roaming: model.Roaming{FT: true}}

	got := roamingSSID(w, []api.RoamingAP{ap("b", flagOff, flagUnknown, driftYes), ap("a", flagOn, flagOn, driftNo)})
	if got.ReadBack.K != flagMixed || got.ReadBack.R != flagOn || got.ReadBackTally.R != 2 || got.Desired.K != flagOn {
		t.Errorf("read back folded to %+v %+v, desired %+v", got.ReadBack, got.ReadBackTally, got.Desired)
	}
	if got.Runtime.K != flagOn || got.RuntimeTally.K != 1 || got.RuntimeTally.Of != 2 {
		t.Errorf("runtime %+v %+v: an AP with no evidence is not a disagreement", got.Runtime, got.RuntimeTally)
	}
	if got.Drift != driftYes || got.DriftCount != 1 || got.APs[0].DeviceName != "a" {
		t.Errorf("drift %q count %d order %q", got.Drift, got.DriftCount, got.APs[0].DeviceName)
	}

	// One known value and the rest unknown is partial coverage, not "mixed".
	got = roamingSSID(w, []api.RoamingAP{ap("a", flagOn, flagUnknown, driftNo), ap("b", flagUnknown, flagUnknown, driftUnknown)})
	if got.ReadBack.K != flagOn || got.ReadBackTally.K != 1 || got.Drift != driftUnknown || got.Runtime.K != flagUnknown {
		t.Errorf("read back %+v %+v drift %q runtime %+v", got.ReadBack, got.ReadBackTally, got.Drift, got.Runtime)
	}

	// A radio pending removal still counts for read back, not for desired.
	removal := ap("c", flagOff, flagUnknown, driftYes)
	removal.PendingRemoval = true
	removal.Desired = api.RoamingFlags{R: flagUnknown, K: flagUnknown, V: flagUnknown}
	got = roamingSSID(w, []api.RoamingAP{ap("a", flagOn, flagUnknown, driftNo), removal})
	if got.Desired.K != flagOn || got.DesiredTally != (api.RoamingTally{R: 1, K: 1, V: 1, Of: 1}) || got.ReadBack.K != flagMixed {
		t.Errorf("desired %+v %+v read back %+v", got.Desired, got.DesiredTally, got.ReadBack)
	}

	withheld := ap("a", flagOff, flagUnknown, driftNo)
	withheld.Desired.R = flagOff
	if got := roamingSSID(w, []api.RoamingAP{withheld}); got.DesiredNote == "" {
		t.Error("802.11r on in the WLAN and withheld by the renderer, with no note saying why")
	}
}
