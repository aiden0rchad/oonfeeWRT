package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

// The below-plan rule reads only the newest completed test. It fires on a
// fresh, completed test below its share of the plan that test ran under, and
// on nothing else: a failed, cancelled or running attempt is skipped, and a
// latest completed test older than a day, one whose plan has since changed,
// or one with no comparable rate leaves the rule unknown, which neither opens
// nor resolves an incident.
func TestSpeedBelowPlanAlertNeverFiresFromStaleOrFailedTests(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	runner := &controlledSpeedRunner{started: make(chan struct{}), release: make(chan struct{})}
	installSpeedRunner(h, runner)
	now := time.Unix(1_800_000_000, 0)
	h.srv.Alerts.Now = func() time.Time { return now }

	seq := 0
	begin := func(createdAt time.Time) string {
		t.Helper()
		seq++
		id := fmt.Sprintf("speed-%02d", seq)
		job := speedtest.Job{ID: id, State: "queued", Phase: "queued", Provider: speedtest.ProviderCloudflareName,
			Method: "controller-http-single-stream-v1", Provenance: "controller-host",
			Endpoint: speedtest.CloudflareEndpoint, EstimatedBytes: 3000, PlanID: runner.Descriptor().PlanID(),
			ActorAdminID: 1, ActorUsername: "admin", CreatedAt: createdAt.UnixMilli()}
		if _, err := h.db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
		return id
	}
	end := func(id, state string, down, up *float64, finishedAt time.Time) {
		t.Helper()
		detail := ""
		if state == "failed" {
			detail = "provider unreachable"
		}
		if err := h.db.FinishSpeedTest(ctx, id, state, speedtest.Measurement{DownloadMbps: down, UploadMbps: up},
			detail, finishedAt.UnixMilli(), speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
	}
	finish := func(state string, down, up *float64, finishedAt time.Time) {
		t.Helper()
		end(begin(finishedAt.Add(-30*time.Second)), state, down, up, finishedAt)
	}
	setPlan := func(down, up float64) {
		t.Helper()
		if res := h.do(http.MethodPost, "/api/v1/site/internet-plan",
			map[string]any{"download_mbps": down, "upload_mbps": up}); res.Code != http.StatusOK {
			t.Fatalf("plan: %d %s", res.Code, res.Body.String())
		}
	}
	tick := func() (alerts.RuleView, []alerts.Incident) {
		t.Helper()
		if err := h.srv.Alerts.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		list, err := h.srv.Alerts.List(ctx)
		if err != nil || len(list.Rules) != 1 {
			t.Fatalf("list=%+v err=%v", list, err)
		}
		return list.Rules[0], list.Incidents
	}
	mbps := func(v float64) *float64 { return &v }

	created := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{
		"name": "Below plan", "condition": "speed_below_plan", "device_id": 0,
		"threshold": 80, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true})
	if created.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", created.Code, created.Body.String())
	}

	// No plan yet: a slow test is not compared with anything, and the rule
	// names setting a plan, not another test, as the next step.
	finish("completed", mbps(10), mbps(1), now.Add(-time.Minute))
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 0 || rule.Reason != speedNoPlanReason {
		t.Fatalf("no plan: %+v %+v", rule, incidents)
	}
	setPlan(500, 50)
	// The slow test ran under no plan; it is still not evidence.
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 0 {
		t.Fatalf("test before plan: %+v %+v", rule, incidents)
	}
	// Two days on, mid-second: below plan, but half a second past a day old.
	// Whole-second arithmetic would round it back inside the window.
	now = now.Add(48*time.Hour + 700*time.Millisecond)
	finish("completed", mbps(100), mbps(40), now.Add(-25*time.Hour+time.Second))
	finish("completed", mbps(100), mbps(40), now.Add(-24*time.Hour-500*time.Millisecond))
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 0 {
		t.Fatalf("stale test fired: %+v %+v", rule, incidents)
	}
	// A failed test is skipped, never taken as the newest result: it measured
	// a slow download before the upload failed, but the latest completed test
	// is still the stale one, so the rule keeps awaiting evidence.
	now = now.Add(time.Minute)
	finish("failed", mbps(100), nil, now.Add(-time.Minute))
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 0 {
		t.Fatalf("failed test fired: %+v %+v", rule, incidents)
	}
	// Fresh and completed, upload at 40 of 50 (80 %) and download at 300 of
	// 500 (60 %): the lower share decides.
	now = now.Add(time.Minute)
	finish("completed", mbps(300), mbps(40), now.Add(-time.Second))
	rule, incidents := tick()
	if rule.State != "firing" || len(incidents) != 1 || incidents[0].DeviceID != 0 ||
		incidents[0].DeviceName != "Measured from the controller host" || incidents[0].Value == nil || *incidents[0].Value != 60 {
		t.Fatalf("fresh below-plan test: %+v %+v", rule, incidents)
	}
	// A newer attempt under way is not a result: the last completed test still decides.
	now = now.Add(time.Minute)
	running := begin(now.Add(-10 * time.Second))
	if rule, incidents := tick(); rule.State != "firing" || incidents[0].State != "firing" || len(incidents) != 1 {
		t.Fatalf("running attempt changed the evidence: %+v %+v", rule, incidents)
	}
	// It fails after a fast download: neither resolves nor re-fires.
	now = now.Add(time.Minute)
	end(running, "failed", mbps(490), nil, now.Add(-time.Second))
	if rule, incidents := tick(); rule.State != "firing" || incidents[0].State != "firing" || len(incidents) != 1 {
		t.Fatalf("failed test resolved or re-fired: %+v %+v", rule, incidents)
	}
	// Cancelled by the operator after a fast download: the same. The store
	// records a cancellation as failed with the operator's reason.
	now = now.Add(time.Minute)
	if err := h.db.FinishSpeedTest(ctx, begin(now.Add(-20*time.Second)), "failed", speedtest.Measurement{DownloadMbps: mbps(495), UploadMbps: mbps(49)},
		"cancelled by operator", now.Add(-time.Second).UnixMilli(), speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	if rule, incidents := tick(); rule.State != "firing" || incidents[0].State != "firing" || len(incidents) != 1 {
		t.Fatalf("cancelled test resolved: %+v %+v", rule, incidents)
	}
	// A plan change makes the last result incomparable; still unresolved.
	now = now.Add(time.Minute)
	finish("completed", mbps(480), mbps(49), now.Add(-time.Second))
	setPlan(1000, 50)
	if rule, incidents := tick(); rule.State != "unknown" || incidents[0].State != "firing" {
		t.Fatalf("result under an old plan was used: %+v %+v", rule, incidents)
	}
	// Changed back to the plan it ran under: a new plan revision, still not evidence.
	setPlan(500, 50)
	if rule, incidents := tick(); rule.State != "unknown" || incidents[0].State != "firing" {
		t.Fatalf("result revived by a plan changed back: %+v %+v", rule, incidents)
	}
	setPlan(1000, 50)
	// A fresh test at or above the share under the plan in force resolves.
	now = now.Add(time.Minute)
	finish("completed", mbps(900), mbps(45), now.Add(-time.Second))
	if rule, incidents := tick(); rule.State != "clear" || incidents[0].State != "resolved" {
		t.Fatalf("recovery: %+v %+v", rule, incidents)
	}
	// A slow result stamped later in the current second is in the future: not evidence.
	now = now.Add(time.Minute)
	finish("completed", mbps(100), mbps(10), now.Add(200*time.Millisecond))
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 1 {
		t.Fatalf("future result: %+v %+v", rule, incidents)
	}
	// Ticks without a new test do not re-open it, and a day later it goes unknown.
	now = now.Add(24*time.Hour + time.Minute)
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 1 {
		t.Fatalf("aged result: %+v %+v", rule, incidents)
	}
	// A test whose finish the store lifted to its creation time because the
	// clock stepped back during it is aged from its measured finish, 25 hours
	// ago, not from the lifted one an hour ago: stale, so a slow result opens
	// nothing.
	steppedBack := begin(now.Add(-time.Hour))
	end(steppedBack, "completed", mbps(100), mbps(10), now.Add(-25*time.Hour))
	if rule, incidents := tick(); rule.State != "unknown" || len(incidents) != 1 {
		t.Fatalf("lifted finish used as evidence: %+v %+v", rule, incidents)
	}
}

