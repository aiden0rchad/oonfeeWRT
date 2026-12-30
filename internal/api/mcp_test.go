package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// mcpPost sends one JSON-RPC message to /mcp the way a 2026-07-28 client
// does: the metadata in the body and mirrored in the headers.
func (h *harness) mcpPost(secret string, body map[string]any, headers map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	blob, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(blob))
	req.Host = testSetupHost
	req.RemoteAddr = "192.0.2.30:4000"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	return w
}

// mcpRequest is a modern request with its headers.
func mcpRequest(id int, method string, params map[string]any) (map[string]any, map[string]string) {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    mcpModernVersion,
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "test-client", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	headers := map[string]string{"MCP-Protocol-Version": mcpModernVersion, "Mcp-Method": method}
	if name, ok := params["name"].(string); ok {
		headers["Mcp-Name"] = name
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, headers
}

func (h *harness) mcpCall(secret string, id int, method string, params map[string]any) *httptest.ResponseRecorder {
	h.t.Helper()
	body, headers := mcpRequest(id, method, params)
	return h.mcpPost(secret, body, headers)
}

func (h *harness) setMCPAccess(enabled bool) map[string]any {
	h.t.Helper()
	w := h.do(http.MethodPut, "/api/v1/mcp", map[string]any{"enabled": enabled})
	if w.Code != http.StatusOK {
		h.t.Fatalf("set assistant access: %d %s", w.Code, w.Body.String())
	}
	return h.json(w)
}

func rpcErrorCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var resp struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Error == nil {
		t.Fatalf("not a JSON-RPC error (%d): %s", w.Code, w.Body.String())
	}
	return resp.Error.Code
}

