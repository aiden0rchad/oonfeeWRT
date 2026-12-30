package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

const (
	wgKeyA = "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA="
	wgKeyB = "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc="
)

// A peer is judged only once the owner sets a threshold: without one an old
// handshake, or none, is "off", never stale, because an idle peer does not
// handshake. With one, the boundary is inclusive (exactly the threshold is
// within), "never" is past it, and a handshake ahead of the read on the
// router's clock is not judged. Ages are on the router's clock when known.
func TestJudgeWireGuardPeerJudgesOnlyAgainstAnOwnerThreshold(t *testing.T) {
	const readAt = 1_764_200_000
	ms := func(s int64) *int64 { v := s * 1000; return &v }
	n := func(v int) *int { return &v }
	off := func(v int64) *int64 { return &v }
	cases := []struct {
		name      string
		peer      integrations.WireGuardPeer
		threshold *int
		offset    *int64
		want      string
		age       int64 // -1: none
	}{
		{"idle, no threshold", integrations.WireGuardPeer{HandshakeState: "observed", LastHandshake: ms(readAt - 7*86400)}, nil, nil, "off", 7 * 86400},
		{"never, no threshold", integrations.WireGuardPeer{HandshakeState: "never"}, nil, nil, "off", -1},
		{"at the threshold", integrations.WireGuardPeer{HandshakeState: "observed", LastHandshake: ms(readAt - 900)}, n(15), nil, "within", 900},
		{"a second past", integrations.WireGuardPeer{HandshakeState: "observed", LastHandshake: ms(readAt - 901)}, n(15), nil, "past", 901},
		{"never, with threshold", integrations.WireGuardPeer{HandshakeState: "never"}, n(15), nil, "never", -1},
		{"not read", integrations.WireGuardPeer{HandshakeState: "unavailable"}, n(15), nil, "unknown", -1},
		{"router clock ahead", integrations.WireGuardPeer{HandshakeState: "observed", LastHandshake: ms(readAt + 600)}, n(15), nil, "unknown", -1},
		// The router's clock runs 10 minutes ahead: its handshake 5 minutes
		// before its own now is 5 minutes old, not -5.
		{"router clock offset", integrations.WireGuardPeer{HandshakeState: "observed", LastHandshake: ms(readAt + 300)}, n(15), off(600), "within", 300},
		{"offset makes it stale", integrations.WireGuardPeer{HandshakeState: "observed", LastHandshake: ms(readAt - 600)}, n(15), off(600), "past", 1200},
	}
	for _, c := range cases {
		got, reason, age := JudgeWireGuardPeer(c.peer, c.threshold, readAt, c.offset)
		if got != c.want || reason == "" || (c.age < 0) != (age == nil) || (age != nil && *age != c.age) {
			t.Errorf("%s: %q (%s) age %v, want %q age %d", c.name, got, reason, age, c.want, c.age)
		}
		if strings.Contains(strings.ToLower(reason), "down") && !strings.Contains(reason, "not proof") && got != "off" {
			t.Errorf("%s calls a peer down: %s", c.name, reason)
		}
	}
}

func wgResult(dev *store.Device, readAt int64, peers ...WireGuardPeerView) *WireGuardPeersResult {
	return &WireGuardPeersResult{DeviceID: dev.ID, DeviceMAC: dev.MAC, State: "peers", ReadAt: &readAt,
		IntervalSeconds: 300, StaleAfterSeconds: 900,
		Interfaces: []WireGuardInterfaceView{{Name: "wg0", Peers: peers}}}
}

