package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
)

// A paused device is its own state: not offline although its last poll is an
// hour old, not counted as offline on the dashboard, and never evidence for or
// against an offline incident. Resuming hands the device back to the observed
// truth rather than to a remembered "online".
func TestPausedDeviceIsNeitherOfflineNorAlarmEvidence(t *testing.T) {
	h := newHarness(t)
	h.setup()
	// One log for both hooks: a pause must take the device out (Park, no
	// store read) before Retrack re-reads the row.
	var calls []string
	h.srv.Retrack = func(id int64) { calls = append(calls, fmt.Sprintf("retrack %d", id)) }
	h.srv.Park = func(id int64) { calls = append(calls, fmt.Sprintf("park %d", id)) }
	lastSeen := time.Now().Add(-time.Hour).Unix()
	dev := h.seedDevice("quiet-ap", true, &lastSeen)
	h.fleet.tier[dev.ID] = collector.Baseline
	path := fmt.Sprintf("/api/v1/devices/%d/paused", dev.ID)

	status := func() string {
		t.Helper()
		w := h.do(http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", dev.ID), nil)
		if w.Code != http.StatusOK {
			t.Fatalf("device: %d %s", w.Code, w.Body.String())
		}
		got, _ := h.json(w)["status"].(string)
		return got
	}
	if got := status(); got != "offline" {
		t.Fatalf("precondition status=%q, want offline", got)
	}

	if w := h.do(http.MethodPost, path, map[string]any{}); w.Code != http.StatusBadRequest {
		t.Fatalf("missing paused field: %d %s", w.Code, w.Body.String())
	}
	for range 2 {
		if w := h.do(http.MethodPost, path, map[string]bool{"paused": true}); w.Code != http.StatusOK {
			t.Fatalf("pause: %d %s", w.Code, w.Body.String())
		}
	}
	if got := status(); got != "paused" {
		t.Fatalf("paused status=%q", got)
	}
	park, retrack := fmt.Sprintf("park %d", dev.ID), fmt.Sprintf("retrack %d", dev.ID)
	if want := []string{park, retrack, park, retrack}; !slices.Equal(calls, want) {
		t.Fatalf("pause hooks = %v, want %v", calls, want)
	}

	w := h.do(http.MethodGet, "/api/v1/dashboard", nil)
	counts, _ := h.json(w)["devices"].(map[string]any)
	if counts["paused"] != float64(1) || counts["offline"] != float64(0) || counts["total"] != float64(1) {
		t.Fatalf("dashboard counts=%v", counts)
	}

	// The stub still reports a poller, so this proves the pause itself is
	// what withholds the evidence, not merely the missing poller.
	rules := []alerts.RuleRecord{{Rule: alerts.Rule{Config: alerts.Config{DeviceID: dev.ID, Condition: "device_offline"}, ID: 1}, TargetIdentity: dev.MAC}}
	evidence, err := h.srv.alertEvidence(context.Background(), rules, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if evidence[1].Known {
		t.Fatalf("a paused device produced offline evidence: %+v", evidence[1])
	}

	events, err := h.db.RecentEvents(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	paused := 0
	for _, e := range events {
		if e.Event == "device.paused" {
			paused++
		}
	}
	if paused != 1 {
		t.Fatalf("device.paused audit events=%d, want exactly 1 for two identical requests", paused)
	}

	calls = nil
	if w := h.do(http.MethodPost, path, map[string]bool{"paused": false}); w.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", w.Code, w.Body.String())
	}
	if want := []string{retrack}; !slices.Equal(calls, want) {
		t.Fatalf("resume hooks = %v, want %v", calls, want)
	}

	// Resumed, its poller registered after the last poll and not yet run: an
	// hour-old last-seen says nothing about now, so it is unknown, and an
	// offline rule gets no evidence it could hold toward a false incident.
	h.fleet.mu.Lock()
	h.fleet.overhead[dev.ID] = collector.Overhead{Since: time.Now().Unix()}
	h.fleet.mu.Unlock()
	if got := status(); got != "unknown" {
		t.Fatalf("resumed status before its first poll=%q, want unknown", got)
	}
	if evidence, err = h.srv.alertEvidence(context.Background(), rules, time.Now()); err != nil {
		t.Fatal(err)
	}
	if evidence[1].Known {
		t.Fatalf("a resumed device produced offline evidence before its first poll: %+v", evidence[1])
	}
	// The first attempt, failed here, hands it back to the observed truth.
	h.fleet.mu.Lock()
	h.fleet.overhead[dev.ID] = collector.Overhead{Since: time.Now().Unix(), Polls: 1, Failures: 1}
	h.fleet.mu.Unlock()
	if got := status(); got != "offline" {
		t.Fatalf("resumed status after a failed first poll=%q, want offline", got)
	}
}

func TestPauseRefusesADeviceThatIsNotAdopted(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("pending", false, nil)
	w := h.do(http.MethodPost, fmt.Sprintf("/api/v1/devices/%d/paused", dev.ID), map[string]bool{"paused": true})
	if w.Code != http.StatusConflict {
		t.Fatalf("pending pause: %d %s", w.Code, w.Body.String())
	}
}