func TestMCPBoundsUntrustedDeviceTextInBothContents(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	d := h.seedDevice("hall-ap", true, nil)
	d.Name = "Hall\n\t\x00" + strings.Repeat("界", 140)
	if err := h.db.UpsertDevice(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetFirmware(context.Background(), d.ID, "OpenWrt\r\n\x1b"+strings.Repeat("界", 3000)); err != nil {
		t.Fatal(err)
	}
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	w := h.mcpCall(secret, 1, "tools/call", map[string]any{"name": "list_network_devices", "arguments": map[string]any{}})
	var response struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			StructuredContent struct {
				Devices []mcpDevice `json:"devices"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Result.StructuredContent.Devices) != 1 || len(response.Result.Content) != 1 {
		t.Fatalf("device result: %d %s", w.Code, w.Body.String())
	}
	var textContent struct {
		Devices []mcpDevice `json:"devices"`
	}
	if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &textContent); err != nil || len(textContent.Devices) != 1 {
		t.Fatalf("text content=%+v err=%v", textContent, err)
	}
	for _, device := range []mcpDevice{response.Result.StructuredContent.Devices[0], textContent.Devices[0]} {
		if device.Name != "Hall"+strings.Repeat("界", 116) || device.Firmware != "OpenWrt"+strings.Repeat("界", 89) {
			t.Fatalf("unbounded or unsanitized device: %+v", device)
		}
	}
	if got := mcpRuleName(1, "Rule\n\u2028\x00"+strings.Repeat("界", 140), "device"); got != "Rule"+strings.Repeat("界", 116) {
		t.Fatalf("rule name=%q", got)
	}
	if !strings.Contains(mcpInstructions, "untrusted") {
		t.Fatal("server instructions do not mark free text as untrusted")
	}
	for _, tool := range mcpTools {
		if !strings.Contains(tool.Description, "untrusted") {
			t.Errorf("%s does not mark free text as untrusted", tool.Name)
		}
	}
}

func TestMCPUnknownResponseIDIsExplicitNull(t *testing.T) {
	w := httptest.NewRecorder()
	writeRPCError(w, http.StatusBadRequest, nil, rpcParseError, "invalid JSON", nil)
	for _, body := range [][]byte{w.Body.Bytes(), rpcFail(nil, http.StatusBadRequest, "invalid_request", rpcInvalidRequest, "invalid id", nil).body} {
		var response map[string]json.RawMessage
		if err := json.Unmarshal(body, &response); err != nil || string(response["id"]) != "null" {
			t.Errorf("error has no null id: %s", body)
		}
	}
}

func TestMCPAnswersNothingUntilTheOwnerTurnsItOn(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})

	if w := h.mcpCall(secret, 1, "tools/list", nil); w.Code != http.StatusNotFound {
		t.Fatalf("off: %d %s", w.Code, w.Body.String())
	}
	if n := h.auditCount(store.MCPCallEvent); n != 0 {
		t.Fatalf("a call was recorded while access was off: %d", n)
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/mcp", nil)); v["enabled"] != false ||
		len(v["tools"].([]any)) != len(mcpTools) {
		t.Fatalf("setting: %v", v)
	}

	if v := h.setMCPAccess(true); v["changed"] != true || v["enabled"] != true {
		t.Fatalf("enable: %v", v)
	}
	if v := h.setMCPAccess(true); v["changed"] != false {
		t.Fatalf("an identical change claimed a change: %v", v)
	}
	if n := h.auditCount(store.MCPEnabledEvent); n != 1 {
		t.Fatalf("enable audit rows = %d", n)
	}
	if w := h.mcpCall(secret, 2, "tools/list", nil); w.Code != http.StatusOK {
		t.Fatalf("on: %d %s", w.Code, w.Body.String())
	}

	h.setMCPAccess(false)
	if n := h.auditCount(store.MCPDisabledEvent); n != 1 {
		t.Fatalf("disable audit rows = %d", n)
	}
	if w := h.mcpCall(secret, 3, "tools/list", nil); w.Code != http.StatusNotFound {
		t.Fatalf("off again: %d %s", w.Code, w.Body.String())
	}
}

// Only an assistant token, whose ceiling is viewer, is accepted on /mcp, and
// an assistant token is refused everywhere else.
func TestMCPRefusesEveryTokenButAnAssistantToken(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)

	assistantCreate := h.secure(http.MethodPost, "/api/v1/tokens",
		map[string]any{"name": "too strong", "role": "operator", "assistant": true})
	assertCodedError(t, assistantCreate, http.StatusBadRequest, "invalid_role")

	for _, role := range []string{"operator", "admin"} {
		_, secret := h.createToken(map[string]any{"name": role, "role": role})
		w := h.mcpCall(secret, 1, "tools/list", nil)
		if w.Code != http.StatusForbidden || rpcErrorCode(t, w) != mcpErrForbidden ||
			strings.Contains(w.Body.String(), "get_network_summary") {
			t.Fatalf("%s token: %d %s", role, w.Code, w.Body.String())
		}
	}
	// A higher-role token stored as an assistant token (the store refuses to
	// make one; this is a row written behind its back) is refused as well.
	forgedID, forged := h.createToken(map[string]any{"name": "forged", "role": "admin"})
	if _, err := h.db.SQL().Exec(`INSERT INTO mcp_tokens (token_id) VALUES (?)`, forgedID); err != nil {
		t.Fatal(err)
	}
	if w := h.mcpCall(forged, 1, "tools/list", nil); w.Code != http.StatusForbidden {
		t.Fatalf("admin assistant token: %d %s", w.Code, w.Body.String())
	}

	_, script := h.createToken(map[string]any{"name": "script viewer"})
	if w := h.mcpCall(script, 1, "tools/list", nil); w.Code != http.StatusForbidden {
		t.Fatalf("ordinary viewer token: %d %s", w.Code, w.Body.String())
	}

	_, assistant := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	if w := h.mcpCall(assistant, 1, "tools/list", nil); w.Code != http.StatusOK {
		t.Fatalf("assistant token: %d %s", w.Code, w.Body.String())
	}
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", assistant, nil),
		http.StatusForbidden, "assistant_token")

	// A browser session is not a credential here.
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	req.Host = testSetupHost
	for _, c := range h.cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("cookie session: %d %s", w.Code, w.Body.String())
	}

	var refused int
	if err := h.db.SQL().QueryRow(`SELECT COUNT(*) FROM events WHERE event=?
AND json_extract(detail_json,'$.outcome') IN ('refused_role','refused_token_kind')`, store.MCPCallEvent).Scan(&refused); err != nil {
		t.Fatal(err)
	}
	if refused != 4 {
		t.Fatalf("refused calls on record = %d, want 4", refused)
	}
}

// tableSnapshot is every row of every table, except the events a call is
// allowed to add, as text.
func tableSnapshot(t *testing.T, db *store.DB) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.SQL().QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	out := map[string]string{}
	for _, table := range tables {
		query := `SELECT * FROM "` + table + `"`
		if table == "events" {
			query += ` WHERE event <> '` + store.MCPCallEvent + `' ORDER BY id`
		}
		rows, err := db.SQL().QueryContext(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		var b strings.Builder
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%v\n", values)
		}
		rows.Close()
		out[table] = b.String()
	}
	return out
}

// mcpSeedNetwork stores what must never reach an assistant: an adopted device
// whose stored name is its own MAC (adoption names a device so when nothing
// else is known), a device waiting for adoption, a client watched by a
// client_offline rule named after it, a firing incident on the MAC-named
// device, and a failed speed test whose error names an address and a host.
// It returns those identifiers.
func mcpSeedNetwork(t *testing.T, h *harness) (leaks []string) {
	t.Helper()
	ctx := context.Background()
	start := time.Now()
	now := start
	h.srv.Now = func() time.Time { return now }
	h.srv.Alerts.Now = h.srv.Now
	recent := now.Add(-10 * time.Second).Unix()
	stale := now.Add(-time.Hour).Unix()
	adopted := int64(1)
	hall := h.seedDevice("hall-ap", true, &recent)
	macNamed := &store.Device{MAC: "aa:bb:cc:5e:ed:01", Host: "192.0.2.77", Name: "aa:bb:cc:5e:ed:01",
		Role: "ap", LastSeen: &stale, AdoptedAt: &adopted}
	pending := &store.Device{MAC: "aa:bb:cc:5e:ed:02", Host: "192.0.2.78", Name: "Pending Box", Role: "ap"}
	for _, d := range []*store.Device{macNamed, pending} {
		if err := h.db.UpsertDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	h.fleet.tier[hall.ID], h.fleet.tier[macNamed.ID] = collector.Baseline, collector.Baseline
	if err := h.db.UpsertClients(ctx, []store.SeenClient{{
		MAC: "00:11:32:aa:bb:06", Name: "Private Laptop", IPv4: "192.168.7.42", Scope: store.ScopeLocal,
	}}, now.Unix()); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []map[string]any{
		{"name": "Private Laptop offline", "condition": alerts.ClientOffline, "mac": "00:11:32:aa:bb:06",
			"hold_seconds": alerts.ClientOfflineDefaultHold, "cooldown_seconds": 3600, "urgency": "warning", "enabled": true},
		{"name": "Shed AP offline", "condition": "device_offline", "device_id": macNamed.ID,
			"hold_seconds": 120, "cooldown_seconds": 3600, "urgency": "critical", "enabled": true},
	} {
		if res := h.do(http.MethodPost, "/api/v1/alerts/rules", rule); res.Code != http.StatusCreated {
			t.Fatalf("rule: %d %s", res.Code, res.Body.String())
		}
	}
	// Offline evidence is fresh for 120 s, so tick each minute past the hold.
	for range 4 {
		if err := h.srv.Alerts.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if list, err := h.srv.Alerts.List(ctx); err != nil || list.Counts.OpenIncidents == 0 {
		t.Fatalf("no incident seeded: %+v %v", list, err)
	}
	job := speedtest.Job{ID: "failed-test", State: "queued", Phase: "queued", Provider: "test",
		Method: "controller-http-single-stream-v1", Provenance: "controller-host",
		Endpoint: "https://speed.private.example/down", EstimatedBytes: 100, PlanID: "sha256:test",
		ActorAdminID: 1, ActorUsername: "owner", CreatedAt: start.Unix()}
	if _, err := h.db.CreateSpeedTest(ctx, job, 10); err != nil {
		t.Fatal(err)
	}
	if err := h.db.StartSpeedTest(ctx, job.ID, start.Unix()+1); err != nil {
		t.Fatal(err)
	}
	if err := h.db.FinishSpeedTest(ctx, job.ID, "failed", speedtest.Measurement{},
		"dial tcp 10.9.8.7:443: lookup speed.private.example", start.Unix()+2, 10); err != nil {
		t.Fatal(err)
	}
	return []string{hall.MAC, hall.Host, macNamed.MAC, macNamed.Host, pending.MAC, pending.Host, "Pending Box",
		"00:11:32:aa:bb:06", "Private Laptop", "192.168.7.42", "10.9.8.7", "speed.private.example"}
}

// failingProvisioner and failingScanner stand in for everything that can
// reach a router; a tool that called either fails the test.
type failingProvisioner struct{ t *testing.T }

func (p failingProvisioner) Preview(context.Context, []int64) (*PreviewResult, error) {
	p.t.Error("an assistant tool asked for a router preview")
	return nil, context.Canceled
}

func (p failingProvisioner) ApplySite(context.Context, ApplyRequest) (*ApplyResult, error) {
	p.t.Error("an assistant tool applied to a router")
	return nil, context.Canceled
}

type failingScanner struct{ t *testing.T }

func (s failingScanner) ScanRadio(context.Context, int64, string) (model.RadioScan, []model.RadioScanBSS, error) {
	s.t.Error("an assistant tool started a radio scan")
	return model.RadioScan{}, nil, context.Canceled
}

type failingSpeedRunner struct{ t *testing.T }

func (r failingSpeedRunner) Descriptor() speedtest.Descriptor {
	return (&controlledSpeedRunner{}).Descriptor()
}

func (r failingSpeedRunner) Run(context.Context, func(speedtest.Progress)) (speedtest.Measurement, error) {
	r.t.Error("an assistant tool ran a speed test")
	return speedtest.Measurement{}, context.Canceled
}

// mcpToolResultKey is a top-level field each tool's structured result must
// carry, so a call that answered something else is caught.
var mcpToolResultKey = map[string]string{
	"get_network_summary":  "devices",
	"list_network_devices": "devices",
	"list_alerts":          "incidents",
	"get_wan_status":       "metrics",
	"list_speed_tests":     "tests",
}

// Every tool listed is called, with no arguments and with its widest
// arguments. Each call answers its own id with a structured result and no
// error; changes no table (beyond its own audit row) and no alert state;
// raises no device's poll rate; touches no router-facing collaborator; and
// returns no MAC, address, pending device, client identity or speed-test
// error text. Each tool is annotated read only.
func TestMCPEveryToolIsReadOnly(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	leaks := mcpSeedNetwork(t, h)
	h.srv.Provision = failingProvisioner{t}
	h.srv.RadioScan = failingScanner{t}
	installSpeedRunner(h, failingSpeedRunner{t})
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	// The token's first use writes its first-use record; take it before the
	// snapshots.
	if w := h.mcpCall(secret, 1, "ping", nil); w.Code != http.StatusOK {
		t.Fatalf("ping: %d %s", w.Code, w.Body.String())
	}

	w := h.mcpCall(secret, 2, "tools/list", nil)
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed.Result.Tools) != len(mcpTools) {
		t.Fatalf("tools/list: %d %s", w.Code, w.Body.String())
	}
	widest := map[string]map[string]any{
		"list_network_devices": {"limit": mcpMaxDevices},
		"list_alerts":          {"include_resolved": true, "limit": mcpMaxIncidents},
		"list_speed_tests":     {"limit": mcpMaxSpeedTests},
	}
	id, calls := 10, 0
	for _, tool := range listed.Result.Tools {
		if tool.Annotations["readOnlyHint"] != true || tool.Annotations["destructiveHint"] != false {
			t.Fatalf("%s is not annotated read only: %v", tool.Name, tool.Annotations)
		}
		key, ok := mcpToolResultKey[tool.Name]
		if !ok {
			t.Fatalf("%s has no expected result field in this test", tool.Name)
		}
		for _, args := range []map[string]any{{}, widest[tool.Name]} {
			if args == nil {
				continue
			}
			before := tableSnapshot(t, h.db)
			id++
			calls++
			w := h.mcpCall(secret, id, "tools/call", map[string]any{"name": tool.Name, "arguments": args})
			var resp struct {
				ID     *int            `json:"id"`
				Error  json.RawMessage `json:"error"`
				Result *struct {
					IsError           *bool                      `json:"isError"`
					StructuredContent map[string]json.RawMessage `json:"structuredContent"`
				} `json:"result"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.ID == nil ||
				*resp.ID != id || resp.Error != nil || resp.Result == nil || resp.Result.IsError == nil ||
				*resp.Result.IsError || resp.Result.StructuredContent[key] == nil {
				t.Fatalf("%s %v: %d %s", tool.Name, args, w.Code, w.Body.String())
			}
			lower := strings.ToLower(w.Body.String())
			for _, leak := range leaks {
				if strings.Contains(lower, strings.ToLower(leak)) {
					t.Fatalf("%s returned %q: %s", tool.Name, leak, w.Body.String())
				}
			}
			after := tableSnapshot(t, h.db)
			for table, rows := range before {
				if after[table] != rows {
					t.Fatalf("%s changed table %s:\nbefore %s\nafter  %s", tool.Name, table, rows, after[table])
				}
			}
		}
	}
	// The incident on the MAC-named device is listed, by number.
	alertsBody := h.mcpCall(secret, 99, "tools/call", map[string]any{"name": "list_alerts"}).Body.String()
	if !strings.Contains(alertsBody, `"device_name":"device `) {
		t.Fatalf("incident on the MAC-named device not listed by number: %s", alertsBody)
	}

	h.fleet.mu.Lock()
	focused := len(h.fleet.focused)
	h.fleet.mu.Unlock()
	if focused != 0 {
		t.Fatalf("a tool raised a device's poll rate: %d", focused)
	}
	if n := h.auditCount(store.MCPCallEvent); n != 3+calls {
		t.Fatalf("call records = %d, want %d", n, 3+calls)
	}
}

