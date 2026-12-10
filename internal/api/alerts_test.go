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
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

func TestAlertRulesCRUDAndCSRF(t *testing.T) {
	h := newHarness(t)
	if response := h.do(http.MethodGet, "/api/v1/alerts", nil); response.Code != http.StatusUnauthorized {
		t.Fatal("anonymous alerts read was accepted")
	}
	h.setup()
	device := h.seedDevice("alerts-fixture", true, nil)
	config := alerts.Config{Name: "Offline fixture", Condition: "device_offline", DeviceID: device.ID, HoldSeconds: 60, CooldownSeconds: 600, Urgency: alerts.UrgencyCritical, Enabled: true}
	csrf := h.csrf
	h.csrf = ""
	if response := h.do(http.MethodPost, "/api/v1/alerts/rules", config); response.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF accepted: %d", response.Code)
	}
	h.csrf = csrf
	response := h.do(http.MethodPost, "/api/v1/alerts/rules", config)
	if response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	var rule alerts.Rule
	if err := json.Unmarshal(response.Body.Bytes(), &rule); err != nil {
		t.Fatal(err)
	}
	if rule.Category != alerts.CategoryDevice || rule.Urgency != alerts.UrgencyCritical {
		t.Fatalf("created rule class: %+v", rule)
	}
	path := fmt.Sprintf("/api/v1/alerts/rules/%d", rule.ID)
	config.Enabled = false
	if response := h.do(http.MethodPut, path, config); response.Code != http.StatusOK {
		t.Fatalf("update: %d %s", response.Code, response.Body.String())
	}
	response = h.do(http.MethodGet, "/api/v1/alerts", nil)
	var list alerts.Collection
	if json.Unmarshal(response.Body.Bytes(), &list) != nil || len(list.Rules) != 1 || list.Rules[0].State != "disabled" {
		t.Fatalf("list: %s", response.Body.String())
	}
	if list.Incidents == nil || list.EvaluatedAt != nil {
		t.Fatal("fresh collection invented incident history/evaluation")
	}
	if response := h.do(http.MethodDelete, path, nil); response.Code != http.StatusOK {
		t.Fatalf("delete: %d", response.Code)
	}
	if response := h.do(http.MethodDelete, path, nil); response.Code != http.StatusNotFound {
		t.Fatalf("repeat delete: %d", response.Code)
	}
	config.HoldSeconds = -1
	if response := h.do(http.MethodPost, "/api/v1/alerts/rules", config); response.Code != http.StatusBadRequest {
		t.Fatal("invalid hold accepted")
	}
}