// A speed test started through the API cannot commit between a below-plan
// evaluation reading the evidence and saving what it decided: the start
// waits for the save. The attempt under way is not a result, so the next
// evaluation still reads the last completed test and the incident stays open.
func TestSpeedTestStartWaitsForTheBelowPlanEvaluation(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	runner := &controlledSpeedRunner{started: make(chan struct{}), release: make(chan struct{})}
	installSpeedRunner(h, runner)
	now := time.Now()
	h.srv.Alerts.Now = func() time.Time { return now }
	if res := h.do(http.MethodPost, "/api/v1/site/internet-plan",
		map[string]any{"download_mbps": 500, "upload_mbps": 50}); res.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", res.Code, res.Body.String())
	}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{
		"name": "Below plan", "condition": "speed_below_plan", "device_id": 0,
		"threshold": 80, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true}); res.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", res.Code, res.Body.String())
	}
	slow := 100.0
	job := speedtest.Job{ID: "slow", State: "queued", Phase: "queued", Provider: speedtest.ProviderCloudflareName,
		Method: "controller-http-single-stream-v1", Provenance: "controller-host",
		Endpoint: speedtest.CloudflareEndpoint, EstimatedBytes: 3000, PlanID: runner.Descriptor().PlanID(),
		ActorAdminID: 1, ActorUsername: "admin", CreatedAt: now.Add(-time.Minute).UnixMilli()}
	if _, err := h.db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	if err := h.db.FinishSpeedTest(ctx, job.ID, "completed", speedtest.Measurement{DownloadMbps: &slow, UploadMbps: &slow},
		"", now.Add(-time.Second).UnixMilli(), speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	started := make(chan int, 1)
	source := h.srv.Alerts.Source
	h.srv.Alerts.Source = func(ctx context.Context, rules []alerts.RuleRecord, at time.Time) (map[int64]alerts.Evidence, error) {
		evidence, err := source(ctx, rules, at)
		if started == nil {
			return evidence, err
		}
		go func(started chan int) {
			started <- h.do(http.MethodPost, "/api/v1/speedtests", map[string]any{
				"acknowledge_data_use": true, "plan_id": runner.Descriptor().PlanID()}).Code
		}(started)
		started = nil
		time.Sleep(100 * time.Millisecond)
		if active, _ := h.db.ActiveSpeedTest(ctx); active != nil {
			t.Errorf("a new attempt committed during the evaluation: %+v", active)
		}
		return evidence, err
	}
	wait := started
	if err := h.srv.Alerts.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-wait; code != http.StatusAccepted {
		t.Fatalf("start: %d", code)
	}
	if err := h.srv.Alerts.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := h.srv.Alerts.List(ctx)
	if err != nil || len(list.Incidents) != 1 || list.Incidents[0].State != "firing" || list.Rules[0].State != "firing" {
		t.Fatalf("after the start: %+v %v", list, err)
	}
	close(runner.release)
}

