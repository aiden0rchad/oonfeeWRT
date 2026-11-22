package store

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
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