// A rule whose device has since gone can no longer be re-checked against an adopted device, but it can still be
// disabled or enabled, against the identity it was saved with; any other change is refused, retargeting included,
// and so is a save that would bind it to another device that now has its old ID.
func TestAlertRuleWhoseDeviceIsGoneCanOnlyChangeEnabled(t *testing.T) {
	h := newHarness(t)
	h.setup()
	device := h.seedDevice("alerts-gone", true, nil)
	other := h.seedDevice("alerts-other-device", true, nil)
	config := alerts.Config{Name: "Gone", Condition: "device_offline", DeviceID: device.ID, HoldSeconds: 60, CooldownSeconds: 600, Urgency: alerts.UrgencyCritical, Enabled: true}
	response := h.do(http.MethodPost, "/api/v1/alerts/rules", config)
	var rule alerts.RuleView
	if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &rule) != nil {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	if _, err := h.db.SQL().Exec(`DELETE FROM devices WHERE id=?`, device.ID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/alerts/rules/%d", rule.ID)
	edited := config
	edited.Urgency = alerts.UrgencyInfo
	if response := h.do(http.MethodPut, path, edited); response.Code != http.StatusConflict {
		t.Fatalf("edit of a rule whose device is gone: %d %s", response.Code, response.Body.String())
	}
	retarget := config
	retarget.DeviceID = other.ID
	if response := h.do(http.MethodPut, path, retarget); response.Code != http.StatusConflict {
		t.Fatalf("a rule whose device is gone was retargeted: %d %s", response.Code, response.Body.String())
	}
	config.Enabled = false
	response = h.do(http.MethodPut, path, config)
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &rule) != nil || rule.Enabled || rule.State != "disabled" {
		t.Fatalf("disable: %d %s", response.Code, response.Body.String())
	}
	// Another device now answers to the old ID: the rule stays bound to the device it was saved for.
	if _, err := h.db.SQL().Exec(`UPDATE devices SET id=? WHERE id=?`, device.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	config.Enabled = true
	if response := h.do(http.MethodPut, path, config); response.Code != http.StatusOK {
		t.Fatalf("enable after the ID was reused: %d %s", response.Code, response.Body.String())
	}
	if response := h.do(http.MethodPut, path, edited); response.Code != http.StatusConflict {
		t.Fatalf("edit after the ID was reused: %d %s", response.Code, response.Body.String())
	}
	if response := h.do(http.MethodPut, path+"/enabled", map[string]bool{"enabled": false}); response.Code != http.StatusOK {
		t.Fatalf("enabled-only endpoint: %d %s", response.Code, response.Body.String())
	}
	state, err := h.db.LoadAlertState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := state.Rules[0]; got.TargetIdentity != strings.ToLower(device.MAC) || got.Enabled || got.Urgency != alerts.UrgencyCritical {
		t.Fatalf("rule rebound or changed: %+v", got)
	}
	if _, err := h.db.SQL().Exec(`DELETE FROM devices WHERE id=?`, device.ID); err != nil {
		t.Fatal(err)
	}
	if response := h.do(http.MethodPost, "/api/v1/alerts/rules", config); response.Code != http.StatusNotFound {
		t.Fatalf("a new rule on a removed device: %d %s", response.Code, response.Body.String())
	}
}

func TestAlertReadAndConfigurationRoleBoundaries(t *testing.T) {
	h := newHarness(t)
	h.setup()
	owner, err := h.db.AdminByName(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []store.AccountRole{store.RoleViewer, store.RoleOperator, store.RoleAdmin, store.RoleOwner} {
		t.Run(string(role), func(t *testing.T) {
			token, session, err := h.srv.sessions.create(owner.ID, owner.Username, role, "192.0.2.10", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			h.cookies = []*http.Cookie{{Name: sessionCookie, Value: token}}
			h.csrf = session.csrf
			if response := h.do(http.MethodGet, "/api/v1/alerts", nil); response.Code != http.StatusOK {
				t.Fatalf("read: %d", response.Code)
			}
			for _, path := range []string{"/api/v1/alerts/rules", "/api/v1/alerts/delivery"} {
				response := h.do(http.MethodPost, path, map[string]any{})
				if role == store.RoleOwner && response.Code == http.StatusForbidden {
					t.Fatal("owner configuration denied")
				}
				if role != store.RoleOwner && response.Code != http.StatusForbidden {
					t.Fatalf("%s configuration accepted: %d", role, response.Code)
				}
			}
		})
	}
}

func TestAlertDestinationNeverReturnsOrPersistsPlaintextSecrets(t *testing.T) {
	h := newHarness(t)
	h.setup()
	url, token := "https://hooks.example.com/sensitive-path?key=sensitive-query", "sensitive-bearer"
	response := h.do(http.MethodPost, "/api/v1/alerts/delivery", alerts.DeliveryRequest{Enabled: true, URL: &url, BearerToken: &token})
	if response.Code != http.StatusOK {
		t.Fatalf("delivery save: %d %s", response.Code, response.Body.String())
	}
	var raw []byte
	if err := h.db.SQL().QueryRow(`SELECT state_json FROM controller_alert_state WHERE id=1`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sensitive-path", "sensitive-query", token} {
		if strings.Contains(string(raw), secret) || strings.Contains(response.Body.String(), secret) {
			t.Fatal("destination secret leaked")
		}
	}
	response = h.do(http.MethodGet, "/api/v1/alerts", nil)
	if strings.Contains(response.Body.String(), "ciphertext") || strings.Contains(response.Body.String(), "sensitive-") {
		t.Fatal("read endpoint exposed delivery secrets")
	}
	url = "https://hooks.example.com/%zz?sensitive-query"
	response = h.do(http.MethodPost, "/api/v1/alerts/delivery", alerts.DeliveryRequest{Enabled: true, URL: &url})
	if response.Code != http.StatusBadRequest || strings.Contains(response.Body.String(), "sensitive-query") {
		t.Fatalf("unsafe parse error: %d %s", response.Code, response.Body.String())
	}
}

func TestAlertOfflineEvidenceHonorsPollingAndDeviceIdentity(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	lastSeen := now.Add(-time.Hour).Unix()
	device := h.seedDevice("offline-fixture", true, &lastSeen)
	rules := []alerts.RuleRecord{{Rule: alerts.Rule{Config: alerts.Config{DeviceID: device.ID, Condition: "device_offline"}, ID: 1}, TargetIdentity: device.MAC}}
	evidence, err := h.srv.alertEvidence(context.Background(), rules, now)
	if err != nil {
		t.Fatal(err)
	}
	if evidence[1].Known {
		t.Fatal("untracked device inferred offline")
	}
	h.fleet.tier[device.ID] = collector.Baseline
	evidence, err = h.srv.alertEvidence(context.Background(), rules, now)
	if err != nil || !evidence[1].Known || evidence[1].Value != 1 {
		t.Fatalf("tracked offline: %+v %v", evidence, err)
	}
	h.fleet.quiesced[device.ID] = true
	evidence, _ = h.srv.alertEvidence(context.Background(), rules, now)
	if evidence[1].Known {
		t.Fatal("suspended polling inferred offline")
	}
	h.fleet.quiesced[device.ID] = false
	rules[0].TargetIdentity = "different-device"
	evidence, _ = h.srv.alertEvidence(context.Background(), rules, now)
	if evidence[1].Known {
		t.Fatal("reused device ID retargeted alert")
	}
}

func TestAlertMemoryEvidenceReadsOnlyAFreshCompleteBucket(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	now := time.Now()
	recent := now.Unix()
	device := h.seedDevice("memory-fixture", true, &recent)
	rules := []alerts.RuleRecord{{Rule: alerts.Rule{Config: alerts.Config{DeviceID: device.ID, Condition: alerts.MemoryUse}, ID: 1}, TargetIdentity: device.MAC}}
	read := func() alerts.Evidence {
		t.Helper()
		evidence, err := h.srv.alertEvidence(ctx, rules, now)
		if err != nil {
			t.Fatal(err)
		}
		return evidence[1]
	}
	write := func(rows ...store.RollupRow) {
		t.Helper()
		if err := h.db.WriteRollups(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	window := telemetry.DefaultWindow
	current := now.Truncate(window)
	mem := func(start time.Time, value float64, key string) store.RollupRow {
		return store.RollupRow{DeviceID: device.ID, Kind: string(telemetry.KindMemPct), Key: key, TS: start.Unix(), Avg: value, Min: value, Max: value, Cnt: 5}
	}
	if e := read(); e.Known || !strings.Contains(e.Reason, "memory") {
		t.Fatalf("no reading: %+v", e)
	}
	// A stale bucket, a bucket still in progress, an interface-keyed series
	// and an impossible share are none of them evidence.
	write(mem(current.Add(-4*window), 95, ""), mem(current, 96, ""), mem(current.Add(-window), 97, "wlan0"))
	if e := read(); e.Known {
		t.Fatalf("stale, in-progress or keyed bucket read as evidence: %+v", e)
	}
	// An invalid newest bucket is not answered by a valid older one that is
	// still fresh: the newest says nothing, so the rule is unknown.
	write(mem(current.Add(-2*window), 91, ""), mem(current.Add(-window), 140, ""))
	if e := read(); e.Known {
		t.Fatalf("invalid newest bucket fell back to an older one: %+v", e)
	}
	write(mem(current.Add(-window), 92, ""))
	if e := read(); !e.Known || e.Value != 92 {
		t.Fatalf("valid newest bucket: %+v", e)
	}
	empty := mem(current.Add(-window), 93, "")
	empty.Cnt = 0
	write(empty)
	if e := read(); e.Known {
		t.Fatalf("bucket without samples read as evidence: %+v", e)
	}
	write(mem(current.Add(-window), 93, ""))
	e := read()
	if !e.Known || e.Value != 93 || e.ObservedAt != current.Unix() || e.MaxGap != 300 || e.MaxAge != 600 {
		t.Fatalf("newest complete bucket: %+v", e)
	}
	rules[0].TargetIdentity = "different-device"
	if e := read(); e.Known {
		t.Fatal("reused device ID retargeted a memory rule")
	}
}

// A CPU rule reads only its own series: a device whose /proc/stat read is
// refused stores no sys_cpu_pct, so a fresh memory bucket must not answer
// for it and the rule stays unknown rather than reading 0 %.
func TestAlertCPUEvidenceReadsOnlyTheCPUSeries(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	now := time.Now()
	recent := now.Unix()
	device := h.seedDevice("cpu-fixture", true, &recent)
	rules := []alerts.RuleRecord{
		{Rule: alerts.Rule{Config: alerts.Config{DeviceID: device.ID, Condition: alerts.CPUUse}, ID: 1}, TargetIdentity: device.MAC},
		{Rule: alerts.Rule{Config: alerts.Config{DeviceID: device.ID, Condition: alerts.MemoryUse}, ID: 2}, TargetIdentity: device.MAC},
	}
	current := now.Truncate(telemetry.DefaultWindow)
	row := func(kind telemetry.Kind, value float64) store.RollupRow {
		return store.RollupRow{DeviceID: device.ID, Kind: string(kind), TS: current.Add(-telemetry.DefaultWindow).Unix(), Avg: value, Min: value, Max: value, Cnt: 5}
	}
	if err := h.db.WriteRollups(ctx, []store.RollupRow{row(telemetry.KindMemPct, 40)}); err != nil {
		t.Fatal(err)
	}
	evidence, err := h.srv.alertEvidence(ctx, rules, now)
	if err != nil {
		t.Fatal(err)
	}
	if e := evidence[1]; e.Known || !strings.Contains(e.Reason, "CPU") {
		t.Fatalf("CPU rule with only memory stored: %+v", e)
	}
	if e := evidence[2]; !e.Known || e.Value != 40 {
		t.Fatalf("memory rule beside it: %+v", e)
	}
	if err := h.db.WriteRollups(ctx, []store.RollupRow{row(telemetry.KindCPUPct, 87.5)}); err != nil {
		t.Fatal(err)
	}
	evidence, err = h.srv.alertEvidence(ctx, rules, now)
	if err != nil {
		t.Fatal(err)
	}
	if e := evidence[1]; !e.Known || e.Value != 87.5 || e.MaxGap != 300 || e.MaxAge != 600 {
		t.Fatalf("CPU rule with a fresh CPU bucket: %+v", e)
	}
	if e := evidence[2]; e.Value != 40 {
		t.Fatalf("memory rule read the CPU series: %+v", e)
	}
}

// A stored temperature bucket is evidence only while the device still gives a
// temperature: when the newest poll has none, or polling is paused, the rule
// is unknown, so a bucket completed after the sensor went away can neither
// open nor resolve an incident.
func TestAlertTemperatureEvidenceIgnoresABucketOnceTheReadingIsGone(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	now := time.Now()
	recent := now.Unix()
	device := h.seedDevice("temp-fixture", true, &recent)
	rules := []alerts.RuleRecord{{Rule: alerts.Rule{Config: alerts.Config{DeviceID: device.ID, Condition: alerts.TemperatureHigh}, ID: 1}, TargetIdentity: device.MAC}}
	current := now.Truncate(telemetry.DefaultWindow)
	if err := h.db.WriteRollups(ctx, []store.RollupRow{{DeviceID: device.ID, Kind: string(telemetry.KindTempC),
		TS: current.Add(-telemetry.DefaultWindow).Unix(), Avg: 86, Min: 85, Max: 87, Cnt: 5}}); err != nil {
		t.Fatal(err)
	}
	read := func() alerts.Evidence {
		t.Helper()
		evidence, err := h.srv.alertEvidence(ctx, rules, now)
		if err != nil {
			t.Fatal(err)
		}
		return evidence[1]
	}
	h.fleet.setVitals(device.ID, DeviceVitals{At: now, Temp: collector.TempReading{State: collector.TempMeasured, MilliC: 86000}})
	if e := read(); !e.Known || e.Value != 86 {
		t.Fatalf("measured device with a fresh bucket: %+v", e)
	}
	h.fleet.setVitals(device.ID, DeviceVitals{At: now, Temp: collector.TempReading{State: collector.TempUnavailable, Reason: "the sensor driver returned an error"}})
	if e := read(); e.Known || !strings.Contains(e.Reason, "newest poll has no temperature") {
		t.Fatalf("bucket after the reading went unavailable: %+v", e)
	}
	h.fleet.setVitals(device.ID, DeviceVitals{At: now, Temp: collector.TempReading{State: collector.TempWaiting, Reason: "the router's thermal zones were listed on this poll"}})
	if e := read(); e.Known || !strings.Contains(e.Reason, "newest poll has no temperature") {
		t.Fatalf("bucket while a relisted zone is still unread: %+v", e)
	}
	h.fleet.mu.Lock()
	delete(h.fleet.vitals, device.ID) // a restarted controller: no poll yet
	h.fleet.mu.Unlock()
	if e := read(); e.Known || !strings.Contains(e.Reason, "since the controller started") {
		t.Fatalf("bucket with no live poll since a restart: %+v", e)
	}
	h.fleet.setVitals(device.ID, DeviceVitals{At: now.Add(-11 * time.Minute), Temp: collector.TempReading{State: collector.TempMeasured, MilliC: 86000}})
	if e := read(); e.Known || !strings.Contains(e.Reason, "more than ten minutes old") {
		t.Fatalf("bucket with only an old measured poll: %+v", e)
	}
	h.fleet.setVitals(device.ID, DeviceVitals{At: now, Temp: collector.TempReading{State: collector.TempMeasured, MilliC: 86000}})
	paused := now.Unix()
	if _, err := h.db.SetDevicePaused(ctx, device.ID, &paused); err != nil {
		t.Fatal(err)
	}
	if e := read(); e.Known || !strings.Contains(e.Reason, "paused") {
		t.Fatalf("bucket while paused: %+v", e)
	}
}

func TestAlertHoldsFollowSlowFullPollCadence(t *testing.T) {
	for _, seconds := range []int{480, 600, 900} {
		for _, condition := range []string{alerts.MemoryUse, alerts.CPUUse, alerts.TemperatureHigh, alerts.PortDegraded} {
			t.Run(fmt.Sprintf("%s/%ds", condition, seconds), func(t *testing.T) {
				sc := newPortScene(t)
				h, dev := sc.h, sc.dev
				ctx := context.Background()
				h.fleet.overhead[dev.ID] = collector.Overhead{Interval: time.Duration(seconds) * time.Second}
				h.srv.Alerts.Now = func() time.Time { return sc.now }
				created := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{
					"name": "Sustained load", "condition": condition, "device_id": dev.ID,
					"threshold": 80, "hold_seconds": 900, "cooldown_seconds": 600, "urgency": "warning", "enabled": true})
				if created.Code != http.StatusCreated {
					t.Fatalf("create rule: %d %s", created.Code, created.Body.String())
				}
				// Give the slow port a measured 1 Gb/s expectation in its history.
				sc.reading(telemetry.KindPortSpeed, "lan1", sc.now.Add(-2*time.Hour).Truncate(portBucket).Unix(), 1000)
				if err := h.db.WriteRollups(ctx, sc.rows); err != nil {
					t.Fatal(err)
				}
				start := sc.now
				fired := false
				for elapsed := 0; elapsed <= 3600; elapsed += 60 {
					sc.now = start.Add(time.Duration(elapsed) * time.Second)
					if elapsed%seconds == 0 {
						kind := map[string]telemetry.Kind{alerts.MemoryUse: telemetry.KindMemPct, alerts.CPUUse: telemetry.KindCPUPct,
							alerts.TemperatureHigh: telemetry.KindTempC, alerts.PortDegraded: telemetry.KindPortCarrier}[condition]
						row := store.RollupRow{DeviceID: dev.ID, Kind: string(kind), TS: sc.now.Truncate(portBucket).Unix(), Avg: 95, Min: 95, Max: 95, Cnt: 1}
						rows := []store.RollupRow{row}
						if condition == alerts.PortDegraded {
							rows[0].Key, rows[0].Avg, rows[0].Min, rows[0].Max = "lan1", 1, 1, 1
							row.Kind, row.Key, row.Avg, row.Min, row.Max = string(telemetry.KindPortSpeed), "lan1", 100, 100, 100
							rows = append(rows, row)
						}
						if err := h.db.WriteRollups(ctx, rows); err != nil {
							t.Fatal(err)
						}
						h.fleet.setVitals(dev.ID, DeviceVitals{At: sc.now, Temp: collector.TempReading{State: collector.TempMeasured, MilliC: 95000}})
					}
					if err := h.srv.Alerts.Tick(ctx); err != nil {
						t.Fatal(err)
					}
					list, err := h.srv.Alerts.List(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if len(list.Incidents) > 0 {
						fired = true
						break
					}
				}
				if !fired {
					t.Fatal("continuous breaches never accumulated the 15-minute hold")
				}
				// A missed poll still leaves the incident unresolved.
				sc.now = sc.now.Add(time.Hour)
				if err := h.srv.Alerts.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				list, err := h.srv.Alerts.List(ctx)
				if err != nil || list.Rules[0].State != "unknown" || list.Incidents[0].State != "firing" {
					t.Fatalf("missing evidence: %+v %v", list, err)
				}
			})
		}
	}
}