// Controller mode makes no router call, and that holds for the below-plan
// alert and its delivery: with an adopted gateway present, a tick, the sends
// through an ntfy channel's and a push subscription's own outboxes (the push
// key unsealed for the claim included) and the evidence read a send
// re-checks before every attempt touch no Fleet state, cached or live. The
// same spy counts a device rule's read, so a silent spy cannot pass this.
func TestSpeedBelowPlanEvaluationNeverTouchesFleet(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	now := time.Now()
	h.srv.Alerts.Now = func() time.Time { return now }
	seen := now.Add(-10 * time.Second).Unix()
	gateway := h.seedDevice("gateway", true, &seen)
	gateway.Role, gateway.Functions = "gateway", []string{"gateway"}
	if err := h.db.UpsertDevice(ctx, gateway); err != nil {
		t.Fatal(err)
	}
	if res := h.do(http.MethodPost, "/api/v1/site/internet-plan",
		map[string]any{"download_mbps": 500, "upload_mbps": 50}); res.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", res.Code, res.Body.String())
	}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{
		"name": "Below plan", "condition": "speed_below_plan", "device_id": 0,
		"threshold": 80, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true}); res.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", res.Code, res.Body.String())
	}
	slow := 100.0
	job := speedtest.Job{ID: "slow", State: "queued", Phase: "queued", Provider: speedtest.ProviderCloudflareName,
		Method: "controller-http-single-stream-v1", Provenance: "controller-host",
		Endpoint: speedtest.CloudflareEndpoint, EstimatedBytes: 3000, PlanID: "sha256:test",
		ActorAdminID: 1, ActorUsername: "admin", CreatedAt: now.Add(-time.Minute).UnixMilli()}
	if _, err := h.db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	if err := h.db.FinishSpeedTest(ctx, job.ID, "completed", speedtest.Measurement{DownloadMbps: &slow, UploadMbps: &slow},
		"", now.Add(-time.Second).UnixMilli(), speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	if res := h.do(http.MethodPost, "/api/v1/alerts/channels", map[string]any{"kind": "ntfy", "name": "Phone", "enabled": true,
		"server_url": "https://ntfy.example.com", "topic": "alerts"}); res.Code != http.StatusCreated {
		t.Fatalf("channel: %d %s", res.Code, res.Body.String())
	}
	subscribePushOverAPI(t, h, "Laptop", "https://push.example.net/push/spy")
	var mu sync.Mutex
	var sent []string
	h.srv.Alerts.SendChannel = func(_ context.Context, target alerts.ChannelTarget, n alerts.Notification) error {
		mu.Lock()
		defer mu.Unlock()
		if target.Kind == alerts.ChannelPush && (target.VAPIDPrivate == "" || target.Endpoint == "") {
			t.Errorf("push target without its subscription or key")
		}
		sent = append(sent, target.Kind+":"+n.Event)
		return nil
	}
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	if err := h.srv.Alerts.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := h.srv.Alerts.List(ctx)
	if err != nil || len(list.Rules) != 1 || list.Rules[0].State != "firing" || len(list.Incidents) != 1 {
		t.Fatalf("below-plan rule did not fire: %+v err=%v", list, err)
	}
	slices.Sort(sent)
	if strings.Join(sent, ",") != "ntfy:firing,webpush:firing" {
		t.Fatalf("the channels' outboxes sent %v, want one firing notice each", sent)
	}
	rules := []alerts.RuleRecord{{Rule: list.Rules[0].Rule, TargetIdentity: alerts.ControllerHostIdentity}}
	if evidence, err := h.srv.Alerts.Source(ctx, rules, now); err != nil || !evidence[rules[0].ID].Known {
		t.Fatalf("send-time evidence=%+v err=%v", evidence, err)
	}
	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("below-plan evaluation made %d Fleet call(s)", n)
	}
	offline := alerts.RuleRecord{Rule: alerts.Rule{Config: alerts.Config{DeviceID: gateway.ID, Condition: "device_offline"}, ID: 99}, TargetIdentity: gateway.MAC}
	if _, err := h.srv.Alerts.Source(ctx, append(rules, offline), now); err != nil || spy.calls.Load() == 0 {
		t.Fatalf("the spy did not see a device rule's Fleet read: calls=%d err=%v", spy.calls.Load(), err)
	}
}