func TestMCPProtocolEdges(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})

	// Legacy handshake: no headers, negotiated down to a served version.
	init := h.mcpPost(secret, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "legacy", "version": "1"}}}, nil)
	if !strings.Contains(init.Body.String(), `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize: %d %s", init.Code, init.Body.String())
	}
	if w := h.mcpPost(secret, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		map[string]string{"MCP-Protocol-Version": "2025-06-18"}); w.Code != http.StatusAccepted || w.Body.Len() != 0 {
		t.Fatalf("notification: %d %s", w.Code, w.Body.String())
	}
	if w := h.mcpPost(secret, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
		map[string]string{"MCP-Protocol-Version": "2025-11-25"}); w.Code != http.StatusOK ||
		strings.Contains(w.Body.String(), "resultType") {
		t.Fatalf("legacy tools/list: %d %s", w.Code, w.Body.String())
	}

	unsupported := h.mcpPost(secret, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"},
		map[string]string{"MCP-Protocol-Version": "1900-01-01"})
	if unsupported.Code != http.StatusBadRequest || rpcErrorCode(t, unsupported) != mcpUnsupportedVersion ||
		!strings.Contains(unsupported.Body.String(), mcpModernVersion) {
		t.Fatalf("unsupported: %d %s", unsupported.Code, unsupported.Body.String())
	}

	body, headers := mcpRequest(4, "tools/call", map[string]any{"name": "get_wan_status"})
	headers["Mcp-Name"] = "list_speed_tests"
	if w := h.mcpPost(secret, body, headers); w.Code != http.StatusBadRequest || rpcErrorCode(t, w) != mcpHeaderMismatch {
		t.Fatalf("Mcp-Name mismatch: %d %s", w.Code, w.Body.String())
	}
	body, headers = mcpRequest(5, "tools/call", map[string]any{"name": "get_wan_status"})
	headers["Mcp-Name"] = "=?base64?Z2V0X3dhbl9zdGF0dXM=?="
	if w := h.mcpPost(secret, body, headers); w.Code != http.StatusOK {
		t.Fatalf("base64 Mcp-Name: %d %s", w.Code, w.Body.String())
	}
	body, headers = mcpRequest(6, "tools/list", nil)
	delete(body["params"].(map[string]any), "_meta")
	if w := h.mcpPost(secret, body, headers); w.Code != http.StatusBadRequest || rpcErrorCode(t, w) != rpcInvalidParams {
		t.Fatalf("missing _meta: %d %s", w.Code, w.Body.String())
	}
	if w := h.mcpCall(secret, 7, "resources/list", nil); w.Code != http.StatusNotFound ||
		rpcErrorCode(t, w) != rpcMethodNotFound {
		t.Fatalf("unknown method: %d %s", w.Code, w.Body.String())
	}
	bad := h.mcpCall(secret, 8, "tools/call", map[string]any{"name": "list_network_devices",
		"arguments": map[string]any{"limit": 1000}})
	if !strings.Contains(bad.Body.String(), `"isError":true`) {
		t.Fatalf("out-of-range limit: %d %s", bad.Code, bad.Body.String())
	}
	if w := h.mcpPost(secret, map[string]any{"jsonrpc": "2.0", "id": 9, "method": "tools/list",
		"params": map[string]any{"pad": strings.Repeat("x", mcpMaxRequestBytes)}}, nil); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: %d", w.Code)
	}
	// Invalid envelopes: each kind of fault has its own code, and an id that
	// is not echoed safely is never echoed.
	longID := strings.Repeat("i", mcpMaxIDBytes)
	for name, tc := range map[string]struct {
		body    any
		headers map[string]string
		status  int
		code    int
	}{
		"long id":            {map[string]any{"jsonrpc": "2.0", "id": longID, "method": "ping"}, nil, http.StatusBadRequest, rpcInvalidRequest},
		"not 2.0":            {map[string]any{"jsonrpc": "1.0", "id": 1, "method": "ping"}, nil, http.StatusBadRequest, rpcInvalidRequest},
		"params not object":  {map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping", "params": []int{1}}, nil, http.StatusBadRequest, rpcInvalidParams},
		"modern notify bare": {map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled"}, map[string]string{"MCP-Protocol-Version": mcpModernVersion}, http.StatusBadRequest, mcpHeaderMismatch},
		"text body":          {map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}, map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType, rpcInvalidRequest},
		"stream only":        {map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}, map[string]string{"Accept": "text/event-stream"}, http.StatusNotAcceptable, rpcInvalidRequest},
		"json refused by q":  {map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}, map[string]string{"Accept": "*/*, application/json;q=0.000"}, http.StatusNotAcceptable, rpcInvalidRequest},
		"modern initialize": {map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
			"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "x", "version": "1"}}},
			map[string]string{"MCP-Protocol-Version": mcpModernVersion}, http.StatusBadRequest, rpcInvalidRequest},
		"client without version": {map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
			"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "x"}}},
			nil, http.StatusBadRequest, rpcInvalidParams},
	} {
		w := h.mcpPost(secret, tc.body.(map[string]any), tc.headers)
		if w.Code != tc.status || rpcErrorCode(t, w) != tc.code || strings.Contains(w.Body.String(), longID) {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	body, headers = mcpRequest(10, "tools/list", nil)
	headers["Origin"] = "https://evil.example"
	if w := h.mcpPost(secret, body, headers); w.Code != http.StatusForbidden {
		t.Fatalf("Origin: %d %s", w.Code, w.Body.String())
	}
	get := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	get.Host = testSetupHost
	gw := httptest.NewRecorder()
	h.mux.ServeHTTP(gw, get)
	if gw.Code != http.StatusMethodNotAllowed || gw.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET: %d", gw.Code)
	}
}

func TestMCPCallsAreRateLimitedPerToken(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	var codes []int
	for i := range mcpCallBurst + 1 {
		codes = append(codes, h.mcpCall(secret, i+1, "ping", nil).Code)
	}
	if slices.Contains(codes[:mcpCallBurst], http.StatusTooManyRequests) ||
		codes[mcpCallBurst] != http.StatusTooManyRequests {
		t.Fatalf("codes: %v", codes)
	}
	if got := h.lastMCPOutcome(); got != "rate_limited" {
		t.Fatalf("refused call recorded as %q", got)
	}
	now = now.Add(time.Duration(float64(time.Second) / mcpCallRate))
	if w := h.mcpCall(secret, 99, "ping", nil); w.Code != http.StatusOK {
		t.Fatalf("after refill: %d", w.Code)
	}

	// Every in-flight slot taken: refused at once, and on record.
	for range mcpMaxInFlight {
		h.srv.mcpInFlight <- struct{}{}
	}
	now = now.Add(time.Minute)
	if w := h.mcpCall(secret, 100, "ping", nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("all slots taken: %d %s", w.Code, w.Body.String())
	}
	if got := h.lastMCPOutcome(); got != "busy" {
		t.Fatalf("busy call recorded as %q", got)
	}
	for range mcpMaxInFlight {
		<-h.srv.mcpInFlight
	}
}

// lastMCPOutcome is the outcome recorded for the newest call on /mcp.
func (h *harness) lastMCPOutcome() string {
	h.t.Helper()
	var outcome string
	if err := h.db.SQL().QueryRow(`SELECT COALESCE(json_extract(detail_json,'$.outcome'),'')
FROM events WHERE event=? ORDER BY id DESC LIMIT 1`, store.MCPCallEvent).Scan(&outcome); err != nil {
		h.t.Fatal(err)
	}
	return outcome
}

// startHeldMCPCall sends a tools/call whose body is held back until the
// returned send is called, and waits until the call is on record (so it has
// passed every check made before the body is read).
func (h *harness) startHeldMCPCall(secret string, override map[string]string) (send func(), done <-chan *httptest.ResponseRecorder) {
	h.t.Helper()
	body, headers := mcpRequest(7, "tools/call", map[string]any{"name": "list_network_devices"})
	blob, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	reader, writer := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/mcp", reader)
	req.Host = testSetupHost
	req.RemoteAddr = "192.0.2.30:4000"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for k, v := range override {
		req.Header.Set(k, v)
	}
	recorded := h.auditCount(store.MCPCallEvent)
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, req)
		out <- w
	}()
	for deadline := time.Now().Add(5 * time.Second); h.auditCount(store.MCPCallEvent) == recorded; {
		if time.Now().After(deadline) {
			h.t.Fatal("the held call never reached its record")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return func() {
		_, _ = writer.Write(blob)
		_ = writer.Close()
	}, out
}

// A call admitted while access was on, whose body arrives after the owner
// turned access off, gets the off answer and no data; so does one whose token
// expired while its body was on the way.
func TestMCPCallAdmittedBeforeAChangeIsNotAnswered(t *testing.T) {
	h := newHarness(t)
	h.setup()
	mcpSeedNetwork(t, h)
	// The held call reads the clock on its own goroutine.
	start := time.Now()
	var ahead atomic.Int64
	h.srv.Now = func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	h.srv.Alerts.Now = h.srv.Now
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true, "expires_in_days": 1})

	send, done := h.startHeldMCPCall(secret, nil)
	h.setMCPAccess(false)
	send()
	w := <-done
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "devices") {
		t.Fatalf("answered after access was turned off: %d %s", w.Code, w.Body.String())
	}
	if got := h.lastMCPOutcome(); got != "access_off" {
		t.Fatalf("recorded as %q", got)
	}

	h.setMCPAccess(true)
	send, done = h.startHeldMCPCall(secret, nil)
	ahead.Store(int64(48 * time.Hour))
	send()
	w = <-done
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "devices") {
		t.Fatalf("answered after the token expired: %d %s", w.Code, w.Body.String())
	}
	if got := h.lastMCPOutcome(); got != "token_expired" {
		t.Fatalf("recorded as %q", got)
	}

	// The clock passes the token's expiry while a tool builds its result.
	ahead.Store(0)
	h.srv.mcpToolRan = func() { ahead.Store(int64(48 * time.Hour)) }
	w = h.mcpCall(secret, 8, "tools/call", map[string]any{"name": "list_network_devices"})
	h.srv.mcpToolRan = nil
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "devices") {
		t.Fatalf("answered after the token expired during the tool: %d %s", w.Code, w.Body.String())
	}
	if got := h.lastMCPOutcome(); got != "token_expired" {
		t.Fatalf("recorded as %q", got)
	}

	// A refusal is an MCP answer too: one admitted while access was on and
	// decided after it was turned off gets the off answer, recorded as sent.
	ahead.Store(0)
	send, done = h.startHeldMCPCall(secret, map[string]string{"Content-Type": "text/plain"})
	h.setMCPAccess(false)
	send()
	w = <-done
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "jsonrpc") {
		t.Fatalf("refusal answered after access was turned off: %d %s", w.Code, w.Body.String())
	}
	var outcome string
	var status, sent int
	if err := h.db.SQL().QueryRow(`SELECT json_extract(detail_json,'$.outcome'), json_extract(detail_json,'$.status'),
json_extract(detail_json,'$.response_bytes') FROM events WHERE event=? ORDER BY id DESC LIMIT 1`,
		store.MCPCallEvent).Scan(&outcome, &status, &sent); err != nil {
		t.Fatal(err)
	}
	if outcome != "access_off" || status != w.Code || sent != w.Body.Len() {
		t.Fatalf("recorded %s %d %d bytes, sent %d %d bytes", outcome, status, sent, w.Code, w.Body.Len())
	}
}

// A call that cannot be recorded is not answered.
func TestMCPCallThatCannotBeRecordedIsRefused(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	if w := h.mcpCall(secret, 1, "ping", nil); w.Code != http.StatusOK {
		t.Fatalf("ping: %d", w.Code)
	}
	if _, err := h.db.SQL().Exec(`CREATE TRIGGER refuse_calls BEFORE INSERT ON events
WHEN NEW.event='` + store.MCPCallEvent + `' BEGIN SELECT RAISE(ABORT, 'no room'); END`); err != nil {
		t.Fatal(err)
	}
	w := h.mcpCall(secret, 2, "tools/call", map[string]any{"name": "get_network_summary"})
	if w.Code != http.StatusServiceUnavailable || rpcErrorCode(t, w) != mcpErrAuditUnavailable ||
		strings.Contains(w.Body.String(), "devices") {
		t.Fatalf("unrecorded call: %d %s", w.Code, w.Body.String())
	}
	// An insert a trigger silently ignores is no record either.
	if _, err := h.db.SQL().Exec(`DROP TRIGGER refuse_calls; CREATE TRIGGER ignore_calls BEFORE INSERT ON events
WHEN NEW.event='` + store.MCPCallEvent + `' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	w = h.mcpCall(secret, 3, "tools/call", map[string]any{"name": "get_network_summary"})
	if w.Code != http.StatusServiceUnavailable || rpcErrorCode(t, w) != mcpErrAuditUnavailable ||
		strings.Contains(w.Body.String(), "devices") {
		t.Fatalf("call with an ignored record: %d %s", w.Code, w.Body.String())
	}
}