// The stale-handshake rule counts only thresholded peers past their
// threshold (or never handshaken) in a current read. It stays unknown, so
// it neither opens nor resolves an incident, while there is no current read
// or no peer has a threshold, and while a thresholded peer cannot be judged
// and none is past.
func TestWireGuardStaleEvidenceCountsOnlyThresholdedPeersOfACurrentRead(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	recent := now.Unix()
	dev := h.seedDevice("wg-router", true, &recent)
	rules := []alerts.RuleRecord{{Rule: alerts.Rule{Config: alerts.Config{DeviceID: dev.ID, Condition: alerts.WireGuardStale}, ID: 1}, TargetIdentity: dev.MAC}}
	var res *WireGuardPeersResult
	h.srv.WireGuardPeers = func(context.Context, int64) (*WireGuardPeersResult, error) { return res, nil }
	read := func() alerts.Evidence {
		t.Helper()
		evidence, err := h.srv.alertEvidence(context.Background(), rules, now)
		if err != nil {
			t.Fatal(err)
		}
		return evidence[1]
	}
	n := func(v int) *int { return &v }
	age := func(v int64) *int64 { return &v }
	idle := WireGuardPeerView{PublicKey: wgKeyA, HandshakeState: "observed", HandshakeAgeS: age(86400), Judgement: "off"}
	res = wgResult(dev, now.Unix()-60, idle)
	if e := read(); e.Known {
		t.Fatalf("no threshold judged: %+v", e)
	}
	within := WireGuardPeerView{PublicKey: wgKeyB, HandshakeState: "observed", HandshakeAgeS: age(60), StaleAfterMin: n(15), Judgement: "within"}
	res = wgResult(dev, now.Unix()-60, idle, within)
	if e := read(); !e.Known || e.Value != 0 || e.ObservedAt != now.Unix()-60 || e.MaxAge != 900 || e.MaxGap != 900 {
		t.Fatalf("within = %+v", e)
	}
	past := within
	past.HandshakeAgeS, past.Judgement = age(3600), "past"
	res = wgResult(dev, now.Unix()-60, idle, past)
	if e := read(); !e.Known || e.Value != 1 || !strings.Contains(e.Reason, "not proof") || !strings.Contains(e.Reason, "60 minutes old, threshold 15 minutes") {
		t.Fatalf("past = %+v", e)
	}
	unknown := within
	unknown.HandshakeAgeS, unknown.Judgement = nil, "unknown"
	res = wgResult(dev, now.Unix()-60, unknown)
	if e := read(); e.Known {
		t.Fatalf("unjudgeable peer resolved: %+v", e)
	}
	for _, state := range []string{"unavailable", "not_read"} {
		res = wgResult(dev, now.Unix()-60, past)
		res.State, res.Reason, res.Interfaces = state, "the router's access list refused it.", nil
		if e := read(); e.Known || !strings.Contains(e.Reason, "access list refused it") {
			t.Fatalf("%s = %+v", state, e)
		}
	}
	res = wgResult(dev, now.Unix()-901, past)
	if e := read(); e.Known {
		t.Fatalf("old read judged: %+v", e)
	}
	// A read of another router now under the rule's device ID is no evidence.
	res = wgResult(dev, now.Unix()-60, past)
	res.DeviceMAC = "02:00:00:00:99:99"
	if e := read(); e.Known {
		t.Fatalf("another router's read judged for this rule: %+v", e)
	}
	// Many thresholded peers: the count stays exact and the stored reason
	// stays within the alert state's 512-byte limit, which would otherwise
	// refuse the whole tick, in both the past and the unknown branches.
	var many, unjudged []WireGuardPeerView
	for i := range 40 {
		key := fmt.Sprintf("%08d", i) + wgKeyA[8:]
		many = append(many, WireGuardPeerView{PublicKey: key, HandshakeState: "never", StaleAfterMin: n(1440), Judgement: "never"})
		unjudged = append(unjudged, WireGuardPeerView{PublicKey: key, HandshakeState: "observed", StaleAfterMin: n(1440), Judgement: "unknown"})
	}
	for _, peers := range [][]WireGuardPeerView{many, unjudged} {
		res = wgResult(dev, now.Unix()-60, peers...)
		res.Interfaces[0].Name = "wireguard-vpn15"
		e := read()
		if len(e.Reason) > 512 || !strings.Contains(e.Reason, "and 38 more") || (peers[0].Judgement == "never" && e.Value != 40) {
			t.Fatalf("%d-byte reason, value %v: %s", len(e.Reason), e.Value, e.Reason)
		}
	}
}

// The peers view is readable by a viewer without the account that set a
// threshold; a threshold can be set only by the owner, only on a peer the
// current read lists, against the current revision, and is audited.
func TestWireGuardPeerThresholdIsOwnerOnlyAndOnlyOnAListedPeer(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("wg-router", true, nil)
	h.srv.WireGuardPeers = func(ctx context.Context, id int64) (*WireGuardPeersResult, error) {
		if id != dev.ID {
			return nil, ErrNoSuchDevice
		}
		settings, err := h.db.WireGuardPeerSettings(ctx, id)
		if err != nil {
			return nil, err
		}
		res := wgResult(dev, time.Now().Unix(), WireGuardPeerView{PublicKey: wgKeyA, Judgement: "off"})
		for i, p := range res.Interfaces[0].Peers {
			s := settings[store.WireGuardPeerKey{Interface: "wg0", PublicKey: p.PublicKey}]
			res.Interfaces[0].Peers[i].StaleAfterMin, res.Interfaces[0].Peers[i].SettingRevision = s.StaleAfterMin, s.Revision
			res.Interfaces[0].Peers[i].SettingChangedBy = s.ChangedBy
		}
		return res, nil
	}
	path := fmt.Sprintf("/api/v1/devices/%d/wireguard/peer-setting", dev.ID)
	body := func(key string, minutes any, revision int) map[string]any {
		return map[string]any{"interface": "wg0", "public_key": key, "stale_after_min": minutes, "revision": revision, "device": dev.MAC}
	}
	if w := h.do(http.MethodPut, path, body(wgKeyB, 30, 0)); w.Code != http.StatusConflict {
		t.Fatalf("unlisted peer: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, path, body(wgKeyA, 4, 0)); w.Code != http.StatusBadRequest {
		t.Fatalf("below the read interval: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, path, body(wgKeyA, 30, 0)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, path, body(wgKeyA, nil, 0)); w.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body.String())
	}
	if n := h.auditCount(store.WireGuardPeerSettingEvent); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	owner, err := h.db.AdminByName(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []store.AccountRole{store.RoleViewer, store.RoleAdmin} {
		token, _, err := h.srv.sessions.create(owner.ID, owner.Username, role, "192.0.2.10", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		h.cookies = []*http.Cookie{{Name: sessionCookie, Value: token}}
		w := h.do(http.MethodGet, fmt.Sprintf("/api/v1/devices/%d/wireguard", dev.ID), nil)
		var got WireGuardPeersResult
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s GET: %d %s", role, w.Code, w.Body.String())
		}
		p := got.Interfaces[0].Peers[0]
		if *p.StaleAfterMin != 30 || p.SettingRevision != 1 || (p.SettingChangedBy != "") != (role == store.RoleAdmin) {
			t.Fatalf("%s sees %+v", role, p)
		}
	}
	if w := h.do(http.MethodGet, "/api/v1/devices/9999/wireguard", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown device: %d", w.Code)
	}
}
