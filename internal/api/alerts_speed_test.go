package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

// These existing plan-comparison fixtures model transfers lasting two seconds.
func speedEvidenceMeasurement(down, up *float64) speedtest.Measurement {
	m := speedtest.Measurement{DownloadMbps: down, UploadMbps: up}
	if down != nil {
		m.BytesDownloaded = max(1, int64(*down*250_000))
	}
	if up != nil {
		m.BytesUploaded = max(1, int64(*up*250_000))
	}
	return m
}

func TestShortSpeedTransfersNeitherOpenNorResolveAlerts(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	installSpeedRunner(h, &controlledSpeedRunner{})
	now := time.Now()
	h.srv.Alerts.Now = func() time.Time { return now }
	if w := h.do(http.MethodPost, "/api/v1/site/internet-plan", map[string]int{"download_mbps": 100, "upload_mbps": 100}); w.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{
		"name": "Below plan", "condition": "speed_below_plan", "device_id": 0,
		"threshold": 80, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true}); w.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", w.Code, w.Body.String())
	}
	for i, tc := range []struct {
		down, up           float64
		downBytes, upBytes int64
		known              bool
		state              string
	}{
		{50, 50, 6_249_999, 6_250_000, false, ""},         // Download under one second.
		{50, 50, 6_250_000, 6_249_999, false, ""},         // Upload under one second.
		{50, 50, 6_250_000, 6_250_000, true, "firing"},    // Exactly one second.
		{90, 90, 10_000_000, 11_250_000, false, "firing"}, // Short recovery cannot resolve.
		{90, 90, 11_250_000, 11_249_999, false, "firing"},
		{90, 90, 11_250_000, 11_250_000, true, "resolved"},
	} {
		now = now.Add(time.Minute)
		job := speedtest.Job{ID: fmt.Sprintf("duration-%d", i), State: "queued", Phase: "queued", Provider: speedtest.ProviderCloudflareName,
			Method: "controller-http-single-stream-v1", Provenance: "controller-host", Endpoint: speedtest.CloudflareEndpoint, EstimatedBytes: 15 << 20, PlanID: "duration-plan",
			ActorAdminID: 1, ActorUsername: "admin", CreatedAt: now.Add(-30 * time.Second).UnixMilli()}
		if _, err := h.db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
		if err := h.db.FinishSpeedTest(ctx, job.ID, "completed", speedtest.Measurement{
			DownloadMbps: &tc.down, UploadMbps: &tc.up, BytesDownloaded: tc.downBytes, BytesUploaded: tc.upBytes,
		}, "", now.Add(-time.Second).UnixMilli(), speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
		e, _, err := h.srv.speedBelowPlanEvidence(ctx, now)
		if err != nil || e.Known != tc.known || !tc.known && !strings.Contains(e.Reason, "too short to compare with the plan") {
			t.Fatalf("case %d: %+v %v", i, e, err)
		}
		if err := h.srv.Alerts.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		list, err := h.srv.Alerts.List(ctx)
		if err != nil || tc.state == "" && len(list.Incidents) != 0 || tc.state != "" && (len(list.Incidents) != 1 || list.Incidents[0].State != tc.state) {
			t.Fatalf("case %d: %+v %v", i, list, err)
		}
	}
}
