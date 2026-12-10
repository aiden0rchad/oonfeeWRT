package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// The rack's write routes check what was entered before anything is stored:
// an overlapping slot, a slot past the top or bottom, a device twice, a missing
// field, a typed label or a device that is not adopted is refused with nothing
// written. A slot's label is the device's name, a save is audited, and a save
// from a stale revision returns the stored rack with 409. None of it reaches a
// router.
func TestRackRoutesValidateAuditAndNeverTouchTheFleet(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	h.srv.Now = func() time.Time { return now }
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	topologyDevice(t, h, "AA:BB:CC:00:39:01", "Studio gateway", now)
	topologyDevice(t, h, "AA:BB:CC:00:39:02", "Core switch", now)
	gw, core := "device:aa:bb:cc:00:39:01", "device:aa:bb:cc:00:39:02"

	empty := h.json(h.do(http.MethodGet, "/api/v1/topology/rack", nil))
	if empty["revision"] != float64(0) || empty["rack"] != nil {
		t.Fatalf("fresh rack=%v", empty)
	}
	slot := func(node string, position, height int) map[string]any {
		return map[string]any{"node_id": node, "position_u": position, "height_u": height}
	}
	for name, c := range map[string]struct {
		body map[string]any
		code string
	}{
		"overlap": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{slot(core, 8, 2), slot(gw, 9, 1)}}, "rack_invalid"},
		"past the top": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{slot(core, 12, 2)}}, "rack_invalid"},
		"below the bottom": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{slot(core, 0, 1)}}, "rack_invalid"},
		"twice": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{slot(core, 1, 1), slot(core, 3, 1)}}, "rack_invalid"},
		"not adopted": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{slot("device:aa:bb:cc:00:39:09", 1, 1)}}, "rack_device_not_adopted"},
		"no slots": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12}, ""},
		"no height": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{map[string]any{"node_id": core, "position_u": 1}}}, ""},
		"no revision": {map[string]any{"name": "Studio rack", "height_u": 12, "slots": []any{}}, ""},
		"a typed label": {map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
			"slots": []any{map[string]any{"node_id": core, "position_u": 1, "height_u": 1, "label": "typed"}}}, ""},
	} {
		w := h.do(http.MethodPut, "/api/v1/topology/rack", c.body)
		if w.Code != http.StatusBadRequest || (c.code != "" && h.json(w)["code"] != c.code) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if kept := h.json(h.do(http.MethodGet, "/api/v1/topology/rack", nil)); kept["revision"] != float64(0) || h.auditCount("topology_rack.save") != 0 {
		t.Fatalf("a refused save changed the rack: %v", kept)
	}

	saved := h.do(http.MethodPut, "/api/v1/topology/rack", map[string]any{"revision": 0, "name": "Studio rack", "height_u": 12,
		"slots": []any{slot(core, 8, 2), slot(gw, 10, 1)}})
	if saved.Code != http.StatusOK {
		t.Fatalf("save: %d %s", saved.Code, saved.Body.String())
	}
	layout := h.json(saved)["layout"].(map[string]any)
	slots := layout["rack"].(map[string]any)["slots"].([]any)
	if layout["revision"] != float64(1) || layout["updated_at"] != float64(now.UnixMilli()) || len(slots) != 2 ||
		slots[0].(map[string]any)["label"] != "Studio gateway" || slots[1].(map[string]any)["label"] != "Core switch" {
		t.Fatalf("saved=%v", layout)
	}
	if n := h.auditCount("topology_rack.save"); n != 1 {
		t.Fatalf("rack audits=%d", n)
	}
	stale := h.do(http.MethodPut, "/api/v1/topology/rack", map[string]any{"revision": 0, "name": "Other", "height_u": 42, "slots": []any{}})
	if body := h.json(stale); stale.Code != http.StatusConflict || body["code"] != "rack_changed" ||
		body["layout"].(map[string]any)["revision"] != float64(1) {
		t.Fatalf("stale save: %d %v", stale.Code, body)
	}
	if w := h.do(http.MethodDelete, "/api/v1/topology/rack", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("removal without a revision: %d %s", w.Code, w.Body.String())
	}
	removed := h.do(http.MethodDelete, "/api/v1/topology/rack?revision=1", nil)
	if body := h.json(removed); removed.Code != http.StatusOK || body["layout"].(map[string]any)["rack"] != nil ||
		h.auditCount("topology_rack.remove") != 1 {
		t.Fatalf("remove: %d %v", removed.Code, body)
	}
	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("rack routes made %d Fleet call(s)", n)
	}
}

