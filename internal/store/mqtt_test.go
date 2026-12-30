package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

func mqttBroker(password string) integrations.MQTTConfig {
	return integrations.MQTTConfig{Host: "mqtt.home.example", Port: 8883, TLS: true, Username: "publisher",
		Password: password, TopicPrefix: "home/net"}
}

// The saved password is reused only from the row the save's transaction
// holds: a form opened before a password rotation cannot write the old
// password back, a save that changes nothing records nothing, and a reused
// password never goes to a different broker.
func TestMQTTSaveResolvesThePasswordInsideTheTransaction(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	save := func(s MQTTSave) (MQTTSetting, bool, error) {
		return db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, s)
	}
	first, changed, err := save(MQTTSave{Config: mqttBroker("old-secret")})
	if err != nil || !changed {
		t.Fatalf("first save: changed=%v %v", changed, err)
	}
	opened := first.Revision
	rotated, _, err := save(MQTTSave{Config: mqttBroker("new-secret"), ExpectedRevision: opened})
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Revision <= opened {
		t.Fatalf("revision did not move: %d then %d", opened, rotated.Revision)
	}

	// A form opened before the rotation, keeping "the saved password".
	edit := mqttBroker("")
	edit.TopicPrefix = "home/stale"
	if _, _, err := save(MQTTSave{Config: edit, KeepPassword: true, ExpectedRevision: opened}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("stale save: %v", err)
	}
	if _, _, err := save(MQTTSave{Config: mqttBroker("x"), ExpectedRevision: 0}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("a first save over an existing setting: %v", err)
	}

	edit.TopicPrefix = "home/routers"
	kept, changed, err := save(MQTTSave{Config: edit, KeepPassword: true, ExpectedRevision: rotated.Revision})
	if err != nil || !changed || kept.Config.Password != "new-secret" || kept.Config.ClientID != first.Config.ClientID {
		t.Fatalf("same-broker edit: changed=%v %+v %v", changed, kept.Config, err)
	}
	if _, changed, err := save(MQTTSave{Config: edit, KeepPassword: true, ExpectedRevision: kept.Revision}); err != nil || changed {
		t.Fatalf("identical save: changed=%v %v", changed, err)
	}
	other := edit
	other.Host = "other.home.example"
	if _, _, err := save(MQTTSave{Config: other, KeepPassword: true, ExpectedRevision: kept.Revision}); !errors.Is(err, ErrMQTTPasswordRequired) {
		t.Fatalf("saved password for another broker: %v", err)
	}
	loaded, err := db.LoadMQTTSetting(ctx)
	if err != nil || loaded.Config.Password != "new-secret" || loaded.Config.TopicPrefix != "home/routers" {
		t.Fatalf("loaded %+v %v", loaded.Config, err)
	}
	var configured int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE event=?`, MQTTConfiguredEvent).Scan(&configured); err != nil || configured != 3 {
		t.Fatalf("configured records = %d %v", configured, err)
	}
}

// Removal moves the revision too, so a form opened before a removal and a
// new save, both within the same second, is still refused, and so is a form
// opened with no broker after another owner saved and removed one.
func TestMQTTRevisionOutlivesRemoval(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	save := func(s MQTTSave) (MQTTSetting, bool, error) {
		return db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, s)
	}
	first, _, err := save(MQTTSave{Config: mqttBroker("one")})
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := db.DeleteMQTTConfig(ctx, actorOf(owner)); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	// A form opened with no broker ever saved.
	if _, _, err := save(MQTTSave{Config: mqttBroker("two"), ExpectedRevision: 0}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("a form opened before the save and removal: %v", err)
	}
	gone, err := db.LoadMQTTSetting(ctx)
	if err != nil || gone.Config != nil || gone.Enabled || gone.Revision <= first.Revision {
		t.Fatalf("after removal: %+v %v", gone, err)
	}
	second, _, err := save(MQTTSave{Config: mqttBroker("two"), ExpectedRevision: gone.Revision})
	if err != nil {
		t.Fatal(err)
	}
	// The form opened on the first broker, whatever the clock says.
	if _, _, err := save(MQTTSave{Config: mqttBroker("three"), ExpectedRevision: first.Revision}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("a form opened before the removal and the new save: %v", err)
	}
	if loaded, _ := db.LoadMQTTSetting(ctx); loaded.Config == nil || loaded.Config.Password != "two" || loaded.Revision != second.Revision {
		t.Fatalf("the replacement was overwritten: %+v", loaded)
	}
	if removed, err := db.DeleteMQTTConfig(ctx, actorOf(owner)); err != nil || !removed {
		t.Fatalf("second remove: %v %v", removed, err)
	}
	if removed, err := db.DeleteMQTTConfig(ctx, actorOf(owner)); err != nil || removed {
		t.Fatalf("removing nothing: %v %v", removed, err)
	}
}

// The record of retained device states belongs to one revision of the
// setting: once the broker, the prefix, publishing or the setting itself
// changed, a record written for the old revision lands nowhere.
func TestMQTTRetainedRecordIsBoundToItsRevision(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	saved, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: mqttBroker("one")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMQTTRetained(ctx, saved.Revision, []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	moved := mqttBroker("")
	moved.TopicPrefix = "home/other"
	next, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until,
		MQTTSave{Config: moved, KeepPassword: true, ExpectedRevision: saved.Revision})
	if err != nil || len(next.Retained) != 0 {
		t.Fatalf("new prefix: %+v %v", next.Retained, err)
	}
	if err := db.SetMQTTRetained(ctx, saved.Revision, []int64{1, 2, 3}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("a record for the old prefix: %v", err)
	}
	if loaded, _ := db.LoadMQTTSetting(ctx); len(loaded.Retained) != 0 {
		t.Fatalf("the old prefix's record landed on the new one: %v", loaded.Retained)
	}
	if removed, err := db.DeleteMQTTConfig(ctx, actorOf(owner)); err != nil || !removed {
		t.Fatal(err)
	}
	if err := db.SetMQTTRetained(ctx, next.Revision, []int64{4}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("a record after removal: %v", err)
	}
}

// A portable restore must not carry permission to publish, nor the client
// identifier the original controller still uses on the broker.
func TestPortableRestorePausesMQTTAndRenewsTheClientID(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	saved, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: mqttBroker("secret")})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetMQTTEnabled(ctx, actorOf(owner), "hash-1", until, true, saved.Revision); err != nil {
		t.Fatal(err)
	}
	if err := db.PausePortableRestoreMQTT(ctx); err != nil {
		t.Fatal(err)
	}
	restored, err := db.LoadMQTTSetting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Enabled || restored.Config == nil || restored.Config.Host != "mqtt.home.example" ||
		restored.Config.Password != "secret" || restored.Config.ClientID == saved.Config.ClientID {
		t.Fatalf("after portable restore: enabled=%v %+v", restored.Enabled, restored.Config)
	}
	var reason string
	if err := db.SQL().QueryRowContext(ctx, `SELECT json_extract(detail_json,'$.reason') FROM events
WHERE event=? ORDER BY id DESC LIMIT 1`, MQTTDisabledEvent).Scan(&reason); err != nil || reason != "portable_restore" {
		t.Fatalf("pause audit reason=%q %v", reason, err)
	}
}
