package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A v35 database, publishing on, gains discovery turned off under the
// default prefix, with publishing as it was, and every adopted router gains
// a discovery token; a pending one does not.
func TestSchema36StartsDiscoveryOff(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v35.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	saved, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: mqttBroker("one")})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetMQTTEnabled(ctx, actorOf(owner), "hash-1", until, true, saved.Revision); err != nil {
		t.Fatal(err)
	}
	at := int64(1750000000)
	adopted := &Device{MAC: "02:00:00:00:36:01", Host: "192.0.2.1", Name: "adopted", AdoptedAt: &at}
	pending := &Device{MAC: "02:00:00:00:36:02", Host: "192.0.2.2", Name: "pending"}
	for _, d := range []*Device{adopted, pending} {
		if err := db.UpsertDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// Back to exactly what migration 35 made, the row kept, then up again.
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
CREATE TABLE mqtt_v35_row AS SELECT id, config_enc, enabled, revision, changed_at, changed_by, retained_json FROM controller_mqtt_config;
DROP TABLE controller_mqtt_config;
`+mqttSettingsTableSQL+`;
INSERT INTO controller_mqtt_config SELECT * FROM mqtt_v35_row;
DROP TABLE mqtt_v35_row;
ALTER TABLE devices DROP COLUMN discovery_token;
UPDATE schema_version SET version=35 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v35: %v", err)
	}
	defer db.Close()
	loaded, err := db.LoadMQTTSetting(ctx)
	if err != nil || !loaded.Enabled || loaded.Discovery || loaded.DiscoveryPrefix != "homeassistant" ||
		loaded.DiscoveryNode != "" || len(loaded.DiscoveryRetained) != 0 {
		t.Fatalf("migrated setting: %+v %v", loaded, err)
	}
	gotAdopted, err := db.DeviceByID(ctx, adopted.ID)
	if err != nil || len(gotAdopted.DiscoveryToken) != 16 {
		t.Fatalf("migrated adopted router: %+v %v", gotAdopted, err)
	}
	if gotPending, err := db.DeviceByID(ctx, pending.ID); err != nil || gotPending.DiscoveryToken != "" {
		t.Fatalf("migrated pending router: %+v %v", gotPending, err)
	}
}

