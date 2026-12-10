package collector

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The mock's usteer replies are copied field for field from usteer_dump_node
// (usteer 7532e12, ubus.c); the raw strings here are cut from the same shape.

func setUsteer(t *testing.T, mode string) {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	t.Cleanup(admin.Close)
	if err := admin.Call(ctx, "__test", "set_usteer", map[string]any{"mode": mode}, nil); err != nil {
		t.Fatalf("set_usteer %s: %v", mode, err)
	}
	t.Cleanup(func() {
		_ = admin.Call(context.Background(), "__test", "set_usteer", map[string]any{"mode": "absent"}, nil)
	})
}

func steeringPoller(now *time.Time) *poller {
	return &poller{
		c:      New(newRecorder(), Options{Now: func() time.Time { return *now }, Log: quiet()}),
		target: Target{DeviceID: 1, Steering: true},
		meshAt: *now, logAt: *now,
	}
}

func steeringPoll(t *testing.T, p *poller) Snapshot {
	t.Helper()
	ctx := context.Background()
	client, err := mockConnect(t)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap := p.poll(ctx, client, p.target, Baseline, nil, nil)
	if snap.Err != nil {
		t.Fatalf("poll failed: %v", snap.Err)
	}
	return snap
}

func steeringDegradations(s Snapshot) []Degradation {
	var out []Degradation
	for _, d := range s.Degraded {
		if d.Object == "usteer" {
			out = append(out, d)
		}
	}
	return out
}

func TestSteeringReadDecodesBothDumps(t *testing.T) {
	setUsteer(t, "present")
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	r := snap.Steering
	if r == nil || !r.Local.Answered() || !r.Remote.Answered() || r.NotRunning() {
		t.Fatalf("reading = %+v", r)
	}
	if len(steeringDegradations(snap)) != 0 {
		t.Fatalf("degraded: %+v", snap.Degraded)
	}
	if len(r.Local.Nodes) != 2 || r.Local.Nodes[0].Name != "hostapd.wlan0" ||
		r.Local.Nodes[0].Iface != "wlan0" || r.Local.Nodes[0].Peer != "" ||
		r.Local.Nodes[0].NoiseDBm != -92 || r.Local.Nodes[0].FreqMHz != 5180 {
		t.Fatalf("local = %+v", r.Local.Nodes)
	}
	peer := r.Remote.Nodes[0]
	if peer.Name != "192.0.2.2#hostapd.wlan0" || peer.Peer != "192.0.2.2" || peer.Iface != "wlan0" ||
		peer.RoamsIn != 4 || peer.RoamsOut != 7 || peer.Assoc != 3 || peer.LoadPct != 22 {
		t.Fatalf("remote = %+v", peer)
	}
}

// uhttpd answers -32000 for an object nobody registered. That is the finding
// "usteer is not running", not a degraded poll.
func TestSteeringAbsentIsAnAnswerNotADegradation(t *testing.T) {
	setUsteer(t, "absent")
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	if snap.Steering == nil || !snap.Steering.NotRunning() {
		t.Fatalf("reading = %+v", snap.Steering)
	}
	if d := steeringDegradations(snap); len(d) != 0 {
		t.Fatalf("absent usteer recorded as degradation: %+v", d)
	}
}

func TestSteeringPartialKeepsTheAnsweredHalf(t *testing.T) {
	setUsteer(t, "partial")
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	r := snap.Steering
	if r == nil || !r.Local.Answered() || r.Remote.Answered() || r.Remote.NotRegistered || r.NotRunning() {
		t.Fatalf("reading = %+v", r)
	}
	// uhttpd's -32003: usteer did not answer in time.
	if r.Remote.Err == "" || r.Remote.Cause != CauseTransport {
		t.Fatalf("failed half = %+v, want a transport timeout", r.Remote)
	}
	if d := steeringDegradations(snap); len(d) != 1 || d[0].Method != "remote_info" {
		t.Fatalf("degradations = %+v", d)
	}
}

func TestSteeringDeniedIsNotMistakenForAbsent(t *testing.T) {
	setUsteer(t, "present")
	setACLGapForTest(t, [2]string{"usteer", "*"})
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	r := snap.Steering
	if r == nil || r.NotRunning() || r.Local.Answered() || r.Local.Cause != CausePermission {
		t.Fatalf("reading = %+v", r)
	}
}