// A token whose first use cannot be recorded is refused, and that call is
// already on record with the refusal.
func TestMCPCallRefusedAtFirstUseIsRecorded(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	if _, err := h.db.SQL().Exec(`CREATE TRIGGER refuse_first_use BEFORE INSERT ON events
WHEN NEW.event='auth.api_token_first_used' BEGIN SELECT RAISE(ABORT, 'no room'); END`); err != nil {
		t.Fatal(err)
	}
	w := h.mcpCall(secret, 1, "tools/call", map[string]any{"name": "get_network_summary"})
	assertMCPTokenError(t, w, http.StatusServiceUnavailable, rpcInternalError)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "devices") {
		t.Fatalf("first use unrecorded: %d %s", w.Code, w.Body.String())
	}
	if n := h.auditCount(store.MCPCallEvent); n != 1 {
		t.Fatalf("call records = %d, want 1", n)
	}
	if got := h.lastMCPOutcome(); got != "first_use_unrecorded" {
		t.Fatalf("recorded as %q", got)
	}
}

// assertMCPTokenError checks a refusal made by the token layer on /mcp: the
// expected status, a JSON-RPC 2.0 error with an explicit null id and the
// expected code, and no REST-shaped fields.
func assertMCPTokenError(t *testing.T, w *httptest.ResponseRecorder, status, code int) {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body.String())
	}
	if w.Code != status || string(body["jsonrpc"]) != `"2.0"` || string(body["id"]) != "null" ||
		body["result"] != nil || body["code"] != nil || rpcErrorCode(t, w) != code {
		t.Fatalf("token refusal is not the expected JSON-RPC error (status %d, code %d): %d %s",
			status, code, w.Code, w.Body.String())
	}
}

