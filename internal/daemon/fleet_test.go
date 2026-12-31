package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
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

// Several access points behind a router that does not run OpenWrt: each one
// reaches the router through its LAN, so its only network carries the default
// route and used to make every client "upstream".
func TestClientsCountWhenNoGatewayIsAdopted(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	const router, wired = "02:00:00:00:f0:01", "02:00:00:00:f0:02"
	const backhaul, refused = "02:00:00:00:b0:01", "02:00:00:00:b0:02"
	at := time.Now()

	snapshot := func(n int, stations map[string]collector.LiveStation, hosts ...collector.Host) collector.Snapshot {
		mac := fmt.Sprintf("02:00:00:00:00:%02x", n)
		dev := &store.Device{MAC: mac, Host: fmt.Sprintf("192.0.2.%d", 10+n), Name: fmt.Sprintf("ap-%d", n),
			Role: "ap", Functions: []string{"ap", "switch"}, ManagementMode: "monitor_only", AdoptedAt: &adopted}
		if err := d.Store.UpsertDevice(ctx, dev); err != nil {
			t.Fatal(err)
		}
		return collector.Snapshot{DeviceID: dev.ID, MAC: mac, Name: dev.Name, At: at,
			Tier: collector.Baseline, APsFresh: true,
			Networks: []collector.Network{{Name: "lan", CIDR: dev.Host + "/24", Upstream: true}},
			Hosts:    append([]collector.Host{{MAC: router, IPv4: []string{"192.0.2.1"}}}, hosts...),
			APs:      []collector.AP{{Iface: "phy0-ap0", Stations: stations}},
		}
	}
	station := func(n int) string { return fmt.Sprintf("02:00:00:00:c0:%02x", n) }
	var snapshots []collector.Snapshot
	for n := 1; n <= 7; n++ {
		stations := map[string]collector.LiveStation{station(n): {Iface: "phy0-ap0", Authorized: true}}
		if n == 7 {
			stations[backhaul] = collector.LiveStation{Iface: "phy0-ap0", Authorized: true, WDS: true}
			stations[refused] = collector.LiveStation{Iface: "phy0-ap0"}
		}
		// Every access point also hears of the next one's client, and of a
		// wired device, as neighbours. Its own client has no neighbour entry
		// on the even ones.
		hosts := []collector.Host{
			{MAC: station(n%7 + 1), IPv4: []string{fmt.Sprintf("192.0.2.%d", 100+n%7+1)}},
			{MAC: wired, IPv4: []string{"192.0.2.200"}},
		}
		if n%2 == 1 {
			hosts = append(hosts, collector.Host{MAC: station(n), IPv4: []string{fmt.Sprintf("192.0.2.%d", 100+n)}})
		}
		snapshots = append(snapshots, snapshot(n, stations, hosts...))
	}
	scopes := func() map[string]string {
		t.Helper()
		clients, err := d.Store.Clients(ctx, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range clients {
			out[c.MAC] = c.Scope
		}
		return out
	}

	// What a controller from before this rule stored.
	for _, mac := range []string{station(1), wired, router} {
		if err := d.Store.UpsertClients(ctx, []store.SeenClient{{MAC: mac, IPv4: "192.0.2.9", Scope: store.ScopeUpstream}}, at.Unix()-60); err != nil {
			t.Fatal(err)
		}
	}
	// Twice, in both orders: which access point is polled last must not matter.
	sink := d.sink()
	for i := range snapshots {
		sink.Observe(ctx, snapshots[i])
	}
	for i := len(snapshots) - 1; i >= 0; i-- {
		sink.Observe(ctx, snapshots[i])
	}
	got := scopes()
	for n := 1; n <= 7; n++ {
		if got[station(n)] != store.ScopeLocal {
			t.Errorf("station %d scope=%q, want local", n, got[station(n)])
		}
	}
	for _, mac := range []string{router, wired} {
		if got[mac] != store.ScopeUnknown {
			t.Errorf("neighbour %s scope=%q, want unknown", mac, got[mac])
		}
	}
	if scope, ok := got[backhaul]; ok {
		t.Errorf("the WDS backhaul was recorded as a client (%q)", scope)
	}
	if scope, ok := got[refused]; ok {
		t.Errorf("a station that never got past the password was recorded as a client (%q)", scope)
	}
	var counts struct {
		Wireless int  `json:"wireless_clients"`
		Complete bool `json:"wireless_clients_complete"`
		Active   int  `json:"active_devices"`
		Known    int  `json:"known_devices"`
		Upstream int  `json:"upstream_devices"`
	}
	dashboard := ownerGet(t, d, "/api/v1/dashboard")
	if err := json.Unmarshal(dashboard, &counts); err != nil || counts.Wireless != 7 || !counts.Complete ||
		counts.Active != 7 || counts.Known != 7 || counts.Upstream != 0 {
		t.Fatalf("dashboard counts=%+v err=%v, want 7 clients on this network and none upstream", counts, err)
	}

	// A gateway, even monitor only, brings back the ordinary rules.
	gateway := &store.Device{MAC: "02:00:00:00:00:99", Host: "192.0.2.254", Name: "router", Role: "gateway",
		Functions: []string{"gateway"}, ManagementMode: "monitor_only", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, gateway); err != nil {
		t.Fatal(err)
	}
	const fresh = "02:00:00:00:c0:77"
	s := snapshots[0]
	s.Hosts = []collector.Host{{MAC: fresh, IPv4: []string{"192.0.2.177"}}}
	s.APs = []collector.AP{{Iface: "phy0-ap0", Stations: map[string]collector.LiveStation{
		fresh: {Iface: "phy0-ap0", Authorized: true}, "02:00:00:00:c0:78": {Iface: "phy0-ap0", Authorized: true}}}}
	d.recordClients(ctx, s)
	got = scopes()
	if _, ok := got["02:00:00:00:c0:78"]; got[fresh] != store.ScopeUpstream || ok {
		t.Fatalf("with a gateway adopted: scopes=%v, want the unchanged classification", got)
	}
}

// ownerGet creates the owner account and reads one path as them.
func ownerGet(t *testing.T, d *Daemon, path string) []byte {
	t.Helper()
	do := func(method, path, body string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host, req.RemoteAddr = "127.0.0.1:8080", "127.0.0.1:1234"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		d.http.Handler.ServeHTTP(w, req)
		return w
	}
	setup := do(http.MethodPost, "/api/v1/setup", `{"username":"owner","password":"a-sufficiently-long-password"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup=%d %s", setup.Code, setup.Body)
	}
	w := do(http.MethodGet, path, "", setup.Result().Cookies())
	if w.Code != http.StatusOK {
		t.Fatalf("%s=%d %s", path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// Access points need not have the same networks. The client row is shared, so
// one with a guest network and one without must agree on a host both see.
func TestScopeWithoutGatewayDoesNotDependOnWhoPolledLast(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	const wired, phone, moved = "02:00:00:00:f0:02", "02:00:00:00:c0:01", "02:00:00:00:c0:02"
	at := time.Now()
	snapshot := func(n int, networks []collector.Network, stations map[string]collector.LiveStation, hosts ...collector.Host) collector.Snapshot {
		dev := &store.Device{MAC: fmt.Sprintf("02:00:00:00:00:%02x", n), Host: fmt.Sprintf("192.0.2.%d", 10+n), Name: fmt.Sprintf("ap-%d", n),
			Role: "ap", Functions: []string{"ap", "switch"}, ManagementMode: "monitor_only", AdoptedAt: &adopted}
		if err := d.Store.UpsertDevice(ctx, dev); err != nil {
			t.Fatal(err)
		}
		return collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, Name: dev.Name, At: at, Tier: collector.Baseline, APsFresh: true,
			Networks: networks, Hosts: append([]collector.Host{{MAC: wired, IPv4: []string{"192.0.2.200"}}}, hosts...),
			APs: []collector.AP{{Iface: "phy0-ap0", Stations: stations}}}
	}
	lan := collector.Network{Name: "lan", CIDR: "192.0.2.11/24", Upstream: true}
	guest := collector.Network{Name: "guest", CIDR: "198.51.100.1/24"}
	joined := collector.LiveStation{Iface: "phy0-ap0", Authorized: true}
	// The first access point has no neighbour entry for the phone, and an
	// older address than the second for the other client.
	one := snapshot(1, []collector.Network{lan}, map[string]collector.LiveStation{phone: joined, moved: joined},
		collector.Host{MAC: moved, IPv4: []string{"192.0.2.50"}})
	two := snapshot(2, []collector.Network{lan, guest}, nil,
		collector.Host{MAC: phone, IPv4: []string{"192.0.2.101"}}, collector.Host{MAC: moved, IPv4: []string{"192.0.2.51"}})
	for round, s := range []collector.Snapshot{one, two, one, two, two, one} {
		d.recordClients(ctx, s)
		clients, err := d.Store.Clients(ctx, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, c := range clients {
			got[c.MAC] = c.Scope
		}
		if got[wired] != store.ScopeUnknown || got[phone] != store.ScopeLocal || got[moved] != store.ScopeLocal {
			t.Fatalf("poll %d by %s: scopes=%v, want the wired host unknown and both joined clients local", round, s.Name, got)
		}
	}
	// A host the device itself places keeps that answer.
	if scope := scopeWithoutGateway(store.ScopeLocal, false); scope != "" {
		t.Fatalf("scope=%q, want the device's own answer", scope)
	}
}

// Several subnets under one controller (#33): a gateway adopted on one of them
// says nothing about an access point on another, whose own router is not
// adopted. A gateway whose WAN is the access point's LAN does, and there the two
// must agree however the polls interleave: they share the inventory rows.
func TestClientScopesBesideAnAdoptedGateway(t *testing.T) {
	const phone, moved, quiet = "02:00:00:00:c0:01", "02:00:00:00:c0:02", "02:00:00:00:c0:03"
	const router, isp = "02:00:00:00:f0:01", "02:00:00:00:f0:02"
	for _, tc := range []struct {
		name, wan string
		hosts     []collector.Host
		want      map[string]string
	}{
		{name: "gateway on another subnet", wan: "203.0.113.2/24",
			hosts: []collector.Host{{MAC: isp, IPv4: []string{"203.0.113.1"}}},
			want: map[string]string{phone: store.ScopeLocal, moved: store.ScopeLocal, quiet: store.ScopeLocal,
				router: store.ScopeUnknown, isp: store.ScopeUpstream}},
		{name: "access point on the gateway's upstream side", wan: "198.51.100.2/24",
			hosts: []collector.Host{{MAC: router, IPv4: []string{"198.51.100.1"}},
				{MAC: phone, IPv4: []string{"198.51.100.50"}}, {MAC: moved, IPv4: []string{"198.51.100.99"}}},
			want: map[string]string{phone: store.ScopeUpstream, moved: store.ScopeUpstream, router: store.ScopeUpstream}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d := openDaemon(t)
			adopted := int64(1)
			add := func(mac, host, role string) *store.Device {
				dev := &store.Device{MAC: mac, Host: host, Name: role, Role: role, Functions: []string{role},
					ManagementMode: "monitor_only", AdoptedAt: &adopted}
				if err := d.Store.UpsertDevice(ctx, dev); err != nil {
					t.Fatal(err)
				}
				return dev
			}
			ap := add("02:00:00:00:00:01", "198.51.100.10", "ap")
			// Adopted by name: its address is not what places it.
			gateway := add("02:00:00:00:00:99", "router.lan", "gateway")
			joined := collector.LiveStation{Iface: "phy0-ap0", Authorized: true}
			fromAP := collector.Snapshot{DeviceID: ap.ID, MAC: ap.MAC, At: time.Now(), APsFresh: true,
				Networks: []collector.Network{{Name: "lan", CIDR: "198.51.100.10/24", Upstream: true}},
				Hosts: []collector.Host{{MAC: phone, IPv4: []string{"198.51.100.50"}},
					{MAC: moved, IPv4: []string{"198.51.100.51"}}, {MAC: router, IPv4: []string{"198.51.100.1"}}},
				APs: []collector.AP{{Iface: "phy0-ap0", Stations: map[string]collector.LiveStation{
					phone: joined, moved: joined, quiet: joined}}}}
			fromGateway := collector.Snapshot{DeviceID: gateway.ID, MAC: gateway.MAC, At: time.Now(),
				Networks: []collector.Network{{Name: "lan", CIDR: "192.0.2.1/24"}, {Name: "wan", CIDR: tc.wan, Upstream: true}},
				Hosts:    tc.hosts}

			// Before the gateway has said where it is, the ordinary rules stand.
			d.recordClients(ctx, fromAP)
			d.recordClients(ctx, fromGateway)
			for round, s := range []collector.Snapshot{fromAP, fromGateway, fromAP, fromGateway, fromGateway, fromAP} {
				d.recordClients(ctx, s)
				clients, err := d.Store.Clients(ctx, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]string{}
				for _, c := range clients {
					got[c.MAC] = c.Scope
				}
				if !maps.Equal(got, tc.want) {
					t.Fatalf("poll %d by device %d: scopes=%v, want %v", round, s.DeviceID, got, tc.want)
				}
			}
			d.purgeDeviceState(gateway.ID)
			if _, kept := d.lastNetworks[gateway.ID]; kept {
				t.Error("a removed gateway kept its networks for a reused ID to inherit")
			}
		})
	}
}

func TestApartFromNeedsProof(t *testing.T) {
	net := func(cidr string, upstream bool) collector.Network {
		return collector.Network{CIDR: cidr, Upstream: upstream}
	}
	lan := []collector.Network{net("198.51.100.10/24", true)}
	for name, c := range map[string]struct {
		device, gateway []collector.Network
		want            bool
	}{
		"other subnets":        {lan, []collector.Network{net("192.0.2.1/24", false), net("203.0.113.2/24", true)}, true},
		"shared subnet":        {lan, []collector.Network{net("192.0.2.1/24", false), net("198.51.100.1/24", false)}, false},
		"wider mask":           {lan, []collector.Network{net("198.51.0.1/16", false)}, false},
		"gateway not read yet": {lan, nil, false},
		"no upstream network":  {[]collector.Network{net("198.51.100.10/24", false)}, []collector.Network{net("192.0.2.1/24", false)}, false},
		"unreadable network":   {lan, []collector.Network{net("", false)}, false},
	} {
		if got := apartFrom(c.device, c.gateway); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A label from joining an access point must never become policy authority, not
// even when that same device, with its row and its observations, becomes the
// managed gateway.
func TestScopeWithoutGatewayNeverAuthorizesMACPolicy(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	dev := &store.Device{MAC: "02:00:00:00:00:01", Host: "192.0.2.11", Name: "ap", Role: "ap",
		Functions: []string{"ap", "switch"}, ManagementMode: "managed", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	const neighbour, quiet = "02:00:00:00:c0:01", "02:00:00:00:c0:02"
	d.recordClients(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: time.Now(), APsFresh: true,
		Networks: []collector.Network{{Name: "lan", CIDR: "192.0.2.11/24", Upstream: true}},
		Hosts:    []collector.Host{{MAC: neighbour, IPv4: []string{"192.0.2.101"}}},
		APs: []collector.AP{{Iface: "phy0-ap0", Stations: map[string]collector.LiveStation{
			neighbour: {Iface: "phy0-ap0", Authorized: true}, quiet: {Iface: "phy0-ap0", Authorized: true}}}},
	})
	clients, err := d.Store.Clients(ctx, 0, 0)
	if err != nil || len(clients) != 2 || clients[0].Scope != store.ScopeLocal || clients[1].Scope != store.ScopeLocal {
		t.Fatalf("clients=%+v err=%v, want both local in the inventory", clients, err)
	}
	dev.Role, dev.Functions = "gateway", []string{"gateway", "ap"}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	for mac, want := range map[string]string{neighbour: "observed as upstream", quiet: "has not been observed"} {
		problems, err := d.Store.PolicyMACScopeProblems(ctx, model.Site{}, mac)
		if err != nil || len(problems) != 1 || !strings.Contains(problems[0].Error(), want) {
			t.Errorf("%s: problems=%v err=%v, want a refusal that it %s", mac, problems, err, want)
		}
	}
}

func TestNoAdoptedGateway(t *testing.T) {
	ctx := context.Background()
	adopted := int64(1)
	ap := store.Device{MAC: "02:00:00:00:00:01", Host: "192.0.2.11", Name: "ap", Role: "ap",
		Functions: []string{"ap"}, ManagementMode: "managed", AdoptedAt: &adopted}
	gateway := store.Device{MAC: "02:00:00:00:00:02", Host: "192.0.2.1", Name: "router", Role: "gateway",
		Functions: []string{"gateway"}, ManagementMode: "monitor_only"}
	gatewayAdopted := gateway
	gatewayAdopted.AdoptedAt = &adopted
	for _, tc := range []struct {
		name    string
		devices []store.Device
		breakDB func(*testing.T, *Daemon)
		want    bool
	}{
		{name: "nothing adopted", devices: []store.Device{gateway}},
		{name: "access point", devices: []store.Device{ap}, want: true},
		{name: "gateway not adopted yet", devices: []store.Device{ap, gateway}, want: true},
		{name: "monitor-only gateway", devices: []store.Device{ap, gatewayAdopted}},
		{name: "gateway with invalid stored functions", devices: []store.Device{ap, gatewayAdopted}, breakDB: func(t *testing.T, d *Daemon) {
			if _, err := d.Store.SQL().ExecContext(ctx, `UPDATE devices SET functions_json='[]' WHERE mac=?`, gateway.MAC); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "devices cannot be read", devices: []store.Device{ap}, breakDB: func(t *testing.T, d *Daemon) {
			if err := d.Store.Close(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openDaemon(t)
			for i := range tc.devices {
				dev := tc.devices[i]
				if err := d.Store.UpsertDevice(ctx, &dev); err != nil {
					t.Fatal(err)
				}
			}
			if tc.breakDB != nil {
				tc.breakDB(t, d)
			}
			if got := d.noAdoptedGatewayFor(ctx, collector.Snapshot{}); got != tc.want {
				t.Fatalf("noAdoptedGateway=%v, want %v", got, tc.want)
			}
		})
	}
}