// A session that dies between the access check and a dump: the client logs
// in again and resends, and the answer arrives on a token nobody checked. It
// is discarded, not shown as a reading, and the next read checks again.
func TestSteeringDumpOnAnUncheckedSessionIsDiscarded(t *testing.T) {
	setUsteer(t, "expire")
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	r := snap.Steering
	if r == nil || r.Local.Answered() || r.Remote.Answered() ||
		r.Local.Cause != CausePermission || r.Remote.Cause != CausePermission {
		t.Fatalf("reading = %+v", r)
	}
}

func TestSteeringReadOnlyWhenGrantedAndDue(t *testing.T) {
	setUsteer(t, "present")
	now := time.Unix(5_000, 0)
	p := steeringPoller(&now)
	p.target.Steering = false
	if s := steeringPoll(t, p); s.Steering != nil {
		t.Fatalf("ungranted target was read: %+v", s.Steering)
	}
	p.target.Steering = true
	if s := steeringPoll(t, p); s.Steering == nil {
		t.Fatal("granted target was not read on its first poll")
	}
	now = now.Add(SteeringReadInterval - time.Second)
	if s := steeringPoll(t, p); s.Steering != nil {
		t.Fatal("read again before the interval")
	}
	now = now.Add(time.Second)
	if s := steeringPoll(t, p); s.Steering == nil {
		t.Fatal("not read once the interval passed")
	}
}

func TestSteeringDecoderRefusesAGuessedNode(t *testing.T) {
	for name, raw := range map[string]string{
		"missing roam_events": `{"hostapd.wlan0":{"bssid":"02:00:00:00:00:01","ssid":"x","freq":2412,` +
			`"n_assoc":0,"noise":0,"load":0,"max_assoc":0}}`,
		"not a table": `[]`,
	} {
		if _, err := decodeSteeringNodes(json.RawMessage(raw), false); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
	nodes, err := decodeSteeringNodes(json.RawMessage(`{}`), true)
	if err != nil || nodes == nil || len(nodes) != 0 {
		t.Fatalf("no node = %v, %v; want an empty answer", nodes, err)
	}
	nodes, err = decodeSteeringNodes(json.RawMessage(`{"odd":{"bssid":"02:00:00:00:00:01","ssid":"x",`+
		`"freq":2412,"n_assoc":0,"noise":0,"load":0,"max_assoc":0,"roam_events":{"source":1,"target":2}}}`), true)
	if err != nil || nodes[0].Peer != "" || nodes[0].Iface != "" || nodes[0].RoamsIn != 1 {
		t.Fatalf("unformatted remote name = %+v, %v", nodes, err)
	}
}

func setACLGapForTest(t *testing.T, pairs ...[2]string) {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	t.Cleanup(admin.Close)
	list := make([]map[string]string, 0, len(pairs))
	for _, p := range pairs {
		list = append(list, map[string]string{"object": p[0], "method": p[1]})
	}
	if err := admin.Call(ctx, "__test", "set_acl_gap", map[string]any{"pairs": list}, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = admin.Call(context.Background(), "__test", "set_acl_gap", map[string]any{"pairs": []any{}}, nil)
	})
}

// A grant taken away from a router whose usteer is stopped: uhttpd answers
// -32000 before the ACL, so only the session.access check keeps this from
// reading "not running".
func TestSteeringRevokedGrantIsNotReadAsNotRunning(t *testing.T) {
	setUsteer(t, "absent")
	setACLGapForTest(t, [2]string{"usteer", "*"})
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	r := snap.Steering
	if r == nil || r.NotRunning() || r.Local.NotRegistered || r.Local.Cause != CausePermission ||
		r.Remote.Cause != CausePermission {
		t.Fatalf("reading = %+v", r)
	}
}

// usteer that never answers costs only its own reads: the poll's other
// readings arrive, and the reading says the reads timed out.
func TestSteeringHangDoesNotCostThePoll(t *testing.T) {
	setUsteer(t, "present")
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if err := admin.Call(ctx, "__test", "hold", map[string]any{"object": "usteer", "method": "local_info"}, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Call(context.Background(), "__test", "release_hold", nil, nil) })
	now := time.Unix(5_000, 0)
	snap := steeringPoll(t, steeringPoller(&now))
	if !snap.OK() || snap.Load == [3]float64{} {
		t.Fatalf("poll lost its readings: err %v", snap.Err)
	}
	r := snap.Steering
	// Each dump has its own request and deadline: the hung local read costs
	// only itself, and the peer read still answers.
	if r == nil || r.Local.Answered() || !r.Remote.Answered() || r.Local.Cause != CauseTransport {
		t.Fatalf("reading = %+v", r)
	}
}