// The below-plan rule targets the controller host, never a device; the plan is
// an Admin write, validated, and audited with the change.
func TestSpeedBelowPlanRuleTargetAndPlanWrites(t *testing.T) {
	h := newHarness(t)
	h.setup()
	for _, body := range []map[string]any{
		{"name": "x", "condition": "speed_below_plan", "device_id": 1, "threshold": 80, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true},
		{"name": "x", "condition": "speed_below_plan", "device_id": 0, "threshold": 80, "hold_seconds": 60, "cooldown_seconds": 600, "urgency": "warning", "enabled": true},
		{"name": "x", "condition": "speed_below_plan", "device_id": 0, "threshold": 101, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true},
		{"name": "x", "condition": "speed_below_plan", "device_id": 0, "threshold": 0.5, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true},
		{"name": "x", "condition": "wan_loss", "device_id": 0, "threshold": 5, "hold_seconds": 60, "cooldown_seconds": 600, "urgency": "warning", "enabled": true},
	} {
		if res := h.do(http.MethodPost, "/api/v1/alerts/rules", body); res.Code != http.StatusBadRequest {
			t.Fatalf("%v: %d %s", body, res.Code, res.Body.String())
		}
	}
	for _, body := range []map[string]any{
		{"download_mbps": 0},
		{"upload_mbps": -5},
		{"download_mbps": 100001},
	} {
		if res := h.do(http.MethodPost, "/api/v1/site/internet-plan", body); res.Code != http.StatusBadRequest {
			t.Fatalf("%v: %d %s", body, res.Code, res.Body.String())
		}
	}
	res := h.do(http.MethodPost, "/api/v1/site/internet-plan", map[string]any{"download_mbps": 250.5, "upload_mbps": nil})
	if res.Code != http.StatusOK {
		t.Fatalf("save: %d %s", res.Code, res.Body.String())
	}
	if plan := h.json(res); plan["download_mbps"] != 250.5 || plan["upload_mbps"] != nil || plan["updated_by"] != "admin" {
		t.Fatalf("plan=%v", plan)
	}
	list := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))
	if plan := list["contracted_plan"].(map[string]any); plan["download_mbps"] != 250.5 {
		t.Fatalf("listed plan=%v", plan)
	}
	if n := h.auditCount("internet_plan.update"); n != 1 {
		t.Fatalf("audit events=%d", n)
	}
}