// A rack name reaches the store as sent: Go would turn malformed UTF-8 or an
// unpaired surrogate escape into U+FFFD, so both are refused and nothing is
// written, while a U+FFFD the client really sent is kept. A viewer cannot save.
func TestRackSaveRefusesNamesGoWouldRewrite(t *testing.T) {
	h := newHarness(t)
	h.setup()
	raw := func(body string) *httptest.ResponseRecorder {
		req := h.request(http.MethodPut, "/api/v1/topology/rack", nil)
		req.Body = io.NopCloser(strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, req)
		return w
	}
	for name, body := range map[string]string{
		"malformed UTF-8":     "{\"revision\":0,\"name\":\"R\xff\",\"height_u\":12,\"slots\":[]}",
		"lone high surrogate": `{"revision":0,"name":"R\ud800","height_u":12,"slots":[]}`,
		"lone low surrogate":  `{"revision":0,"name":"R\uDC00x","height_u":12,"slots":[]}`,
		"masked by U+FFFD":    `{"revision":0,"name":"\ufffdR\ud800","height_u":12,"slots":[]}`,
		"high then not low":   `{"revision":0,"name":"R\ud800\u0041","height_u":12,"slots":[]}`,
	} {
		if w := raw(body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if h.auditCount("topology_rack.save") != 0 {
		t.Fatal("a refused name was saved")
	}
	for i, body := range []string{
		`{"revision":0,"name":"R\ufffd","height_u":12,"slots":[]}`,
		"{\"revision\":1,\"name\":\"S\uFFFD\",\"height_u\":12,\"slots\":[]}",
		`{"revision":2,"name":"R\ud83d\ude00","height_u":12,"slots":[]}`,
	} {
		if w := raw(body); w.Code != http.StatusOK {
			t.Fatalf("valid name %d refused: %d %s", i, w.Code, w.Body.String())
		}
	}
	if got := h.json(h.do(http.MethodGet, "/api/v1/topology/rack", nil))["rack"].(map[string]any)["name"]; got != "R\U0001F600" {
		t.Fatalf("stored name=%q", got)
	}

	// An owner's token with a viewer ceiling, and the owner's own cookie without the CSRF header: both refused.
	_, secret := h.createToken(map[string]any{"name": "read", "role": "viewer"})
	put := map[string]any{"revision": 3, "name": "V", "height_u": 12, "slots": []any{}}
	if w := h.bearer(http.MethodPut, "/api/v1/topology/rack", secret, put); w.Code != http.StatusForbidden {
		t.Fatalf("viewer-ceiling token save: %d %s", w.Code, w.Body.String())
	}
	if w := h.bearer(http.MethodDelete, "/api/v1/topology/rack?revision=3", secret, nil); w.Code != http.StatusForbidden {
		t.Fatalf("viewer-ceiling token removal: %d %s", w.Code, w.Body.String())
	}
	csrf := h.csrf
	h.csrf = ""
	if w := h.do(http.MethodPut, "/api/v1/topology/rack", put); w.Code != http.StatusForbidden {
		t.Fatalf("save without CSRF: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodDelete, "/api/v1/topology/rack?revision=3", nil); w.Code != http.StatusForbidden {
		t.Fatalf("removal without CSRF: %d %s", w.Code, w.Body.String())
	}
	h.csrf = csrf

	owner, err := h.db.AdminByName(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.CreateAdmin(context.Background(), "reader", owner.PassHash, store.RoleViewer,
		store.AccountActor{AdminID: owner.ID, Username: owner.Username}); err != nil {
		t.Fatal(err)
	}
	loginAs(t, h, "reader")
	if w := h.do(http.MethodPut, "/api/v1/topology/rack", map[string]any{"revision": 3, "name": "V", "height_u": 12, "slots": []any{}}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer save: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodDelete, "/api/v1/topology/rack?revision=3", nil); w.Code != http.StatusForbidden {
		t.Fatalf("viewer removal: %d %s", w.Code, w.Body.String())
	}
	rack := h.json(h.do(http.MethodGet, "/api/v1/topology/rack", nil))
	if rack["revision"] != float64(3) || h.auditCount("topology_rack.save") != 3 || h.auditCount("topology_rack.remove") != 0 {
		t.Fatalf("a refused write changed the rack: %v", rack)
	}
}
