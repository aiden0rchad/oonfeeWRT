package api

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// Creating a channel sends nothing and returns no secret; only the explicit
// test action reaches it, and a refused test still answers 200 with the
// channel's own reason.
func TestAlertChannelSaveSendsNothingAndTestReportsTheOutcome(t *testing.T) {
	h := newHarness(t)
	h.setup()
	var sent []alerts.ChannelTarget
	failure := error(nil)
	h.srv.Alerts.SendChannel = func(_ context.Context, target alerts.ChannelTarget, n alerts.Notification) error {
		if n.Event != "test" {
			t.Errorf("unexpected %q notice", n.Event)
		}
		sent = append(sent, target)
		return failure
	}
	const token = "123456789:AAHsentinelTokenNeverReturned_012345"
	w := h.do(http.MethodPost, "/api/v1/alerts/channels", map[string]any{"kind": "telegram", "name": "Team chat", "enabled": true,
		"token": token, "chat_id": "-1001234567890"})
	if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "sentinel") || strings.Contains(w.Body.String(), "-1001234567890") {
		t.Fatalf("create %d: %s", w.Code, w.Body)
	}
	channel := responseMap(t, w)
	if channel["host"] != alerts.TelegramHost || len(sent) != 0 {
		t.Fatalf("created %v, sends %d", channel, len(sent))
	}
	w = h.do(http.MethodGet, "/api/v1/alerts", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "sentinel") || !strings.Contains(w.Body.String(), `"private_ntfy":{"allowed":false`) {
		t.Fatalf("list %d: %s", w.Code, w.Body)
	}
	w = h.do(http.MethodPost, "/api/v1/alerts/channels/1/test", map[string]any{})
	if w.Code != http.StatusOK || responseMap(t, w)["sent"] != true || len(sent) != 1 || sent[0].Token != token {
		t.Fatalf("test %d: %s", w.Code, w.Body)
	}
	failure = alerts.DeliveryError("Telegram rejected the bot token (HTTP 401).")
	w = h.do(http.MethodPost, "/api/v1/alerts/channels/1/test", map[string]any{})
	if body := responseMap(t, w); w.Code != http.StatusOK || body["sent"] != false || body["error"] != string(failure.(alerts.DeliveryError)) {
		t.Fatalf("failed test %d: %s", w.Code, w.Body)
	}
	w = h.do(http.MethodPost, "/api/v1/alerts/channels", map[string]any{"kind": "ntfy", "name": "NAS", "enabled": true,
		"server_url": "https://192.168.1.10", "topic": "alerts"})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "private ntfy servers are off") {
		t.Fatalf("private ntfy with the setting off %d: %s", w.Code, w.Body)
	}
}

