package store

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
)

func TestAlertStatePersistsWithSchema24Migration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alerts.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`DROP TABLE controller_alert_state; UPDATE schema_version SET version=23 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("v23 migration: %v", err)
	}
	state, err := db.LoadAlertState(ctx)
	if err != nil || len(state.Rules) != 0 {
		t.Fatalf("empty migrated state: %+v %v", state, err)
	}
	state.NextRuleID, state.NextIncidentID = 10, 20
	state.Delivery.Host = "hooks.example.com"
	if err := db.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	state, err = db.LoadAlertState(ctx)
	if err != nil || state.NextRuleID != 10 || state.NextIncidentID != 20 || state.Delivery.Host != "hooks.example.com" {
		t.Fatalf("state lost on reopen: %+v %v", state, err)
	}
	if err := db.SaveAlertState(ctx, alerts.PersistentState{Rules: make([]alerts.RuleRecord, 51)}); err == nil {
		t.Fatal("unbounded rules accepted")
	}
}

// A portable restore keeps the controller's push key, turns the ntfy channel
// off and drops every browser subscription with its history. A restored state
// that has a browser subscription but no push key is refused.
func TestPortableRestoreKeepsThePushKeyAndDropsBrowsers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alerts.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := alerts.New(db, func(context.Context, []alerts.RuleRecord, time.Time) (map[int64]alerts.Evidence, error) {
		return nil, nil
	}, func() alerts.Keeper { return keeper })
	topic, server := "alerts", "https://ntfy.example.com"
	if _, err := manager.SaveChannel(ctx, 0, alerts.ChannelRequest{Kind: alerts.ChannelNtfy, Name: "Phone", Enabled: true, ServerURL: &server, Topic: &topic}); err != nil {
		t.Fatal(err)
	}
	key, err := manager.PushKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	browser, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	request := alerts.PushSubscriptionRequest{Name: "Laptop", PublicKey: key, Endpoint: "https://push.example.net/push/restore"}
	request.Keys.P256dh = base64.RawURLEncoding.EncodeToString(browser.PublicKey().Bytes())
	request.Keys.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	if _, _, err := manager.SubscribePush(ctx, request); err != nil {
		t.Fatal(err)
	}
	original, err := db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PausePortableRestoreAlertDelivery(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.VAPIDPublicKey != key || !bytes.Equal(state.VAPIDCiphertext, original.VAPIDCiphertext) {
		t.Fatal("the restore lost the controller's push key")
	}
	if len(state.Channels) != 1 || state.Channels[0].Kind != alerts.ChannelNtfy || state.Channels[0].Status.Enabled || len(state.PushRemoved) != 0 {
		t.Fatalf("restored channels: %+v, removed %+v", state.Channels, state.PushRemoved)
	}
	// The original state with both halves of the push key gone.
	original.VAPIDPublicKey, original.VAPIDCiphertext = "", nil
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE controller_alert_state SET state_json=? WHERE id=1`, raw); err != nil {
		t.Fatal(err)
	}
	if err := db.PausePortableRestoreAlertDelivery(ctx); err == nil {
		t.Fatal("a restored browser subscription without the push key it was made with was accepted")
	}
}

