package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// The contradiction case without hardware: a seeded bridge FDB places the
// switch under the gateway, an operator pins it under the AP. The map draws
// the pin as "pinned" with manual evidence only, reports the FDB placement as
// contradicting, audits who pinned and unpinned, never touches the fleet, and
// unpinning draws the FDB placement again.
func TestTopologyPinIsDrawnAsAStatementAndContradictionIsReported(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.srv.Now = func() time.Time { return now }
	gateway := topologyDevice(t, h, "AA:BB:CC:00:00:01", "Gateway", now)
	ap := topologyDevice(t, h, "AA:BB:CC:00:00:02", "Hall AP", now)
	topologyDevice(t, h, "AA:BB:CC:00:00:03", "Desk switch", now)
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy

	fdb := model.TopologyEdge{
		ChildNode: "device:aa:bb:cc:00:00:03", ParentNode: "device:aa:bb:cc:00:00:01",
		ParentDeviceID: &gateway.ID, ParentPort: "lan4", Medium: "wired", Confidence: "inferred",
		ValidFrom: now.Add(-time.Minute).UnixMilli(), LastSeen: now.UnixMilli(),
		Evidence: []model.TopologyEvidence{{
			Kind: "bridge_fdb", Source: "brctl.showmacs", DeviceID: &gateway.ID,
			Detail: map[string]any{"bridge": "br-lan", "observed_mac": "aa:bb:cc:00:00:03"},
		}},
		Ambiguities: []string{},
	}
	if err := h.db.SaveTopologyEdge(ctx, &fdb); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{gateway.ID, ap.ID} {
		if err := h.db.SaveTopologySourceState(ctx, model.TopologySourceObservation{
			DeviceID: id, Source: "brctl.showmacs", State: model.TopologySourceObserved, ObservedAt: now.UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	readMap := func() topologyResponse {
		t.Helper()
		w := h.do(http.MethodGet, "/api/v1/topology", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("topology: %d %s", w.Code, w.Body.String())
		}
		var got topologyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	for name, body := range map[string]map[string]any{
		"self":          {"child_id": "device:aa:bb:cc:00:00:03", "parent_id": "device:aa:bb:cc:00:00:03"},
		"client parent": {"child_id": "device:aa:bb:cc:00:00:03", "parent_id": "client:aa:bb:cc:00:00:09"},
		"upper case":    {"child_id": "device:AA:BB:CC:00:00:03", "parent_id": "device:aa:bb:cc:00:00:02"},
		"bad port":      {"child_id": "device:aa:bb:cc:00:00:03", "parent_id": "device:aa:bb:cc:00:00:02", "parent_port": "lan 2"},
	} {
		if w := h.do(http.MethodPost, "/api/v1/topology/pins", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := h.do(http.MethodPost, "/api/v1/topology/pins", map[string]any{
		"child_id": "device:aa:bb:cc:00:00:03", "parent_id": "device:aa:bb:cc:00:00:99",
	}); w.Code != http.StatusNotFound {
		t.Fatalf("unknown parent: %d %s", w.Code, w.Body.String())
	}

	// Reading the map consults live presence; the pin writes themselves must
	// not reach the fleet at all.
	beforeSet := spy.calls.Load()
	set := h.do(http.MethodPost, "/api/v1/topology/pins", map[string]any{
		"child_id": "device:aa:bb:cc:00:00:03", "parent_id": "device:aa:bb:cc:00:00:02", "parent_port": "lan2",
	})
	if n := spy.calls.Load() - beforeSet; n != 0 {
		t.Fatalf("pinning made %d Fleet call(s)", n)
	}
	if set.Code != http.StatusOK {
		t.Fatalf("pin: %d %s", set.Code, set.Body.String())
	}
	pin := h.json(set)["pin"].(map[string]any)
	pinID := int64(pin["id"].(float64))
	if n := h.auditCount("topology_pin.set"); n != 1 {
		t.Fatalf("pin audits=%d", n)
	}

	// A pin is stated, never seen: the drawn link carries no last_seen on the
	// wire, and the pin's own time is created_at.
	rawMap := h.do(http.MethodGet, "/api/v1/topology", nil)
	var wire struct {
		Edges []map[string]any `json:"edges"`
		Pins  []map[string]any `json:"pins"`
	}
	if err := json.Unmarshal(rawMap.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire.Edges) != 1 || wire.Edges[0]["last_seen"] != nil || len(wire.Pins) != 1 || wire.Pins[0]["created_at"] == nil {
		t.Fatalf("wire edges=%v pins=%v, want no last_seen on the pinned link", wire.Edges, wire.Pins)
	}
	got := readMap()
	if len(got.Pins) != 1 {
		t.Fatalf("pins=%+v", got.Pins)
	}
	view := got.Pins[0]
	if view.State != "contradicted" || len(view.Contradicting) != 1 || view.Contradicting[0].ID != fdb.ID ||
		view.Contradicting[0].ParentID != "device:aa:bb:cc:00:00:01" || view.CreatedBy == "" {
		t.Fatalf("pin view=%+v, want the FDB placement reported as contradicting", view)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges=%+v, want only the pinned link drawn for the switch", got.Edges)
	}
	drawn := got.Edges[0]
	if drawn.ID != view.EdgeID || drawn.ID >= 0 || drawn.Confidence != "pinned" || drawn.ParentID != "device:aa:bb:cc:00:00:02" ||
		drawn.ParentPort != "lan2" || len(drawn.Evidence) != 1 || drawn.Evidence[0].Kind != "manual" {
		t.Fatalf("drawn=%+v", drawn)
	}
	for _, edge := range got.Edges {
		if edge.Confidence == "measured" {
			t.Fatalf("a pinned map counted a measured link: %+v", edge)
		}
	}
	// History reports what routers reported, never the pin.
	historyAt := now.UnixMilli()
	if w := h.do(http.MethodGet, "/api/v1/topology?at="+strconv.FormatInt(historyAt, 10), nil); w.Code != http.StatusOK {
		t.Fatalf("history: %d %s", w.Code, w.Body.String())
	} else {
		var past topologyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &past); err != nil {
			t.Fatal(err)
		}
		if len(past.Pins) != 0 || len(past.Edges) != 1 || past.Edges[0].Confidence != "inferred" {
			t.Fatalf("history edges=%+v pins=%+v", past.Edges, past.Pins)
		}
	}

	unpin := "/api/v1/topology/pins/" + strconv.FormatInt(pinID, 10)
	if w := h.do(http.MethodDelete, unpin, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("unpin without the version read: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodDelete, unpin+"?pinned_at="+strconv.FormatInt(view.CreatedAt-1, 10), nil); w.Code != http.StatusConflict {
		t.Fatalf("unpin from an older reading: %d %s", w.Code, w.Body.String())
	}
	unpin += "?pinned_at=" + strconv.FormatInt(view.CreatedAt, 10)
	beforeRemove := spy.calls.Load()
	if w := h.do(http.MethodDelete, unpin, nil); w.Code != http.StatusOK {
		t.Fatalf("unpin: %d %s", w.Code, w.Body.String())
	}
	if n := spy.calls.Load() - beforeRemove; n != 0 {
		t.Fatalf("unpinning made %d Fleet call(s)", n)
	}
	if n := h.auditCount("topology_pin.remove"); n != 1 {
		t.Fatalf("unpin audits=%d", n)
	}
	if w := h.do(http.MethodDelete, unpin, nil); w.Code != http.StatusNotFound {
		t.Fatalf("second unpin: %d", w.Code)
	}
	restored := readMap()
	if len(restored.Pins) != 0 || len(restored.Edges) != 1 || restored.Edges[0].ID != fdb.ID ||
		restored.Edges[0].Confidence != "inferred" || restored.Edges[0].ParentID != "device:aa:bb:cc:00:00:01" {
		t.Fatalf("after unpin edges=%+v pins=%+v, want the FDB placement back", restored.Edges, restored.Pins)
	}
}

// Two people arranging at once: the save made from a revision someone else has
// since replaced writes nothing and returns their layout with 409.
func TestTopologyLayoutSharedPerSiteWithConflict(t *testing.T) {
	h := newHarness(t)
	h.setup()
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	empty := h.json(h.do(http.MethodGet, "/api/v1/topology/layout?mode=current", nil))
	if empty["revision"] != float64(0) {
		t.Fatalf("fresh layout=%v", empty)
	}
	first := h.do(http.MethodPut, "/api/v1/topology/layout", map[string]any{
		"mode": "current", "revision": 0, "positions": map[string]any{"device:aa:bb:cc:00:00:01": map[string]any{"x": 300, "y": 120}},
	})
	if first.Code != http.StatusOK || h.json(first)["revision"] != float64(1) {
		t.Fatalf("first save: %d %s", first.Code, first.Body.String())
	}
	stale := h.do(http.MethodPut, "/api/v1/topology/layout", map[string]any{
		"mode": "current", "revision": 0, "positions": map[string]any{"device:aa:bb:cc:00:00:01": map[string]any{"x": 900, "y": 900}},
	})
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale save: %d %s", stale.Code, stale.Body.String())
	}
	body := h.json(stale)
	layout := body["layout"].(map[string]any)
	if body["code"] != "layout_changed" || layout["revision"] != float64(1) {
		t.Fatalf("conflict=%v", body)
	}
	huge := map[string]any{}
	for i := range 1000 {
		huge[strings.Repeat("€", 500)+strconv.Itoa(i)] = map[string]any{"x": 1, "y": 1}
	}
	for name, req := range map[string]map[string]any{
		"no revision":     {"mode": "current", "positions": map[string]any{}},
		"bad mode":        {"mode": "mine", "revision": 1, "positions": map[string]any{}},
		"negative":        {"mode": "current", "revision": 1, "positions": map[string]any{"a": map[string]any{"x": -1, "y": 0}}},
		"omitted":         {"mode": "current", "revision": 1},
		"null":            {"mode": "current", "revision": 1, "positions": nil},
		"missing y":       {"mode": "current", "revision": 1, "positions": map[string]any{"a": map[string]any{"x": 5}}},
		"null position":   {"mode": "current", "revision": 1, "positions": map[string]any{"a": nil}},
		"over a megabyte": {"mode": "current", "revision": 1, "positions": huge},
	} {
		if w := h.do(http.MethodPut, "/api/v1/topology/layout", req); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if kept := h.json(h.do(http.MethodGet, "/api/v1/topology/layout?mode=current", nil)); kept["revision"] != float64(1) {
		t.Fatalf("a refused save changed the layout: %v", kept)
	}
	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("layout saves made %d Fleet call(s)", n)
	}
}
