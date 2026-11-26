package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// Each change leaves one audit row naming the settings before and after and
// that no router changed; a no-op leaves none; an editor opened before
// another change, or on a device since replaced, saves nothing; an
// out-of-range speed is refused; deleting the device takes its settings.
func TestPortSettingIsAuditedRevisionedAndGoesWithTheDevice(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	dev := &Device{MAC: "02:00:00:00:29:01", Host: "192.0.2.29", Name: "switch"}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	speed := 100
	in := PortSettingInput{SpeedMbps: &speed, GhostOptOut: true}
	saved, changed, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan2", 0, in)
	if err != nil || !changed || saved.Revision != 1 || *saved.SpeedMbps != 100 || !saved.GhostOptOut || saved.ChangedBy != "owner" {
		t.Fatalf("save = %+v, %v, %v", saved, changed, err)
	}
	if _, changed, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan2", 1, in); err != nil || changed {
		t.Fatalf("no-op changed=%v err=%v", changed, err)
	}
	if cur, _, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan2", 0, PortSettingInput{}); !errors.Is(err, ErrPortSettingChanged) || cur.Revision != 1 {
		t.Fatalf("stale revision: %+v, %v", cur, err)
	}
	if _, _, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, "02:00:00:00:29:99", "lan2", 1, PortSettingInput{}); !errors.Is(err, ErrPortOrderDeviceReplaced) {
		t.Fatalf("replaced device: %v", err)
	}
	for _, bad := range []int{0, MaxPortSpeedMbps + 1} {
		if _, _, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan2", 1, PortSettingInput{SpeedMbps: &bad}); err == nil {
			t.Errorf("speed %d accepted", bad)
		}
	}
	// A reset keeps the row, so the revision never repeats.
	reset, changed, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan2", 1, PortSettingInput{})
	if err != nil || !changed || reset.Revision != 2 || reset.SpeedMbps != nil || reset.GhostOptOut {
		t.Fatalf("reset = %+v, %v, %v", reset, changed, err)
	}
	rows, err := db.sql.Query(`SELECT detail_json FROM events WHERE event=? ORDER BY id`, PortSettingEvent)
	if err != nil {
		t.Fatal(err)
	}
	var details []map[string]any
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatal(err)
		}
		details = append(details, d)
	}
	rows.Close()
	if len(details) != 2 || details[0]["router_changed"] != false || details[0]["port"] != "lan2" ||
		details[0]["from"].(map[string]any)["speed_mbps"] != nil || details[0]["to"].(map[string]any)["speed_mbps"] != float64(100) ||
		details[1]["from"].(map[string]any)["ghost_opt_out"] != true {
		t.Fatalf("audit = %v", details)
	}
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=?`, dev.ID); err != nil {
		t.Fatal(err)
	}
	if all, err := db.PortSettings(ctx, dev.ID); err != nil || len(all) != 0 {
		t.Fatalf("after delete = %v, %v", all, err)
	}
}

// The expect-empty clock starts when the owner turns it on; editing another
// setting keeps it, and turning it off clears it.
func TestExpectEmptySinceSurvivesUnrelatedEdits(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	dev := &Device{MAC: "02:00:00:00:29:02", Host: "192.0.2.30", Name: "switch"}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	on, _, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan1", 0, PortSettingInput{ExpectEmpty: true})
	if err != nil || on.ExpectEmptySince == nil {
		t.Fatalf("on = %+v, %v", on, err)
	}
	// Back-date it, as if turned on an hour ago.
	if _, err := db.SQL().ExecContext(ctx, `UPDATE device_port_setting SET expect_empty_since=expect_empty_since-3600`); err != nil {
		t.Fatal(err)
	}
	speed := 1000
	edited, _, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan1", 1, PortSettingInput{ExpectEmpty: true, SpeedMbps: &speed})
	if err != nil || edited.ExpectEmptySince == nil || *edited.ExpectEmptySince != *on.ExpectEmptySince-3600 {
		t.Fatalf("speed edit moved the expect-empty clock: %+v, %v", edited, err)
	}
	off, _, err := db.SetPortSetting(ctx, actorOf(owner), dev.ID, dev.MAC, "lan1", 2, PortSettingInput{SpeedMbps: &speed})
	if err != nil || off.ExpectEmptySince != nil {
		t.Fatalf("off = %+v, %v", off, err)
	}
}