// The private-ntfy setting is the owner's, needs a recent password
// confirmation, and leaves one audit event per change, none for a request
// that changes nothing.
func TestPrivateNtfySettingIsOwnerOnlyStepUpAndAudited(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	h.setup()
	audits := func(event string) int {
		var n int
		if err := h.db.SQL().QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM events WHERE category='audit' AND event=?`, event).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if w := h.do(http.MethodPut, "/api/v1/alerts/private-ntfy", map[string]any{}); w.Code != http.StatusBadRequest {
		t.Fatalf("missing allowed: %d", w.Code)
	}
	w := h.do(http.MethodPut, "/api/v1/alerts/private-ntfy", map[string]any{"allowed": true})
	if body := responseMap(t, w); w.Code != http.StatusOK || body["allowed"] != true || body["changed"] != true {
		t.Fatalf("enable %d: %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPut, "/api/v1/alerts/private-ntfy", map[string]any{"allowed": true}); w.Code != http.StatusOK || responseMap(t, w)["changed"] != false {
		t.Fatalf("repeat %d: %s", w.Code, w.Body)
	}
	if audits("alert_private_ntfy.enable") != 1 {
		t.Fatalf("enable audits = %d, want 1", audits("alert_private_ntfy.enable"))
	}
	if w := h.do(http.MethodPost, "/api/v1/alerts/channels", map[string]any{"kind": "ntfy", "name": "NAS", "enabled": true,
		"server_url": "https://192.168.1.10", "topic": "alerts"}); w.Code != http.StatusCreated {
		t.Fatalf("private ntfy with the setting on %d: %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPost, "/api/v1/alerts/delivery", map[string]any{"enabled": true, "url": "https://192.168.1.10/hook"}); w.Code == http.StatusOK {
		t.Fatal("the private-ntfy setting opened the webhook")
	}
	now = now.Add(reauthValidity + time.Second)
	if w := h.do(http.MethodPut, "/api/v1/alerts/private-ntfy", map[string]any{"allowed": false}); w.Code != http.StatusPreconditionRequired {
		t.Fatalf("stale step-up %d: %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPost, "/api/v1/session/reauth", map[string]string{"password": testPassword}); w.Code != http.StatusOK {
		t.Fatalf("reauth %d", w.Code)
	}
	if w := h.do(http.MethodPut, "/api/v1/alerts/private-ntfy", map[string]any{"allowed": false}); w.Code != http.StatusOK {
		t.Fatalf("disable %d: %s", w.Code, w.Body)
	}
	if audits("alert_private_ntfy.disable") != 1 {
		t.Fatalf("disable audits = %d", audits("alert_private_ntfy.disable"))
	}
	seedAccount(t, h, "viewer", store.RoleViewer)
	loginAs(t, h, "viewer")
	if w := h.do(http.MethodPut, "/api/v1/alerts/private-ntfy", map[string]any{"allowed": true}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer %d", w.Code)
	}
}

// subscribePushOverAPI does what the Delivery tab does for a browser: fetch
// the controller's push key, then store a subscription made with it.
func subscribePushOverAPI(t *testing.T, h *harness, name, endpoint string) map[string]any {
	t.Helper()
	w := h.do(http.MethodPost, "/api/v1/alerts/push/key", map[string]any{})
	key, _ := responseMap(t, w)["public_key"].(string)
	if w.Code != http.StatusOK || key == "" {
		t.Fatalf("push key %d: %s", w.Code, w.Body)
	}
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	w = h.do(http.MethodPost, "/api/v1/alerts/push/subscriptions", map[string]any{"name": name, "public_key": key, "endpoint": endpoint,
		"keys": map[string]string{"p256dh": base64.RawURLEncoding.EncodeToString(ua.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(auth)}})
	if w.Code != http.StatusCreated {
		t.Fatalf("subscribe %d: %s", w.Code, w.Body)
	}
	return responseMap(t, w)
}

// A browser's subscription is stored without ever being shown back: the
// list names its push service and an endpoint digest, never the endpoint.
// Removing its card deletes the stored subscription.
func TestPushSubscriptionIsNeverShownAndUnsubscribeDeletesIt(t *testing.T) {
	h := newHarness(t)
	h.setup()
	const endpoint = "https://push.example.net/push/sentinel-endpoint-token"
	channel := subscribePushOverAPI(t, h, "Laptop", endpoint)
	if channel["kind"] != alerts.ChannelPush || channel["host"] != "push.example.net" || channel["endpoint_id"] == "" {
		t.Fatalf("subscribed: %v", channel)
	}
	w := h.do(http.MethodGet, "/api/v1/alerts", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "sentinel") || !strings.Contains(w.Body.String(), `"push":{"removed":[]}`) {
		t.Fatalf("list %d: %s", w.Code, w.Body)
	}
	id := int64(channel["id"].(float64))
	if w := h.do(http.MethodDelete, fmt.Sprintf("/api/v1/alerts/channels/%d", id), nil); w.Code != http.StatusOK {
		t.Fatalf("unsubscribe %d: %s", w.Code, w.Body)
	}
	state, err := h.db.LoadAlertState(context.Background())
	if err != nil || len(state.Channels) != 0 {
		t.Fatalf("stored after unsubscribe: %+v %v", state.Channels, err)
	}
}

// The push key is refused with 409 and its reason, and nothing is stored,
// when it would leave too little room for the outboxes' sends.
func TestPushKeyOnANearlyFullStateIsAConflict(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	build := func(n, k int) alerts.PersistentState {
		s := alerts.PersistentState{NextRuleID: 1, NextIncidentID: alerts.MaxIncidents}
		for id := int64(1); id <= alerts.MaxIncidents; id++ {
			length := n
			if id <= int64(k) {
				length++
			}
			resolved := id
			s.Incidents = append(s.Incidents, alerts.Incident{ID: id, RuleID: 1, RuleName: "Gateway", DeviceID: 1, DeviceName: strings.Repeat("<", length),
				Condition: "device_offline", Category: alerts.CategoryDevice, Urgency: alerts.UrgencyCritical, State: "resolved",
				StartedAt: id, ResolvedAt: &resolved, DeliveryState: "sent"})
		}
		return s
	}
	size := func(s alerts.PersistentState) int {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	// Within the save limit, but under 512 bytes short of the claim room.
	target := alerts.MaxSavedStateBytes - alerts.ClaimReserve - 100
	n := (target - size(build(0, 0))) / (6 * alerts.MaxIncidents)
	state := build(n, (target-size(build(n, 0)))/6)
	if got := size(state); got > target || got < target-6 {
		t.Fatalf("fixture is %d bytes, want %d", got, target)
	}
	if err := h.db.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	w := h.do(http.MethodPost, "/api/v1/alerts/push/key", map[string]any{})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "alert storage is nearly full") {
		t.Fatalf("push key on a nearly full state %d: %s", w.Code, w.Body)
	}
	stored, err := h.db.LoadAlertState(ctx)
	if err != nil || stored.VAPIDPublicKey != "" || len(stored.VAPIDCiphertext) != 0 {
		t.Fatalf("push key stored after a refusal: %q %v", stored.VAPIDPublicKey, err)
	}
}
