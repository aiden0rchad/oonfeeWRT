package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/observability"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func TestLegacyOverlongPollIntervalIsClampedToFreshnessContract(t *testing.T) {
	d := &Daemon{}
	target := d.target(&store.Device{PollInterval: 3600})
	if target.Baseline != 15*time.Minute {
		t.Fatalf("baseline=%v, want 15m", target.Baseline)
	}
}

func TestMonitorOnlyGatewayRemainsAFullPollingTarget(t *testing.T) {
	target := (&Daemon{}).target(&store.Device{
		ID: 21, MAC: "02:00:00:00:21:21", Name: "observed-router",
		Role: "gateway", Functions: []string{"gateway"}, ManagementMode: "monitor_only",
	})
	if target.DeviceID != 21 || !target.Gateway {
		t.Fatalf("monitor-only polling target=%+v", target)
	}
}

func TestClassifyHostIPv4FailsClosedAcrossEveryAddressOrder(t *testing.T) {
	snapshot := collector.Snapshot{Networks: []collector.Network{
		{Name: "lan", CIDR: "192.168.1.1/24"},
		{Name: "wan", CIDR: "198.51.100.2/24", Upstream: true},
	}}
	for _, addresses := range [][]string{
		{"192.168.1.50", "198.51.100.50"},
		{"198.51.100.50", "192.168.1.50"},
	} {
		ip, scope := classifyHostIPv4(snapshot, addresses)
		if ip != "198.51.100.50" || scope != store.ScopeUpstream {
			t.Fatalf("addresses=%v classified as ip=%q scope=%q", addresses, ip, scope)
		}
	}
	for _, addresses := range [][]string{
		{"192.168.1.50", "203.0.113.50"},
		{"203.0.113.50", "192.168.1.50"},
	} {
		ip, scope := classifyHostIPv4(snapshot, addresses)
		if ip != "203.0.113.50" || scope != store.ScopeUnknown {
			t.Fatalf("ambiguous addresses=%v classified as ip=%q scope=%q", addresses, ip, scope)
		}
	}
}

