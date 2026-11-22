package api

import (
	"context"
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