// The speed-test collection carries the below-plan alert's own decision, by
// the controller's clock, so the Dashboard never affirms a result the alert
// does not use: a finish later than the controller clock is not usable, the
// same test is once the clock passes it, and a failed attempt after it does
// not displace it.
func TestSpeedTestCollectionCarriesTheBelowPlanDecision(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	runner := &controlledSpeedRunner{started: make(chan struct{}), release: make(chan struct{})}
	installSpeedRunner(h, runner)
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	if res := h.do(http.MethodPost, "/api/v1/site/internet-plan",
		map[string]any{"download_mbps": 500, "upload_mbps": 50}); res.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", res.Code, res.Body.String())
	}
	run := func(id, state string, finishedAt time.Time) {
		t.Helper()
		job := speedtest.Job{ID: id, State: "queued", Phase: "queued", Provider: speedtest.ProviderCloudflareName,
			Method: "controller-http-single-stream-v1", Provenance: "controller-host",
			Endpoint: speedtest.CloudflareEndpoint, EstimatedBytes: 3000, PlanID: runner.Descriptor().PlanID(),
			ActorAdminID: 1, ActorUsername: "admin", CreatedAt: finishedAt.Add(-30 * time.Second).UnixMilli()}
		if _, err := h.db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
		down, up := 300.0, 40.0
		if err := h.db.FinishSpeedTest(ctx, id, state, speedtest.Measurement{DownloadMbps: &down, UploadMbps: &up},
			"", finishedAt.UnixMilli(), speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
	}
	decision := func() map[string]any {
		t.Helper()
		res := h.do(http.MethodGet, "/api/v1/speedtests", nil)
		if res.Code != http.StatusOK {
			t.Fatalf("list: %d %s", res.Code, res.Body.String())
		}
		return h.json(res)["below_plan_evidence"].(map[string]any)
	}

	run("completed-test", "completed", now.Add(time.Minute))
	if got := decision(); got["usable"] != false || got["job_id"] != "completed-test" ||
		!strings.Contains(got["reason"].(string), "no usable finish time") {
		t.Fatalf("future finish: %v", got)
	}
	now = now.Add(2 * time.Minute)
	run("failed-test", "failed", now.Add(-time.Second))
	if got := decision(); got["usable"] != true || got["job_id"] != "completed-test" || got["reason"] != "" {
		t.Fatalf("after the clock passed it, with a failed attempt after: %v", got)
	}
	// A finish before the epoch's first whole second has no observation time
	// the rule accepts, so the shared decision does not call it usable either.
	run("epoch-test", "completed", time.UnixMilli(500))
	if e, judged, err := h.srv.speedBelowPlanEvidence(ctx, time.UnixMilli(2000)); err != nil || e.Known || judged != "epoch-test" {
		t.Fatalf("epoch finish: known=%v judged=%q err=%v", e.Known, judged, err)
	}
}