// Every adoption gets its own random discovery token, kept while the router
// stays adopted: a rename keeps it, an un-adopted row loses it, and a
// different router given a removed router's number, adopted in the same
// second, gets another one, so it never inherits the removed router's Home
// Assistant entities.
func TestDiscoveryTokenIsPerAdoption(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	at := int64(1750055498)
	old := &Device{MAC: "02:00:00:00:36:11", Host: "192.0.2.11", Name: "old", AdoptedAt: &at}
	if err := db.UpsertDevice(ctx, old); err != nil {
		t.Fatal(err)
	}
	first, err := db.DeviceByID(ctx, old.ID)
	if err != nil || len(first.DiscoveryToken) != 16 {
		t.Fatalf("adopted: %+v %v", first, err)
	}
	renamed := &Device{MAC: old.MAC, Host: old.Host, Name: "renamed", AdoptedAt: &at}
	if err := db.UpsertDevice(ctx, renamed); err != nil {
		t.Fatal(err)
	}
	if got, err := db.DeviceByID(ctx, old.ID); err != nil || got.Name != "renamed" || got.DiscoveryToken != first.DiscoveryToken {
		t.Fatalf("renamed: %+v %v, want token %s", got, err, first.DiscoveryToken)
	}

	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=?`, old.ID); err != nil {
		t.Fatal(err)
	}
	replacement := &Device{MAC: "02:00:00:00:36:12", Host: "192.0.2.11", Name: "old", AdoptedAt: &at}
	if err := db.UpsertDevice(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	got, err := db.DeviceByID(ctx, replacement.ID)
	if err != nil || replacement.ID != old.ID || *got.AdoptedAt != at {
		t.Fatalf("replacement %+v %v: want number %d and the same adoption second", got, err, old.ID)
	}
	if len(got.DiscoveryToken) != 16 || got.DiscoveryToken == first.DiscoveryToken {
		t.Fatalf("replacement token %q, removed router's %q", got.DiscoveryToken, first.DiscoveryToken)
	}

	pendingAgain := &Device{MAC: replacement.MAC, Host: replacement.Host, Name: "old"}
	if err := db.UpsertDevice(ctx, pendingAgain); err != nil {
		t.Fatal(err)
	}
	if p, err := db.DeviceByID(ctx, replacement.ID); err != nil || p.DiscoveryToken != "" {
		t.Fatalf("pending row: %+v %v", p, err)
	}
	// Adopted again from a struct loaded while the row was adopted: the old
	// token it carries must not come back.
	stale := *got
	stale.AdoptedAt = &at
	if err := db.UpsertDevice(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	again, err := db.DeviceByID(ctx, replacement.ID)
	if err != nil || len(again.DiscoveryToken) != 16 || again.DiscoveryToken == got.DiscoveryToken {
		t.Fatalf("re-adopted: %+v %v, earlier token %s", again, err, got.DiscoveryToken)
	}
	// While adopted, an upsert carrying another token keeps the stored one.
	other := *again
	other.DiscoveryToken = "0123456789abcdef"
	if err := db.UpsertDevice(ctx, &other); err != nil {
		t.Fatal(err)
	}
	if kept, err := db.DeviceByID(ctx, replacement.ID); err != nil || kept.DiscoveryToken != again.DiscoveryToken {
		t.Fatalf("adopted upsert: %+v %v, want token %s", kept, err, again.DiscoveryToken)
	}
}

// Both records hold a full fleet with the longest numbers: the retained
// router states (4,096 IDs) and the retained discovery messages (the
// controller and 4,096 router keys). A sweep of a full fleet writes both, so
// neither may fail at the database limit.
func TestMQTTDiscoveryRecordFitsAFullFleet(t *testing.T) {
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
	on, _, err := db.SetMQTTDiscovery(ctx, actorOf(owner), "hash-1", until, MQTTDiscoveryChange{Enabled: true, ExpectedRevision: saved.Revision})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, maxMQTTRetained)
	keys := []string{"controller"}
	for i := range int64(maxMQTTRetained) {
		ids = append(ids, math.MaxInt64-i)
		keys = append(keys, fmt.Sprintf("router_%d_%016x", math.MaxInt64-i, math.MaxInt64-i))
	}
	slices.Sort(keys)
	if err := db.SetMQTTRetained(ctx, on.Revision, ids); err != nil {
		t.Fatalf("a full fleet's state record: %v", err)
	}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", keys); err != nil {
		t.Fatalf("a full fleet's discovery record: %v", err)
	}
	loaded, err := db.LoadMQTTSetting(ctx)
	if err != nil || !slices.Equal(loaded.DiscoveryRetained, keys) || len(loaded.Retained) != maxMQTTRetained {
		t.Fatalf("loaded %d keys, %d states: %v", len(loaded.DiscoveryRetained), len(loaded.Retained), err)
	}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", append(keys, "router_1_0000000000000001")); err == nil {
		t.Fatal("recorded more keys than the publisher records")
	}
	if err := db.SetMQTTRetained(ctx, on.Revision, append(ids, 1)); err == nil {
		t.Fatal("recorded more states than the publisher records")
	}
}

// The discovery identifier is made the first time discovery is turned on
// and kept while it is turned off and on again and the broker is edited, so
// Home Assistant keeps the same devices. The discovery record follows the
// broker: a topic prefix change keeps it, a new broker empties it, and a
// record for an old revision lands nowhere.
func TestMQTTDiscoveryIdentifierAndRecord(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	set := func(on bool, prefix string, revision int64) (MQTTSetting, bool, error) {
		return db.SetMQTTDiscovery(ctx, actorOf(owner), "hash-1", until,
			MQTTDiscoveryChange{Enabled: on, Prefix: prefix, ExpectedRevision: revision})
	}
	if _, _, err := set(true, "", 0); !errors.Is(err, ErrMQTTNotConfigured) {
		t.Fatalf("on with no broker: %v", err)
	}
	saved, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: mqttBroker("one")})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetMQTTDiscovery(ctx, actorOf(owner), "hash-1", time.Now().Add(-time.Second),
		MQTTDiscoveryChange{Enabled: true, ExpectedRevision: saved.Revision}); !errors.Is(err, ErrMQTTCredentialChanged) {
		t.Fatalf("on with an expired confirmation: %v", err)
	}
	on, changed, err := set(true, "", saved.Revision)
	if err != nil || !changed || !on.Discovery || len(on.DiscoveryNode) != 12 || on.DiscoveryPrefix != "homeassistant" {
		t.Fatalf("on: %+v changed=%v %v", on, changed, err)
	}
	node := on.DiscoveryNode
	record := []string{"controller", "router_1_0a0b0c0d0a0b0c0d", "router_2_00ff00ff00ff00ff"}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", record); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"router_1"}, {"router_1_0a0b0c0d"}, {"router_01_0a0b0c0d0a0b0c0d"}, {"router_1_0A0B0C0D0A0B0C0D"}, {"router_1_0a0b0c0d0a0b0c0d/x"}, {"1"}} {
		if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", bad); err == nil {
			t.Fatalf("recorded the invalid key %q", bad)
		}
	}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "home/+", record); err == nil {
		t.Fatal("recorded under a wildcard prefix")
	}

	off, _, err := set(false, "homeassistant", 0)
	if err != nil || off.Discovery {
		t.Fatalf("off: %+v %v", off, err)
	}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", []string{"controller"}); !errors.Is(err, ErrMQTTStale) {
		t.Fatalf("a record for an old revision: %v", err)
	}
	if loaded, _ := db.LoadMQTTSetting(ctx); !slices.Equal(loaded.DiscoveryRetained, record) || loaded.DiscoveryRetainedPrefix != "homeassistant" {
		t.Fatalf("turning discovery off dropped what is still to clear: %+v", loaded)
	}
	again, _, err := set(true, "homeassistant", off.Revision)
	if err != nil || again.DiscoveryNode != node {
		t.Fatalf("on again: %+v %v", again, err)
	}

	edit := mqttBroker("")
	edit.TopicPrefix = "home/routers"
	edited, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: edit, KeepPassword: true, ExpectedRevision: again.Revision})
	if err != nil || !edited.Discovery || edited.DiscoveryNode != node || !slices.Equal(edited.DiscoveryRetained, record) {
		t.Fatalf("topic prefix edit: %+v %v", edited, err)
	}
	other := mqttBroker("two")
	other.Host = "other.home.example"
	moved, _, err := db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: other, ExpectedRevision: edited.Revision})
	if err != nil || moved.DiscoveryNode != node || len(moved.DiscoveryRetained) != 0 || moved.DiscoveryRetainedPrefix != "" {
		t.Fatalf("new broker: %+v %v", moved, err)
	}
	if loaded, err := db.LoadMQTTSetting(ctx); err != nil || len(loaded.DiscoveryRetained) != 0 || loaded.DiscoveryNode != node || !loaded.Discovery {
		t.Fatalf("loaded after new broker: %+v %v", loaded, err)
	}
}

// Removing the broker turns discovery off, and says so in its audit row;
// a portable restore turns it off with its own audit row and drops the
// identifier, so a copy never announces the original's devices, also when
// the broker was removed before the backup was taken.
func TestMQTTDiscoveryEndsWithRemovalAndRestore(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	turnOn := func() MQTTSetting {
		t.Helper()
		current, err := db.LoadMQTTSetting(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if current.Config == nil {
			if current, _, err = db.SaveMQTTConfig(ctx, actorOf(owner), "hash-1", until, MQTTSave{Config: mqttBroker("one"), ExpectedRevision: current.Revision}); err != nil {
				t.Fatal(err)
			}
		}
		on, _, err := db.SetMQTTDiscovery(ctx, actorOf(owner), "hash-1", until, MQTTDiscoveryChange{Enabled: true, ExpectedRevision: current.Revision})
		if err != nil {
			t.Fatal(err)
		}
		return on
	}
	audits := func(event string) int {
		t.Helper()
		var n int
		if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE event=?`, event).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := turnOn()
	var hadDiscovery int
	if removed, err := db.DeleteMQTTConfig(ctx, actorOf(owner)); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT json_extract(detail_json,'$.had_discovery') FROM events WHERE event=?`,
		MQTTRemovedEvent).Scan(&hadDiscovery); err != nil || hadDiscovery != 1 {
		t.Fatalf("removal audit had_discovery=%d %v", hadDiscovery, err)
	}
	if loaded, err := db.LoadMQTTSetting(ctx); err != nil || loaded.Discovery || loaded.Config != nil || loaded.DiscoveryNode != first.DiscoveryNode {
		t.Fatalf("after removal: %+v %v", loaded, err)
	}
	// A backup taken now still holds the identifier: restoring it empties it.
	if err := db.PausePortableRestoreMQTT(ctx); err != nil {
		t.Fatal(err)
	}
	if loaded, err := db.LoadMQTTSetting(ctx); err != nil || loaded.Config != nil || loaded.DiscoveryNode != "" {
		t.Fatalf("restore pause of a removed broker: %+v %v", loaded, err)
	}
	if again := turnOn(); again.DiscoveryNode == first.DiscoveryNode {
		t.Fatalf("a broker saved again after restore reused the identifier %q", again.DiscoveryNode)
	}

	on, err := db.LoadMQTTSetting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", []string{"controller", "router_1_0a0b0c0d0a0b0c0d"}); err != nil {
		t.Fatal(err)
	}
	before := audits(MQTTDiscoveryDisabledEvent)
	if err := db.PausePortableRestoreMQTT(ctx); err != nil {
		t.Fatal(err)
	}
	loaded, err := db.LoadMQTTSetting(ctx)
	if err != nil || loaded.Discovery || loaded.DiscoveryNode != "" || len(loaded.DiscoveryRetained) != 0 || loaded.Config == nil {
		t.Fatalf("after restore pause: %+v %v", loaded, err)
	}
	if n := audits(MQTTDiscoveryDisabledEvent); n != before+1 {
		t.Fatalf("restore pause discovery audits = %d, want %d", n, before+1)
	}
	if restarted := turnOn(); restarted.DiscoveryNode == "" || restarted.DiscoveryNode == on.DiscoveryNode {
		t.Fatalf("the restored copy reused the identifier %q", restarted.DiscoveryNode)
	}
}

// The offline recovery step for a filesystem copy turns publishing and
// discovery off, each with an audit row, and empties the discovery
// identifier and record: once turned on again the copy neither announces
// under the original's identifiers nor clears the original's devices.
func TestMQTTOfflinePauseResetsDiscovery(t *testing.T) {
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
	on, _, err := db.SetMQTTDiscovery(ctx, actorOf(owner), "hash-1", until, MQTTDiscoveryChange{Enabled: true, ExpectedRevision: saved.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", []string{"controller"}); err != nil {
		t.Fatal(err)
	}
	paused, err := pauseMQTTOffline(ctx, db.SQL())
	if err != nil || !paused {
		t.Fatalf("pause: %v %v", paused, err)
	}
	loaded, err := db.LoadMQTTSetting(ctx)
	if err != nil || loaded.Enabled || loaded.Discovery || loaded.DiscoveryNode != "" || len(loaded.DiscoveryRetained) != 0 ||
		loaded.DiscoveryRetainedPrefix != "" || loaded.Config == nil || loaded.Revision <= on.Revision {
		t.Fatalf("after offline pause: %+v %v", loaded, err)
	}
	var reason string
	if err := db.SQL().QueryRowContext(ctx, `SELECT json_extract(detail_json,'$.reason') FROM events WHERE event=?`,
		MQTTDiscoveryDisabledEvent).Scan(&reason); err != nil || reason != "offline_recovery" {
		t.Fatalf("discovery pause audit: %q %v", reason, err)
	}
	if again, err := pauseMQTTOffline(ctx, db.SQL()); err != nil || again {
		t.Fatalf("a second pause reported a change: %v %v", again, err)
	}
}

// Restore validation and the settings loader refuse the same malformed
// discovery columns, a removed broker's included, so a restored database
// never passes validation only to leave the settings unreadable.
func TestMQTTDiscoveryColumnsValidatedAlikeOnRestoreAndLoad(t *testing.T) {
	ctx := context.Background()
	for name, update := range map[string]string{
		"wildcard prefix":             `UPDATE controller_mqtt_config SET discovery_prefix='home/#'`,
		"removed broker, bad prefix":  `UPDATE controller_mqtt_config SET config_enc=NULL,enabled=0,discovery=0,discovery_retained_json='[]',discovery_prefix='a//b'`,
		"bad retained prefix":         `UPDATE controller_mqtt_config SET discovery_retained_prefix='x/+'`,
		"record without prefix":       `UPDATE controller_mqtt_config SET discovery_retained_prefix='',discovery_retained_json='["controller"]'`,
		"bad record key":              `UPDATE controller_mqtt_config SET discovery_retained_json='["router_1_zz"]'`,
		"numeric record":              `UPDATE controller_mqtt_config SET discovery_retained_json='[0,1]'`,
		"uppercase node":              `UPDATE controller_mqtt_config SET discovery_node='ABC'`,
		"removed broker, kept record": `UPDATE controller_mqtt_config SET config_enc=NULL,enabled=0,discovery=0`,
	} {
		t.Run(name, func(t *testing.T) {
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
			on, _, err := db.SetMQTTDiscovery(ctx, actorOf(owner), "hash-1", until, MQTTDiscoveryChange{Enabled: true, ExpectedRevision: saved.Revision})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SetMQTTDiscoveryRetained(ctx, on.Revision, "homeassistant", []string{"controller"}); err != nil {
				t.Fatal(err)
			}
			tx, err := db.SQL().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := validateRecoveryMQTT(ctx, tx, db); err != nil {
				t.Fatalf("valid row refused: %v", err)
			}
			if _, err := tx.ExecContext(ctx, update); err != nil {
				t.Fatal(err)
			}
			if err := validateRecoveryMQTT(ctx, tx, db); err == nil {
				t.Fatal("restore validation passed")
			}
			if _, err := db.mqttSettingOn(ctx, tx); err == nil {
				t.Fatal("the loader read it")
			}
		})
	}
}
