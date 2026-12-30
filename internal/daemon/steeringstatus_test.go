package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// Every row the report can give, from stored capabilities and held readings
// only: each device is unreachable on purpose.
func TestSteeringStatusReportStates(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	at := int64(1)
	add := func(mac, name, mode string, grant capability.State) int64 {
		caps := capability.NewRegistry()
		caps.Radios = []capability.Radio{{Section: "radio0", Device: "radio0", Band: "5g"}}
		caps.Set(capability.FeatSteeringRead, grant)
		blob, _ := json.Marshal(caps)
		dev := &store.Device{MAC: mac, Host: "127.0.0.1:1", Name: name, Scheme: "http", Role: "ap",
			AdoptedAt: &at, CapsJSON: string(blob), ManagementMode: mode}
		if err := d.Store.UpsertDevice(ctx, dev); err != nil {
			t.Fatal(err)
		}
		return dev.ID
	}
	node := []collector.SteeringNode{{Name: "hostapd.wlan0", Iface: "wlan0", FreqMHz: 5180, Assoc: 2}}
	peer := []collector.SteeringNode{{Name: "192.0.2.2#hostapd.wlan0", Peer: "192.0.2.2", FreqMHz: 2412, RoamsIn: 4}}
	now := time.Now()

	monitor := add("02:00:00:00:35:01", "a-monitor", "monitor_only", capability.Present)
	ungranted := add("02:00:00:00:35:02", "b-ungranted", "", capability.NotObservable)
	waiting := add("02:00:00:00:35:03", "c-waiting", "", capability.Present)
	running := add("02:00:00:00:35:04", "d-running", "", capability.Present)
	partial := add("02:00:00:00:35:05", "e-partial", "", capability.Present)
	absent := add("02:00:00:00:35:06", "f-absent", "", capability.Present)
	stale := add("02:00:00:00:35:07", "g-stale", "", capability.Present)
	// Probed before the grant check existed, or the check failed: neither
	// "access needed" (not shown to be missing) nor a reading.
	unchecked := add("02:00:00:00:35:08", "h-unchecked", "", capability.Unknown)

	put := func(id int64, at time.Time, r collector.SteeringRead) {
		d.steering.put(collector.Snapshot{DeviceID: id, At: at, Steering: &r})
	}
	both := collector.SteeringRead{Local: collector.SteeringPart{Asked: true, Nodes: node},
		Remote: collector.SteeringPart{Asked: true, Nodes: peer}}
	put(monitor, now, both) // a held reading must not leak past the exclusion
	put(running, now, both)
	put(partial, now, collector.SteeringRead{Local: collector.SteeringPart{Asked: true, Nodes: node},
		Remote: collector.SteeringPart{Asked: true, Cause: collector.CauseTransport, Err: "timeout"}})
	put(absent, now, collector.SteeringRead{Local: collector.SteeringPart{Asked: true, NotRegistered: true},
		Remote: collector.SteeringPart{Asked: true, NotRegistered: true}})
	put(stale, now.Add(-steeringStaleAfter-time.Minute), both)

	res, err := d.SteeringStatusReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{monitor: steeringMonitorOnly, ungranted: steeringAccessNeeded,
		waiting: steeringWaiting, running: steeringRunning, partial: steeringPartial,
		absent: steeringNotRunning, stale: steeringRunning, unchecked: steeringUnknown}
	if len(res.Devices) != len(want) {
		t.Fatalf("rows = %+v", res.Devices)
	}
	for _, row := range res.Devices {
		if row.State != want[row.DeviceID] {
			t.Errorf("%s: state %q, want %q (%s)", row.DeviceName, row.State, want[row.DeviceID], row.Reason)
		}
		switch row.DeviceID {
		case monitor, ungranted, unchecked:
			if row.Local != nil || row.Remote != nil || row.ReadAt != nil {
				t.Errorf("%s shows a reading: %+v", row.DeviceName, row)
			}
		case running:
			if len(row.Local) != 1 || row.Local[0].Band != "5g" || row.Local[0].RoamsIn != nil ||
				len(row.Remote) != 1 || row.Remote[0].RoamsIn == nil || *row.Remote[0].RoamsIn != 4 || row.Stale {
				t.Errorf("running row = %+v", row)
			}
		case partial:
			if len(row.Local) != 1 || row.Remote != nil || row.LocalNote != "" || row.RemoteNote != "no answer in time" {
				t.Errorf("partial row = %+v", row)
			}
		case absent:
			if row.LocalNote != "" || row.RemoteNote != "" {
				t.Errorf("not running carries per-read notes: %+v", row)
			}
		case stale:
			if !row.Stale {
				t.Error("an old reading is not marked stale")
			}
		}
	}
}

// A poll that failed, or that did not carry the reads, keeps the last
// reading; one that carried a failed read replaces it.
func TestSteeringStoreKeepsOnlyWhatAPollRead(t *testing.T) {
	var m steeringStore
	ok := collector.SteeringRead{Local: collector.SteeringPart{Asked: true, Nodes: []collector.SteeringNode{}},
		Remote: collector.SteeringPart{Asked: true, Nodes: []collector.SteeringNode{}}}
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(1, 0), Steering: &ok})
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(2, 0)})
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(3, 0), Steering: &ok, Err: context.DeadlineExceeded})
	if r, _ := m.get(1); r.at != time.Unix(1, 0) {
		t.Fatalf("held reading replaced by a poll without one: %v", r.at)
	}
	failed := collector.SteeringRead{Local: collector.SteeringPart{Asked: true, Err: "x"},
		Remote: collector.SteeringPart{Asked: true, Err: "x"}}
	m.put(collector.Snapshot{DeviceID: 1, At: time.Unix(4, 0), Steering: &failed})
	if r, _ := m.get(1); r.at != time.Unix(4, 0) || r.read.Local.Answered() {
		t.Fatalf("a failed read did not replace the older answer: %+v", r)
	}
	m.forget(1)
	if _, held := m.get(1); held {
		t.Fatal("forget kept the reading")
	}
}
