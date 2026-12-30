package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

func portKeys(t *testing.T, h *harness, id int64) (keys []string, missing []string, revision float64) {
	t.Helper()
	w := h.do(http.MethodGet, fmt.Sprintf("/api/v1/devices/%d/ports", id), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET ports: %d %s", w.Code, w.Body.String())
	}
	var res SwitchPortsResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	for _, p := range res.Ports {
		keys = append(keys, p.Key)
	}
	return keys, res.Order.Missing, float64(res.Order.Revision)
}

// The owner's order is applied to what the controller reads; a port it does
// not name is drawn after the ordered ones and a saved port that is gone is
// reported. A save must name every current port once, against the current
// revision, and is audited.
func TestPortOrderIsAppliedValidatedAndAudited(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("switch", true, nil)
	current := []string{"wan", "lan1", "lan2", "lan3"}
	h.srv.SwitchPorts = func(_ context.Context, id int64) (*SwitchPortsResult, error) {
		if id != dev.ID {
			return nil, ErrNoSuchDevice
		}
		res := &SwitchPortsResult{DeviceID: id, DeviceMAC: dev.MAC, Kind: "swconfig", State: "ok"}
		for _, k := range current {
			res.Ports = append(res.Ports, SwitchPort{Key: k, Name: k, Link: "up"})
		}
		return res, nil
	}
	path := fmt.Sprintf("/api/v1/devices/%d/ports/order", dev.ID)
	if w := h.do(http.MethodPut, path, map[string]any{"order": []string{"lan3", "wan"}, "revision": 0, "device": dev.MAC}); w.Code != http.StatusBadRequest {
		t.Fatalf("partial order: %d %s", w.Code, w.Body.String())
	}
	// An editor opened on another device (the ID since reused) is refused, whatever its draft.
	if w := h.do(http.MethodPut, path, map[string]any{"order": []string{"lan3", "lan2", "lan1", "wan"}, "revision": 0, "device": "02:00:00:00:00:99"}); w.Code != http.StatusConflict {
		t.Fatalf("replaced device: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, path, map[string]any{"order": []string{"lan3", "lan2", "lan1", "wan"}, "revision": 0, "device": dev.MAC}); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	keys, missing, rev := portKeys(t, h, dev.ID)
	if strings.Join(keys, ",") != "lan3,lan2,lan1,wan" || len(missing) != 0 || rev != 1 {
		t.Fatalf("ordered = %v missing = %v rev = %v", keys, missing, rev)
	}
	// The account that set the order is admin-only, as its audit event is.
	owner, err := h.db.AdminByName(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	adminCookies, adminCSRF := h.cookies, h.csrf
	token, _, err := h.srv.sessions.create(owner.ID, owner.Username, store.RoleViewer, "192.0.2.10", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h.cookies = []*http.Cookie{{Name: sessionCookie, Value: token}}
	if w := h.do(http.MethodGet, fmt.Sprintf("/api/v1/devices/%d/ports", dev.ID), nil); w.Code != http.StatusOK ||
		strings.Contains(w.Body.String(), "changed_by") {
		t.Fatalf("viewer sees the order's account: %d %s", w.Code, w.Body.String())
	}
	h.cookies, h.csrf = adminCookies, adminCSRF
	current = []string{"wan", "lan1", "lan2", "lan4"}
	keys, missing, _ = portKeys(t, h, dev.ID)
	if strings.Join(keys, ",") != "lan2,lan1,wan,lan4" || strings.Join(missing, ",") != "lan3" {
		t.Fatalf("after change = %v missing = %v", keys, missing)
	}
	if w := h.do(http.MethodPut, path, map[string]any{"order": []string{}, "revision": 0, "device": dev.MAC}); w.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, path, map[string]any{"order": []string{}, "revision": 1, "device": dev.MAC}); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	if keys, _, rev := portKeys(t, h, dev.ID); strings.Join(keys, ",") != "wan,lan1,lan2,lan4" || rev != 2 {
		t.Fatalf("after reset = %v rev = %v", keys, rev)
	}
	if n := h.auditCount(store.PortOrderEvent); n != 2 {
		t.Fatalf("audit rows = %d, want 2", n)
	}
	if w := h.do(http.MethodGet, "/api/v1/devices/9999/ports", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown device: %d", w.Code)
	}
}

// The port a device's default route leaves by gets the upward mark, whatever form the device's MAC is stored in;
// no other port does.
func TestPortTowardsTheInternetComesFromTheMeasuredUplink(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("gateway", true, nil)
	now := time.Now().UnixMilli()
	edge := &model.TopologyEdge{ChildNode: "device:" + strings.ToLower(dev.MAC), ParentNode: topology.InternetNode,
		ParentPort: "wan", Medium: "uplink", Confidence: "measured", ValidFrom: now, LastSeen: now,
		Evidence: []model.TopologyEvidence{{Kind: "default_route", Source: topology.SourceDefaultRoute, DeviceID: &dev.ID,
			Detail: map[string]any{"interface": "wan", "active": true}}}}
	if err := h.db.SaveTopologyEdge(context.Background(), edge); err != nil {
		t.Fatal(err)
	}
	h.srv.SwitchPorts = func(_ context.Context, id int64) (*SwitchPortsResult, error) {
		res := &SwitchPortsResult{DeviceID: id, DeviceMAC: strings.ToUpper(dev.MAC), Kind: "dsa", State: "ok"}
		for _, k := range []string{"wan", "lan1"} {
			res.Ports = append(res.Ports, SwitchPort{Key: k, Name: k, Interface: k, Link: "up"})
		}
		return res, nil
	}
	w := h.do(http.MethodGet, fmt.Sprintf("/api/v1/devices/%d/ports", dev.ID), nil)
	var res SwitchPortsResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != http.StatusOK {
		t.Fatalf("GET ports: %d %s", w.Code, w.Body.String())
	}
	for _, p := range res.Ports {
		if p.Upstream != (p.Key == "wan") {
			t.Fatalf("port %s upstream = %v", p.Key, p.Upstream)
		}
	}
}

// A device given no switch function has no Ports view whatever the probe
// found; one that has it says how its ports are read.
func TestDeviceSwitchPortsFollowsTheSwitchFunctionAndTheProbe(t *testing.T) {
	caps := func(switchPorts, dsa capability.State) string {
		r := capability.NewRegistry()
		r.Set(capability.FeatSwitchPorts, switchPorts)
		r.Set(capability.FeatDSA, dsa)
		b, _ := json.Marshal(r)
		return string(b)
	}
	at := int64(1)
	for _, tc := range []struct {
		functions []string
		caps      string
		want      string
	}{
		{[]string{"ap"}, caps(capability.Present, capability.Present), ""},
		{[]string{"switch"}, caps(capability.Present, capability.Present), "dsa"},
		{[]string{"ap", "switch"}, caps(capability.Present, capability.Absent), "swconfig"},
		{[]string{"switch"}, caps(capability.Absent, capability.Absent), ""},
		{[]string{"switch"}, caps(capability.NotObservable, capability.NotObservable), "unknown"},
		{[]string{"switch"}, "", "unknown"},
	} {
		d := &store.Device{AdoptedAt: &at, Functions: tc.functions, CapsJSON: tc.caps}
		if got := DeviceSwitchPorts(d); got != tc.want {
			t.Errorf("functions %v caps %s: %q, want %q", tc.functions, tc.caps, got, tc.want)
		}
	}
	if got := DeviceSwitchPorts(&store.Device{Functions: []string{"switch"}, CapsJSON: caps(capability.Present, capability.Present)}); got != "" {
		t.Fatalf("unadopted device: %q", got)
	}
}

// A swconfig port has no interface of its own, so a ghost rule there could
// never decide and is refused; flapping and degraded rules are still allowed.
func TestGhostRuleNeedsADSASwitch(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("swconfig-switch", true, nil)
	r := capability.NewRegistry()
	r.Set(capability.FeatSwitchPorts, capability.Present)
	r.Set(capability.FeatDSA, capability.Absent)
	b, _ := json.Marshal(r)
	dev.Functions, dev.CapsJSON = []string{"switch"}, string(b)
	if err := h.db.UpsertDevice(context.Background(), dev); err != nil {
		t.Fatal(err)
	}
	rule := func(condition string, threshold float64) map[string]any {
		return map[string]any{"name": condition, "condition": condition, "device_id": dev.ID, "threshold": threshold,
			"hold_seconds": 900, "cooldown_seconds": 3600, "urgency": "warning", "enabled": true}
	}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", rule("port_ghost", 0)); res.Code != http.StatusBadRequest ||
		!strings.Contains(res.Body.String(), "DSA") {
		t.Fatalf("ghost rule on a swconfig switch: %d %s", res.Code, res.Body.String())
	}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", rule("port_flapping", 4)); res.Code != http.StatusCreated {
		t.Fatalf("flapping rule on a swconfig switch: %d %s", res.Code, res.Body.String())
	}
}