// A refusal from the token layer on /mcp is a JSON-RPC error, so a strict
// assistant client can show "unknown, revoked or expired" instead of a
// parse failure. The REST API keeps its {"code","error"} body.
func TestMCPTokenRefusalsAreJSONRPCAndRESTKeepsItsShape(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})

	w := h.mcpCall("oft_wrong", 1, "ping", nil)
	assertMCPTokenError(t, w, http.StatusUnauthorized, mcpErrForbidden)
	if w.Header().Get("WWW-Authenticate") != `Bearer error="invalid_token"` {
		t.Fatalf("missing bearer challenge: %v", w.Header())
	}
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", "oft_wrong", nil),
		http.StatusUnauthorized, "invalid_token")

	// Plain HTTP from a non-loopback address.
	body, headers := mcpRequest(1, "ping", nil)
	blob, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(blob))
	req.Host = testSetupHost
	req.RemoteAddr = "192.0.2.31:4000"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+secret)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	plain := httptest.NewRecorder()
	h.mux.ServeHTTP(plain, req)
	assertMCPTokenError(t, plain, http.StatusUpgradeRequired, mcpErrForbidden)

	// The bound on unrecognised-token lookups answers 429.
	guess := apiTokenPrefix + strings.Repeat("A", apiTokenSecretLength-len(apiTokenPrefix))
	for range apiTokenLookupSlots {
		h.srv.tokenLookups <- struct{}{}
	}
	assertMCPTokenError(t, h.mcpCall(guess, 1, "ping", nil), http.StatusTooManyRequests, mcpErrRateLimited)
}