func TestPortableRestorePausesAlertDeliveryUntilExplicitReenable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alerts.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := int64(10000)
	known, value := true, float64(1)
	manager := alerts.New(db, func(context.Context, []alerts.RuleRecord, time.Time) (map[int64]alerts.Evidence, error) {
		return map[int64]alerts.Evidence{1: {Known: known, Value: value, ObservedAt: now, MaxGap: 120}}, nil
	}, func() alerts.Keeper { return keeper })
	manager.Now = func() time.Time { return time.Unix(now, 0) }
	sends := 0
	manager.Send = func(context.Context, string, string, alerts.Notification) error { sends++; return nil }
	url := "https://hooks.example.com/private-secret"
	if _, err := manager.SetDelivery(ctx, alerts.DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SaveRule(ctx, 0, alerts.Config{Name: "Gateway", Condition: "device_offline", DeviceID: 1, HoldSeconds: 60, CooldownSeconds: 60, Urgency: alerts.UrgencyCritical, Enabled: true}, func(int64) (string, error) { return "fixture-identity", nil }); err != nil {
		t.Fatal(err)
	}
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := bytes.Clone(state.DestinationCiphertext)
	state.NextIncidentID = 1
	state.Rules[0].IncidentID = 1
	state.Rules[0].LastNotification = now
	state.Incidents = []alerts.Incident{{ID: 1, RuleID: 1, RuleName: "Gateway", DeviceID: 1, Condition: "device_offline", Category: alerts.CategoryDevice,
		Urgency: alerts.UrgencyCritical, State: "firing", StartedAt: now, DeliveryState: "pending"}}
	state.Queue = []alerts.QueuedDelivery{{Notification: alerts.Notification{EventID: "oonfeewrt-alert-1-firing", Event: "firing", At: now, Incident: state.Incidents[0]}, NextAttempt: now, ExpiresAt: now + 1800}}
	if err := db.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := db.PausePortableRestoreAlertDelivery(ctx); err != nil {
		t.Fatal(err)
	}
	state, err = db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Delivery.Enabled || !state.Delivery.Configured || len(state.Queue) != 0 || state.EvaluatedAt != nil || !bytes.Equal(ciphertext, state.DestinationCiphertext) {
		t.Fatal("restore failed to pause delivery or preserve its encrypted destination")
	}
	rule := state.Rules[0]
	if rule.State != "unknown" || rule.LastEvaluation != 0 || rule.PendingSince != 0 || rule.LastNotification != now || rule.IncidentID != 1 || state.Incidents[0].State != "firing" || state.Incidents[0].DeliveryState != "cancelled" {
		t.Fatal("restore lost cooldown/history or retained pending continuity")
	}
	known = false
	now += 60
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sends != 0 {
		t.Fatal("restored outbox delivered without owner authorization")
	}
	list, _ := manager.List(ctx)
	if list.Incidents[0].State != "firing" {
		t.Fatal("unknown restore evidence falsely recovered")
	}
	if _, err := manager.SetDelivery(ctx, alerts.DeliveryRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now += 60
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sends != 0 {
		t.Fatal("reenabling replayed cancelled history")
	}
	known, value = true, 0
	now += 60
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sends != 1 {
		t.Fatal("explicit reenable did not allow a new evidenced transition")
	}
}

func TestAlertSchemaBoundsAttestedAndMalformedStateFailsClosed(t *testing.T) {
	db := open(t)
	if _, err := db.SQL().Exec(`INSERT INTO controller_alert_state(id,state_json) VALUES(2,'{}')`); err == nil {
		t.Fatal("second alert snapshot admitted")
	}
	if _, err := db.SQL().Exec(`INSERT INTO controller_alert_state(id,state_json) VALUES(1,'not json')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LoadAlertState(context.Background()); err == nil {
		t.Fatal("invalid state silently reset")
	}
	if _, err := db.SQL().Exec(`DROP TABLE controller_alert_state; CREATE TABLE controller_alert_state(id INTEGER PRIMARY KEY,state_json BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := verifySchemaV24(context.Background(), db.SQL()); err == nil {
		t.Fatal("missing singleton/size bounds accepted")
	}
}

func TestAlertRecoveryAuthenticatesEveryStoredDestination(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	plain := []byte(`{"url":"https://hooks.example.com/private-secret","token":"private-token"}`)
	ciphertext, err := db.protector.Seal(plain, []byte(alerts.DestinationContext))
	if err != nil {
		t.Fatal(err)
	}
	state := alerts.PersistentState{Delivery: alerts.Delivery{Configured: true, Enabled: true, Host: "hooks.example.com"}, DestinationCiphertext: ciphertext}
	if err := db.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := db.validateRecoveryAlerts(ctx, db.SQL()); err != nil {
		t.Fatal(err)
	}
	state.DestinationCiphertext[len(state.DestinationCiphertext)-1] ^= 1
	if err := db.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	err = db.validateRecoveryAlerts(ctx, db.SQL())
	if err == nil || strings.Contains(err.Error(), "private-") {
		t.Fatalf("corrupt destination accepted or leaked: %v", err)
	}
}

// preCategoryState is alert state as a controller before categories and
// urgency wrote it: one rule of every condition that existed then, an open
// incident, a resolved one of a deleted rule, and a queued notice.
const preCategoryState = `{
 "rules": [
  {"name":"Gateway offline","condition":"device_offline","device_id":1,"threshold":0,"hold_seconds":60,"cooldown_seconds":600,"enabled":true,
   "id":1,"state":"firing","since":null,"value":null,"observed_at":null,"reason":"","target_identity":"aa:bb:cc:00:00:01","incident_id":1},
  {"name":"Slow WAN","condition":"wan_latency","device_id":1,"threshold":80,"hold_seconds":300,"cooldown_seconds":600,"enabled":true,
   "id":2,"state":"clear","since":null,"value":null,"observed_at":null,"reason":"","target_identity":"aa:bb:cc:00:00:01"},
  {"name":"Lossy WAN","condition":"wan_loss","device_id":1,"threshold":3,"hold_seconds":300,"cooldown_seconds":600,"enabled":false,
   "id":3,"state":"disabled","since":null,"value":null,"observed_at":null,"reason":"","target_identity":"aa:bb:cc:00:00:01"},
  {"name":"Below plan","condition":"speed_below_plan","device_id":0,"threshold":80,"hold_seconds":0,"cooldown_seconds":600,"enabled":true,
   "id":4,"state":"unknown","since":null,"value":null,"observed_at":null,"reason":"","target_identity":"controller-host"}
 ],
 "incidents": [
  {"id":1,"rule_id":1,"rule_name":"Gateway offline","device_id":1,"device_name":"Gateway","condition":"device_offline","state":"firing",
   "started_at":1000,"resolved_at":null,"value":1,"delivery_state":"pending","delivery_error":""},
  {"id":2,"rule_id":9,"rule_name":"Removed","device_id":0,"device_name":"","condition":"speed_below_plan","state":"resolved",
   "started_at":900,"resolved_at":950,"value":40,"delivery_state":"sent","delivery_error":""}
 ],
 "queue": [
  {"notification":{"event_id":"oonfeewrt-alert-1-firing","event":"firing","at":1000,"incident":
   {"id":1,"rule_id":1,"rule_name":"Gateway offline","device_id":1,"device_name":"Gateway","condition":"device_offline","state":"firing",
    "started_at":1000,"resolved_at":null,"value":1,"delivery_state":"pending","delivery_error":""}},
   "attempts":0,"next_attempt":1000,"expires_at":2800}
 ],
 "delivery": {"configured":false,"host":"","enabled":false,"last_attempt_at":null,"last_success_at":null,"last_error":""},
 "destination_ciphertext": null, "evaluated_at": 1000, "next_rule_id": 9, "next_incident_id": 2
}`

func TestAlertStateFromBeforeCategoriesMigratesOnLoadAndRestore(t *testing.T) {
	ctx := context.Background()
	for _, path := range []string{"load", "restore"} {
		t.Run(path, func(t *testing.T) {
			db := open(t)
			if _, err := db.SQL().Exec(`INSERT INTO controller_alert_state(id,state_json) VALUES(1,?)`, preCategoryState); err != nil {
				t.Fatal(err)
			}
			if path == "restore" {
				if err := db.PausePortableRestoreAlertDelivery(ctx); err != nil {
					t.Fatalf("restore rejected pre-category state: %v", err)
				}
			}
			state, err := db.LoadAlertState(ctx)
			if err != nil {
				t.Fatalf("load rejected pre-category state: %v", err)
			}
			want := map[int64][2]string{1: {"device", "critical"}, 2: {"internet", "warning"}, 3: {"internet", "warning"}, 4: {"internet", "warning"}}
			for _, r := range state.Rules {
				if got := [2]string{r.Category, r.Urgency}; got != want[r.ID] {
					t.Fatalf("rule %d migrated to %v, want %v", r.ID, got, want[r.ID])
				}
			}
			// The open incident takes its rule's class; the deleted rule's takes its condition's.
			if i := state.Incidents[0]; i.Category != "device" || i.Urgency != "critical" {
				t.Fatalf("open incident: %+v", i)
			}
			if i := state.Incidents[1]; i.Category != "internet" || i.Urgency != "warning" {
				t.Fatalf("incident of a deleted rule: %+v", i)
			}
			if path == "load" {
				if n := state.Queue[0].Notification.Incident; n.Category != "device" || n.Urgency != "critical" {
					t.Fatalf("queued notice: %+v", n)
				}
			}
			// Saving writes the migrated form, which then validates as it is.
			if err := db.SaveAlertState(ctx, state); err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err := db.SQL().QueryRow(`SELECT state_json FROM controller_alert_state WHERE id=1`).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(raw, []byte(`"urgency":"critical"`)) || !bytes.Contains(raw, []byte(`"category":"internet"`)) {
				t.Fatalf("migrated state not persisted: %s", raw)
			}
			// A class that disagrees with its condition, or an unknown urgency, fails closed.
			bad := state
			bad.Rules = append([]alerts.RuleRecord(nil), state.Rules...)
			bad.Rules[0].Category = "wifi"
			if err := db.SaveAlertState(ctx, bad); err == nil {
				t.Fatal("rule filed under another condition's category accepted")
			}
			bad.Rules[0].Category, bad.Rules[0].Urgency = "device", "loud"
			if err := db.SaveAlertState(ctx, bad); err == nil {
				t.Fatal("unknown urgency accepted")
			}
		})
	}
}

// A pre-category state at the old 2 MiB bound, stored by a schema-30
// controller, gains about 43 bytes a record when it is classified. Its 499
// open incidents of deleted rules and the open incident of its one rule are
// all protected history. After the v31 migration it must load, save and pass
// a portable restore with every incident kept.
func TestOldBoundPreCategoryStateMigratesAndKeepsEveryIncident(t *testing.T) {
	ctx := context.Background()
	legacy := func(nameLength int) []byte {
		s := alerts.PersistentState{NextRuleID: 500, NextIncidentID: 500, Rules: []alerts.RuleRecord{{Rule: alerts.Rule{
			Config: alerts.Config{Name: "Gateway", Condition: "device_offline", DeviceID: 1, HoldSeconds: 60, CooldownSeconds: 600, Enabled: true},
			ID:     500, State: "firing"}, TargetIdentity: "fixture", IncidentID: 500}}}
		for id := int64(1); id <= 500; id++ {
			s.Incidents = append(s.Incidents, alerts.Incident{ID: id, RuleID: id, RuleName: "Gateway", DeviceID: 1, DeviceName: strings.Repeat("<", nameLength),
				Condition: "device_offline", State: "firing", StartedAt: id, DeliveryState: "sent"})
		}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		raw = bytes.ReplaceAll(raw, []byte(`"category":"",`), nil)
		return bytes.ReplaceAll(raw, []byte(`"urgency":"",`), nil)
	}
	const oldBound = 2097152
	raw := legacy((oldBound - len(legacy(0))) / (500 * 6))
	if len(raw) > oldBound || len(raw) < oldBound-3000 || bytes.Contains(raw, []byte(`"urgency"`)) {
		t.Fatalf("fixture is %d bytes", len(raw))
	}
	for _, path := range []string{"save", "restore"} {
		t.Run(path, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "alerts.db")
			keeper := testProtector(t, file)
			db, err := Open(ctx, driver, file, keeper)
			if err != nil {
				t.Fatal(err)
			}
			// The table and row exactly as schema 30 held them.
			if _, err := db.SQL().Exec(`DROP TABLE controller_alert_state;
CREATE TABLE controller_alert_state (id INTEGER PRIMARY KEY CHECK (id=1), state_json BLOB NOT NULL CHECK (length(state_json)<=2097152));
UPDATE schema_version SET version=30 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.SQL().Exec(`INSERT INTO controller_alert_state(id,state_json) VALUES(1,?)`, raw); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err = Open(ctx, driver, file, keeper); err != nil {
				t.Fatalf("v31 migration: %v", err)
			}
			defer db.Close()
			if path == "restore" {
				if err := db.PausePortableRestoreAlertDelivery(ctx); err != nil {
					t.Fatalf("restore: %v", err)
				}
			} else {
				state, err := db.LoadAlertState(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := db.SaveAlertState(ctx, state); err != nil {
					t.Fatalf("save: %v", err)
				}
			}
			state, err := db.LoadAlertState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for i, incident := range state.Incidents {
				if incident.ID != int64(i+1) || incident.State != "firing" || incident.Urgency != alerts.UrgencyCritical || incident.Category != alerts.CategoryDevice {
					t.Fatalf("incident %d after %s: %+v", i+1, path, incident)
				}
			}
			if len(state.Incidents) != 500 {
				t.Fatalf("kept %d incidents", len(state.Incidents))
			}
		})
	}
}

// A portable restore rewrites the alert state, and the rewrite can grow it
// (each enabled rule gains the restore reason). Every ordinary save keeps
// alerts.RestoreReserveBytes free for that, so a state saved at its limit,
// with all 50 rules enabled, passes preview and preparation. A backup whose
// rewrite would not fit is refused by preview validation as well as by
// preparation, so preview never accepts what preparation then rejects.
func TestAlertStateAtEachBoundPassesOrFailsRestoreTheSameWayInPreviewAndPreparation(t *testing.T) {
	ctx := context.Background()
	sized := func(target int) []byte {
		s := alerts.PersistentState{NextRuleID: 500, NextIncidentID: 500}
		for id := int64(1); id <= 50; id++ {
			s.Rules = append(s.Rules, alerts.RuleRecord{Rule: alerts.Rule{Config: alerts.Config{Name: "R", Condition: "device_offline", DeviceID: 1,
				HoldSeconds: 60, CooldownSeconds: 600, Urgency: alerts.UrgencyCritical, Enabled: true}, Category: alerts.CategoryDevice, ID: id, State: "clear"}, TargetIdentity: "fixture"})
		}
		for id := int64(1); id <= 500; id++ {
			s.Incidents = append(s.Incidents, alerts.Incident{ID: id, RuleID: id, RuleName: "R", DeviceID: 1, Condition: "device_offline",
				Category: alerts.CategoryDevice, Urgency: alerts.UrgencyCritical, State: "firing", StartedAt: id, DeliveryState: "sent"})
		}
		base, _ := json.Marshal(s)
		extra := target - len(base)
		// '<' is six bytes once encoded, 'a' one: fill with the first, finish exactly with the second.
		for i := range s.Incidents {
			n := min(extra/6, 1000)
			s.Incidents[i].DeviceName = strings.Repeat("<", n)
			extra -= 6 * n
			if extra < 6 {
				s.Incidents[i].DeviceName += strings.Repeat("a", extra)
				break
			}
		}
		raw, _ := json.Marshal(s)
		if len(raw) != target {
			t.Fatalf("fixture is %d bytes, want %d", len(raw), target)
		}
		return raw
	}
	store := func(t *testing.T, raw []byte) *DB {
		db := open(t)
		if _, err := db.SQL().Exec(`INSERT INTO controller_alert_state(id,state_json) VALUES(1,?)`, raw); err != nil {
			t.Fatal(err)
		}
		return db
	}
	t.Run("saved at its limit", func(t *testing.T) {
		db := store(t, sized(alerts.MaxSavedStateBytes))
		state, err := db.LoadAlertState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SaveAlertState(ctx, state); err != nil {
			t.Fatalf("save at the limit: %v", err)
		}
		if err := db.validateRecoveryAlerts(ctx, db.SQL()); err != nil {
			t.Fatalf("preview: %v", err)
		}
		if err := db.PausePortableRestoreAlertDelivery(ctx); err != nil {
			t.Fatalf("preparation: %v", err)
		}
		var size int
		if err := db.SQL().QueryRow(`SELECT length(state_json) FROM controller_alert_state`).Scan(&size); err != nil || size <= alerts.MaxSavedStateBytes {
			t.Fatalf("the rewrite did not use the reserve: %d %v", size, err)
		}
	})
	t.Run("one byte over the save limit", func(t *testing.T) {
		db := store(t, sized(alerts.MaxSavedStateBytes+1))
		state, err := db.LoadAlertState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SaveAlertState(ctx, state); err == nil {
			t.Fatal("a save past the restore reserve was accepted")
		}
	})
	t.Run("at the table bound", func(t *testing.T) {
		db := store(t, sized(alerts.MaxStateBytes))
		if err := db.validateRecoveryAlerts(ctx, db.SQL()); err == nil {
			t.Fatal("preview accepted a backup its restore rewrite cannot store")
		}
		if err := db.PausePortableRestoreAlertDelivery(ctx); err == nil {
			t.Fatal("preparation stored a rewrite past the bound")
		}
	})
}

// Channel notices never push a state near its save limit past it, nor take
// the room the webhook's claims need. With four channels beside a due webhook
// notice, a new incident fires: the transition commits, the webhook sends
// both notices, and only channel material is refused, each refusing channel
// saying why: the newest channel notices when there is some room, every one
// when the state has less than the claims' reserve to spare beside them. The
// tight case sweeps headrooms that the webhook alone, without channels, can
// take, so wherever the channels' leftovers would land against the limit,
// a webhook claim still saves.
func TestChannelNoticesNeverStopANearLimitTransitionOrTheWebhook(t *testing.T) {
	t.Run("room for some channel notices", func(t *testing.T) {
		nearLimitTransition(t, 60*1024, strings.Repeat("<", 1024), true)
	})
	for headroom := 1000; headroom <= 2400; headroom += 28 {
		t.Run(fmt.Sprintf("%d bytes to spare", headroom), func(t *testing.T) {
			nearLimitTransition(t, headroom, "Gateway", false)
		})
	}
}

func nearLimitTransition(t *testing.T, headroom int, device string, someSent bool) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alerts.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := int64(10000)
	manager := alerts.New(db, func(context.Context, []alerts.RuleRecord, time.Time) (map[int64]alerts.Evidence, error) {
		return map[int64]alerts.Evidence{1: {Known: true, Value: 1, ObservedAt: now, MaxGap: 120, DeviceName: device}}, nil
	}, func() alerts.Keeper { return keeper })
	manager.Now = func() time.Time { return time.Unix(now, 0) }
	var webhook []string
	manager.Send = func(_ context.Context, _, _ string, n alerts.Notification) error {
		webhook = append(webhook, n.EventID)
		return nil
	}
	var channelSends atomic.Int32
	manager.SendChannel = func(context.Context, alerts.ChannelTarget, alerts.Notification) error {
		channelSends.Add(1)
		return nil
	}
	url := "https://hooks.example.com/alerts"
	if _, err := manager.SetDelivery(ctx, alerts.DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	server, topic := "https://ntfy.example.com", "alerts"
	for i := range alerts.MaxChannels {
		if _, err := manager.SaveChannel(ctx, 0, alerts.ChannelRequest{Kind: alerts.ChannelNtfy, Name: fmt.Sprintf("Channel %d", i+1),
			Enabled: true, ServerURL: &server, Topic: &topic}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manager.SaveRule(ctx, 0, alerts.Config{Name: "Gateway", Condition: "device_offline", DeviceID: 1, HoldSeconds: 60,
		CooldownSeconds: 60, Urgency: alerts.UrgencyCritical, Enabled: true}, func(int64) (string, error) { return "fixture-identity", nil }); err != nil {
		t.Fatal(err)
	}
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// Resolved history up to headroom below the save limit, the newest with
	// a webhook notice due now.
	state, err := db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resolved := now - 10
	for id := int64(1); id <= 400; id++ {
		state.Incidents = append(state.Incidents, alerts.Incident{ID: id, RuleID: 1, RuleName: "Gateway", DeviceID: 1, Condition: "device_offline",
			Category: alerts.CategoryDevice, Urgency: alerts.UrgencyCritical, State: "resolved", StartedAt: now - 100, ResolvedAt: &resolved, DeliveryState: "sent"})
	}
	state.NextIncidentID = 400
	state.Incidents[399].DeliveryState = "pending"
	state.Queue = []alerts.QueuedDelivery{{Notification: alerts.Notification{EventID: "oonfeewrt-alert-400-resolved", Event: "resolved", At: now,
		Incident: state.Incidents[399]}, NextAttempt: now, ExpiresAt: now + 1800}}
	base, _ := json.Marshal(state)
	extra := alerts.MaxSavedStateBytes - headroom - len(base)
	for i := range state.Incidents[:399] {
		n := min(extra/6, 1024)
		state.Incidents[i].DeviceName = strings.Repeat("<", n)
		extra -= 6 * n
		if n < 1024 {
			// The rest, under six bytes, as plain characters on the next.
			state.Incidents[i+1].DeviceName = strings.Repeat("a", extra)
			break
		}
	}
	if raw, _ := json.Marshal(state); len(raw) != alerts.MaxSavedStateBytes-headroom {
		t.Fatalf("fixture is %d bytes, want %d", len(raw), alerts.MaxSavedStateBytes-headroom)
	}
	if err := db.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	now += 60
	if err := manager.Tick(ctx); err != nil {
		t.Fatalf("the transition or a webhook claim did not commit: %v", err)
	}
	if len(webhook) != 2 || webhook[0] != "oonfeewrt-alert-400-resolved" || webhook[1] != "oonfeewrt-alert-401-firing" {
		t.Fatalf("webhook sends %v", webhook)
	}
	state, err = db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fired := state.Incidents[len(state.Incidents)-1]
	if fired.ID != 401 || fired.State != "firing" || fired.DeliveryState != "sent" {
		t.Fatalf("the new incident: %+v", fired)
	}
	refused, sent := 0, 0
	for _, c := range state.Channels {
		var got string
		for _, o := range fired.Channels {
			if o.Channel == c.ID {
				got = o.State
			}
		}
		full := strings.HasPrefix(c.Status.LastError, "Alert storage is full") || !someSent && c.Status.LastError == ""
		switch {
		case (got == "failed" || got == "" && !someSent) && full:
			refused++
		case got == "sent":
			sent++
		default:
			t.Fatalf("channel %d: outcome %q, last error %q", c.ID, got, c.Status.LastError)
		}
	}
	if refused == 0 || int32(sent) != channelSends.Load() || someSent != (sent > 0) {
		t.Fatalf("%d channels refused, %d sent, %d channel sends", refused, sent, channelSends.Load())
	}
}

// A channel send that ends after its tick's deadline is still recorded, so a
// receiver's confirmation is never followed by a resend once the lease ends.
func TestALateChannelConfirmationIsRecordedAfterTheTickDeadline(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alerts.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mu sync.Mutex
	now, value := int64(10000), 1.0
	manager := alerts.New(db, func(context.Context, []alerts.RuleRecord, time.Time) (map[int64]alerts.Evidence, error) {
		mu.Lock()
		defer mu.Unlock()
		return map[int64]alerts.Evidence{1: {Known: true, Value: value, ObservedAt: now, MaxGap: 120, DeviceName: "Gateway"}}, nil
	}, func() alerts.Keeper { return keeper })
	manager.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return time.Unix(now, 0)
	}
	release := make(chan struct{})
	sends := 0
	manager.SendChannel = func(context.Context, alerts.ChannelTarget, alerts.Notification) error {
		mu.Lock()
		sends++
		mu.Unlock()
		<-release // ignores cancellation, then confirms
		return nil
	}
	server, topic := "https://ntfy.example.com", "alerts"
	if _, err := manager.SaveChannel(ctx, 0, alerts.ChannelRequest{Kind: alerts.ChannelNtfy, Name: "Phone", Enabled: true,
		ServerURL: &server, Topic: &topic}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SaveRule(ctx, 0, alerts.Config{Name: "Gateway", Condition: "device_offline", DeviceID: 1, HoldSeconds: 60,
		CooldownSeconds: 60, Urgency: alerts.UrgencyCritical, Enabled: true}, func(int64) (string, error) { return "fixture-identity", nil }); err != nil {
		t.Fatal(err)
	}
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now += 60
	mu.Unlock()
	tickCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err = manager.Tick(tickCtx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tick: %v", err)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		state, err := db.LoadAlertState(ctx)
		if err == nil && len(state.Channels[0].Queue) == 0 {
			if state.Incidents[0].Channels[0].State != "sent" {
				t.Fatalf("recorded outcome %+v", state.Incidents[0].Channels)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the late confirmation was never recorded: %+v %v", state.Channels, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	now += 600
	mu.Unlock()
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sends != 1 {
		t.Fatalf("a confirmed notice was sent again: %d sends", sends)
	}
}

// The webhook records its outcome under the tick's context, as f876ba4 did:
// with no channel configured, a confirmation that arrives after the tick's
// deadline is not recorded, so the claim stays and the notice is sent again,
// under the same event ID, once its lease ends.
func TestALateWebhookConfirmationKeepsF876ba4sRetry(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "alerts.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var now atomic.Int64
	now.Store(10000)
	manager := alerts.New(db, func(context.Context, []alerts.RuleRecord, time.Time) (map[int64]alerts.Evidence, error) {
		return map[int64]alerts.Evidence{1: {Known: true, Value: 1, ObservedAt: now.Load(), MaxGap: 120, DeviceName: "Gateway"}}, nil
	}, func() alerts.Keeper { return keeper })
	manager.Now = func() time.Time { return time.Unix(now.Load(), 0) }
	var mu sync.Mutex
	var sent []string
	manager.Send = func(sendCtx context.Context, _, _ string, n alerts.Notification) error {
		mu.Lock()
		sent = append(sent, n.EventID)
		first := len(sent) == 1
		mu.Unlock()
		if first {
			<-sendCtx.Done() // the receiver confirms only after the deadline
		}
		return nil
	}
	url := "https://hooks.example.com/alerts"
	if _, err := manager.SetDelivery(ctx, alerts.DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SaveRule(ctx, 0, alerts.Config{Name: "Gateway", Condition: "device_offline", DeviceID: 1, HoldSeconds: 60,
		CooldownSeconds: 60, Urgency: alerts.UrgencyCritical, Enabled: true}, func(int64) (string, error) { return "fixture-identity", nil }); err != nil {
		t.Fatal(err)
	}
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	now.Add(60)
	tickCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err = manager.Tick(tickCtx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tick: %v", err)
	}
	// Within the lease nothing is sent again; after it, the same event is.
	now.Add(299)
	if err := manager.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	now.Add(1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := manager.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := append([]string(nil), sent...)
		mu.Unlock()
		if len(got) == 2 {
			if got[0] != got[1] {
				t.Fatalf("the retry changed the event ID: %v", got)
			}
			break
		}
		if len(got) > 2 || time.Now().After(deadline) {
			t.Fatalf("webhook sends %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	state, err := db.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Queue) != 0 || state.Incidents[0].DeliveryState != "sent" {
		t.Fatalf("after the retry: queue %+v, state %q", state.Queue, state.Incidents[0].DeliveryState)
	}
}

// A private-ntfy grant without the change that made it is refused by restore
// preview and preparation alike; an attributed one passes, and the restored
// controller starts with private ntfy servers blocked.
func TestRestoreRefusesAnUnattributedPrivateNtfyGrantAndBlocksAnyGrant(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		at   int64
		by   string
		ok   bool
	}{{"unattributed", 0, "", false}, {"no actor", 100, "", false}, {"no time", 0, "owner", false}, {"attributed", 100, "owner", true}} {
		t.Run(tc.name, func(t *testing.T) {
			db := open(t)
			raw, _ := json.Marshal(alerts.PersistentState{PrivateNtfyAllowed: true, PrivateNtfyChangedAt: tc.at, PrivateNtfyChangedBy: tc.by})
			if _, err := db.SQL().Exec(`INSERT INTO controller_alert_state(id,state_json) VALUES(1,?)`, raw); err != nil {
				t.Fatal(err)
			}
			preview := db.validateRecoveryAlerts(ctx, db.SQL())
			preparation := db.PausePortableRestoreAlertDelivery(ctx)
			if (preview == nil) != tc.ok || (preparation == nil) != tc.ok {
				t.Fatalf("preview %v, preparation %v", preview, preparation)
			}
			if !tc.ok {
				return
			}
			state, err := db.LoadAlertState(ctx)
			if err != nil || state.PrivateNtfyAllowed || state.PrivateNtfyChangedAt != 0 || state.PrivateNtfyChangedBy != "" {
				t.Fatalf("restored setting: %+v %v", state, err)
			}
		})
	}
}