// A LibreSpeed result measured the path to the owner's own server, so it is
// never below-plan evidence: after an internet test below the plan, neither
// a fast LAN result (which would resolve the incident) nor a slow one (which
// would open one by itself) changes the decision, which stays on the
// internet test.
func TestALibreSpeedResultIsNeverBelowPlanEvidence(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	runner := &controlledSpeedRunner{started: make(chan struct{}), release: make(chan struct{})}
	installSpeedRunner(h, runner)
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	if res := h.do(http.MethodPost, "/api/v1/site/internet-plan",
		map[string]any{"download_mbps": 500, "upload_mbps": 50}); res.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", res.Code, res.Body.String())
	}
	h.srv.Alerts.Now = func() time.Time { return now }
	if created := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{
		"name": "Below plan", "condition": "speed_below_plan", "device_id": 0,
		"threshold": 80, "hold_seconds": 0, "cooldown_seconds": 600, "urgency": "warning", "enabled": true}); created.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", created.Code, created.Body.String())
	}
	incidents := func() []alerts.Incident {
		t.Helper()
		if err := h.srv.Alerts.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		list, err := h.srv.Alerts.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return list.Incidents
	}
	run := func(id, provider, endpoint string, down, up float64, finishedAt time.Time) {
		t.Helper()
		job := speedtest.Job{ID: id, State: "queued", Phase: "queued", Provider: provider,
			Method: "controller-http-single-stream-v1", Provenance: "controller-host",
			Endpoint: endpoint, EstimatedBytes: 3000, PlanID: runner.Descriptor().PlanID(),
			ActorAdminID: 1, ActorUsername: "admin", CreatedAt: finishedAt.Add(-30 * time.Second).UnixMilli()}
		if _, err := h.db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
		if err := h.db.FinishSpeedTest(ctx, id, "completed", speedtest.Measurement{DownloadMbps: &down, UploadMbps: &up},
			"", finishedAt.UnixMilli(), speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
	}
	const lan = "http://10.0.0.5/speedtest/"
	// A slow LibreSpeed result alone, with no internet test, opens nothing.
	run("lan-alone", speedtest.ProviderLibreSpeedName, lan, 5, 1, now.Add(-5*time.Minute))
	if open := incidents(); len(open) != 0 {
		t.Fatalf("a LAN result opened an incident: %+v", open)
	}
	run("wan", speedtest.ProviderCloudflareName, speedtest.CloudflareEndpoint, 100, 40, now.Add(-3*time.Minute))
	if open := incidents(); len(open) != 1 || open[0].State != "firing" {
		t.Fatalf("the internet test below plan: %+v", open)
	}
	// A row named Cloudflare but recorded against a LAN endpoint (restored or
	// hand-edited) is no internet test either.
	for _, later := range []struct {
		id, provider string
		down, up     float64
	}{
		{"lan-fast", speedtest.ProviderLibreSpeedName, 940, 930},
		{"lan-slow", speedtest.ProviderLibreSpeedName, 5, 1},
		{"cloudflare-named-lan", speedtest.ProviderCloudflareName, 940, 930},
	} {
		run(later.id, later.provider, lan, later.down, later.up, now.Add(-time.Minute))
		e, judged, err := h.srv.speedBelowPlanEvidence(ctx, now)
		if err != nil || !e.Known || judged != "wan" || e.Value != 20 || e.Source != "wan" {
			t.Fatalf("after %s: known=%v value=%v judged=%q err=%v", later.id, e.Known, e.Value, judged, err)
		}
		// A fast one does not resolve the incident; a slow one does not open another.
		if open := incidents(); len(open) != 1 || open[0].State != "firing" {
			t.Fatalf("after %s: %+v", later.id, open)
		}
	}
}