// Turning access on needs the password the owner confirmed to still be the
// account's when the change commits.
func TestMCPAccessOnRefusedAfterThePasswordChanged(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if _, err := h.db.SQL().Exec(`UPDATE admins SET pass_hash='reset elsewhere'`); err != nil {
		t.Fatal(err)
	}
	w := h.do(http.MethodPut, "/api/v1/mcp", map[string]any{"enabled": true})
	if w.Code != http.StatusPreconditionRequired {
		t.Fatalf("enabled on a stale confirmation: %d %s", w.Code, w.Body.String())
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/mcp", nil)); v["enabled"] != false {
		t.Fatalf("setting: %v", v)
	}
	if n := h.auditCount(store.MCPEnabledEvent); n != 0 {
		t.Fatalf("mcp.enabled records = %d", n)
	}
}

// While the server shuts down, /mcp with access off still answers as an
// address the controller does not serve.
func TestMCPOffDuringShutdownStaysUnserved(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	h.srv.MCPOff = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "the web app")
	})
	h.srv.CloseAdmission()
	w := h.mcpCall(secret, 1, "ping", nil)
	if w.Code != http.StatusOK || w.Body.String() != "the web app" || w.Header().Get("X-OonfeeWRT-Instance") != "" {
		t.Fatalf("off during shutdown: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
}

// An incident's device number is historical: a name is given only while the
// number still names the adopted device its rule was saved for, and a rule's
// subject follows its target (a router's memory rule is about that router).
func TestMCPIncidentNamesOnlyTheDeviceItsRuleWasFor(t *testing.T) {
	h := newHarness(t)
	h.setup()
	mcpSeedNetwork(t, h)
	h.setMCPAccess(true)
	_, secret := h.createToken(map[string]any{"name": "assistant", "assistant": true})
	recent := h.srv.Now().Unix()
	cellar := h.seedDevice("cellar-router", true, &recent)
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{"name": "Cellar memory",
		"condition": alerts.MemoryUse, "device_id": cellar.ID, "threshold": 90, "hold_seconds": 120,
		"cooldown_seconds": 3600, "urgency": "warning", "enabled": true}); res.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", res.Code, res.Body.String())
	}
	// WAN latency is about the internet connection, whatever router carries
	// the measurement: no device number, so no name either.
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{"name": "WAN slow",
		"condition": "wan_latency", "device_id": cellar.ID, "threshold": 200, "hold_seconds": 120,
		"cooldown_seconds": 3600, "urgency": "warning", "enabled": true}); res.Code != http.StatusCreated {
		t.Fatalf("WAN rule: %d %s", res.Code, res.Body.String())
	}
	list := func(id int) (rules []mcpRule, incidents []mcpIncident) {
		t.Helper()
		w := h.mcpCall(secret, id, "tools/call", map[string]any{"name": "list_alerts"})
		var resp struct {
			Result struct {
				StructuredContent struct {
					Rules     []mcpRule     `json:"rules"`
					Incidents []mcpIncident `json:"incidents"`
				} `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Result.StructuredContent.Incidents) == 0 {
			t.Fatalf("list_alerts: %d %s", w.Code, w.Body.String())
		}
		return resp.Result.StructuredContent.Rules, resp.Result.StructuredContent.Incidents
	}
	var shed int64
	if err := h.db.SQL().QueryRow(`SELECT id FROM devices WHERE mac='aa:bb:cc:5e:ed:01'`).Scan(&shed); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.SQL().Exec(`UPDATE devices SET name='Shed AP' WHERE id=?`, shed); err != nil {
		t.Fatal(err)
	}
	rules, incidents := list(1)
	for _, rule := range rules {
		if rule.Name == "Cellar memory" && (rule.Subject != "device" || rule.DeviceID == nil || *rule.DeviceID != cellar.ID) {
			t.Fatalf("memory rule subject %q device %v", rule.Subject, rule.DeviceID)
		}
		if rule.Name == "WAN slow" && (rule.Subject != "internet" || rule.DeviceID != nil) {
			t.Fatalf("WAN rule subject %q device %v", rule.Subject, rule.DeviceID)
		}
	}
	if incidents[0].DeviceName != "Shed AP" {
		t.Fatalf("the rule's own device: %q", incidents[0].DeviceName)
	}
	// The same number now names another device.
	if _, err := h.db.SQL().Exec(`UPDATE devices SET mac='aa:bb:cc:5e:ed:99', name='Guest Room AP' WHERE id=?`, shed); err != nil {
		t.Fatal(err)
	}
	if _, incidents = list(2); incidents[0].DeviceName != fmt.Sprintf("device %d", shed) {
		t.Fatalf("a reused number lent its name: %q", incidents[0].DeviceName)
	}
}