func TestLogOnlySnapshotDurablyAdvancesCoverageWithoutFullPollState(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	dev := &store.Device{MAC: "02:00:00:00:00:01", Host: "192.0.2.1",
		Name: "ap", Role: "ap", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(100_000)
	d.sink().Observe(ctx, collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Name: dev.Name, Tier: collector.Baseline,
		At: at, LogOnly: true, LogsFresh: true,
		LogEpoch: observability.LogEpoch{
			BootID: "11111111-2222-4333-8444-555555555555", PID: 81,
		},
	})
	cursor, err := d.Store.LoadIngestCursor(ctx, dev.ID, openWRTLogSource)
	if err != nil || cursor.UpdatedAt != at.UnixMilli() {
		t.Fatalf("auxiliary log cursor=%+v err=%v", cursor, err)
	}
	fresh, err := d.Store.DeviceByID(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.LastSeen != nil {
		t.Fatalf("log-only attempt changed full-poll last_seen to %v", *fresh.LastSeen)
	}
	d.sinkMu.Lock()
	_, reachabilityKnown := d.sinkKnown[dev.ID]
	d.sinkMu.Unlock()
	if reachabilityKnown {
		t.Fatal("log-only attempt changed reachability state")
	}
}

func TestDeviceConnectionKeyTracksOnlyConnectionIdentity(t *testing.T) {
	base := store.Device{
		MAC: "aa:bb:cc:dd:ee:ff", Host: "192.0.2.1", Port: 443,
		Scheme: "https", CertFP: "cert", HostKeyFP: "ssh", CredEnc: []byte("sealed"),
		Name: "router", Class: "A", PollInterval: 60,
	}
	want := deviceConnectionKey(&base)
	nonConnection := base
	nonConnection.Name = "renamed"
	nonConnection.Class = "B"
	nonConnection.PollInterval = 120
	nonConnection.HostKeyFP = "new-ssh-pin"
	if got := deviceConnectionKey(&nonConnection); got != want {
		t.Fatalf("non-polling metadata changed connection key: %q != %q", got, want)
	}

	tests := []struct {
		name   string
		change func(*store.Device)
	}{
		{"mac", func(d *store.Device) { d.MAC = "11:22:33:44:55:66" }},
		{"host", func(d *store.Device) { d.Host = "192.0.2.2" }},
		{"port", func(d *store.Device) { d.Port = 80 }},
		{"scheme", func(d *store.Device) { d.Scheme = "http" }},
		{"certificate", func(d *store.Device) { d.CertFP = "other-cert" }},
		{"credential", func(d *store.Device) { d.CredEnc = []byte("other-sealed") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := base
			tt.change(&changed)
			if got := deviceConnectionKey(&changed); got == want {
				t.Fatalf("connection identity change retained key %q", got)
			}
		})
	}
}

// The device list's vitals are the last SUCCESSFUL poll, held in memory. A
// failed or auxiliary poll must neither erase them nor move their time, and an
// unknown memory total or client count must stay unknown rather than become 0.
// The client total is a claim about now, so a failed poll withdraws it.
func TestLiveVitalsFollowOnlySuccessfulFullPolls(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	dev := &store.Device{MAC: "02:00:00:00:00:02", Host: "192.0.2.2",
		Name: "ap", Role: "ap", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.liveVitals(dev.ID); ok {
		t.Fatal("vitals reported before any poll")
	}

	three := 3
	first := collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: time.Unix(1000, 0),
		Uptime: 3600, Load: [3]float64{0.42, 0.3, 0.2},
		Memory:   collector.Memory{Total: 1000, Available: 600},
		APsFresh: true, APs: []collector.AP{{Iface: "phy0-ap0", Clients: &three}},
	}
	d.sink().Observe(ctx, first)
	got, ok := d.liveVitals(dev.ID)
	if !ok || !got.At.Equal(first.At) || got.UptimeSeconds == nil || *got.UptimeSeconds != 3600 ||
		got.Load1 == nil || *got.Load1 != 0.42 ||
		got.MemPct == nil || *got.MemPct != 40 || got.Clients == nil || *got.Clients != 3 {
		t.Fatalf("vitals after first poll = %+v ok=%v", got, ok)
	}

	d.sink().Observe(ctx, collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: time.Unix(2000, 0),
		Err: errors.New("connection refused"),
	})
	d.sink().Observe(ctx, collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: time.Unix(2100, 0),
		WANOnly: true, WAN: &collector.WANProbe{Up: true},
	})
	after, ok := d.liveVitals(dev.ID)
	if !ok || !after.At.Equal(first.At) || after.UptimeSeconds == nil || *after.UptimeSeconds != 3600 ||
		after.Load1 == nil || *after.Load1 != 0.42 {
		t.Fatalf("a failed or auxiliary poll changed the vitals: %+v", after)
	}
	if after.Clients != nil {
		t.Fatalf("a failed poll left the client total %d standing as current", *after.Clients)
	}

	// The next successful poll could not read memory or count clients.
	second := collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: time.Unix(3000, 0),
		Uptime: 3660, Load: [3]float64{0, 0, 0}, APsFresh: false,
	}
	d.sink().Observe(ctx, second)
	got, _ = d.liveVitals(dev.ID)
	if !got.At.Equal(second.At) || got.UptimeSeconds == nil || *got.UptimeSeconds != 3660 ||
		got.Load1 == nil || *got.Load1 != 0 ||
		got.MemPct != nil || got.Clients != nil {
		t.Fatalf("unknown memory/clients were not kept unknown: %+v", got)
	}

	// An answered poll with no AP interfaces is a known zero.
	d.sink().Observe(ctx, collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: time.Unix(4000, 0),
		Uptime: 3720, APsFresh: true,
	})
	got, _ = d.liveVitals(dev.ID)
	if got.Clients == nil || *got.Clients != 0 {
		t.Fatalf("observed zero clients = %v, want known 0", got.Clients)
	}

	// system.info gave no uptime and a null load1: unknown, while a measured
	// zero (above) stays 0.
	d.sink().Observe(ctx, collector.Snapshot{
		DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: time.Unix(4100, 0),
		UptimeUnknown: true, LoadUnknown: [3]bool{true}, APsFresh: true,
	})
	got, _ = d.liveVitals(dev.ID)
	if !got.At.Equal(time.Unix(4100, 0)) || got.UptimeSeconds != nil || got.Load1 != nil {
		t.Fatalf("unknown uptime/load1 were not kept unknown: %+v", got)
	}

	d.purgeDeviceState(dev.ID)
	if _, ok := d.liveVitals(dev.ID); ok {
		t.Fatal("a removed device kept its vitals for a reused ID to inherit")
	}
}
