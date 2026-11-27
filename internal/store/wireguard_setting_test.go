package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// A peer's stale threshold is off until an owner sets one; each change leaves
// one audit row with the threshold before and after and no router changed; a
// no-op leaves none; an editor opened before another change, or on a device
// since replaced, saves nothing; a key that is not wg's public-key form or a
// threshold out of range is refused; turning it off keeps the row.
func TestWireGuardPeerThresholdIsOptInAuditedAndRevisioned(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	dev := &Device{MAC: "02:00:00:00:33:01", Host: "192.0.2.33", Name: "gw"}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	peer := WireGuardPeerKey{Interface: "wg0", PublicKey: "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA="}
	if all, err := db.WireGuardPeerSettings(ctx, dev.ID); err != nil || len(all) != 0 {
		t.Fatalf("default = %v, %v; want no threshold", all, err)
	}
	thirty := 30
	saved, changed, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, dev.MAC, peer, 0, &thirty)
	if err != nil || !changed || saved.Revision != 1 || *saved.StaleAfterMin != 30 || saved.ChangedBy != "owner" {
		t.Fatalf("save = %+v, %v, %v", saved, changed, err)
	}
	if _, changed, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, dev.MAC, peer, 1, &thirty); err != nil || changed {
		t.Fatalf("no-op changed=%v err=%v", changed, err)
	}
	if cur, _, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, dev.MAC, peer, 0, nil); !errors.Is(err, ErrWireGuardPeerSettingChanged) || cur.Revision != 1 {
		t.Fatalf("stale revision: %+v, %v", cur, err)
	}
	if _, _, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, "02:00:00:00:33:99", peer, 1, nil); !errors.Is(err, ErrPortOrderDeviceReplaced) {
		t.Fatalf("replaced device: %v", err)
	}
	for _, bad := range []int{MinWireGuardStaleMin - 1, MaxWireGuardStaleMin + 1} {
		v := bad
		if _, _, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, dev.MAC, peer, 1, &v); err == nil {
			t.Errorf("%d min accepted", bad)
		}
	}
	for _, key := range []WireGuardPeerKey{
		{Interface: "wg0", PublicKey: "PRIVATE-KEY-SENTINEL"},
		{Interface: "wg0", PublicKey: "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqB="}, // non-canonical padding bits
		{Interface: "wg 0", PublicKey: peer.PublicKey},
	} {
		if _, _, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, dev.MAC, key, 0, &thirty); err == nil {
			t.Errorf("%+v accepted", key)
		}
	}
	if on, err := db.WireGuardPeerSettings(ctx, dev.ID); err != nil || on[peer].StaleAfterMin == nil || *on[peer].StaleAfterMin != 30 {
		t.Fatalf("on = %v, %v", on, err)
	}
	off, changed, err := db.SetWireGuardPeerSetting(ctx, actorOf(owner), dev.ID, dev.MAC, peer, 1, nil)
	if err != nil || !changed || off.Revision != 2 || off.StaleAfterMin != nil {
		t.Fatalf("off = %+v, %v, %v", off, changed, err)
	}
	if on, err := db.WireGuardPeerSettings(ctx, dev.ID); err != nil || on[peer].StaleAfterMin != nil || on[peer].Revision != 2 {
		t.Fatalf("a threshold turned off still counts: %v, %v", on, err)
	}
	rows, err := db.sql.Query(`SELECT detail_json FROM events WHERE event=? ORDER BY id`, WireGuardPeerSettingEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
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
	if len(details) != 2 {
		t.Fatalf("audit rows = %d, want 2", len(details))
	}
	first, second := details[0], details[1]
	if first["from"].(map[string]any)["stale_after_min"] != nil || first["to"].(map[string]any)["stale_after_min"] != 30.0 ||
		first["router_changed"] != false || first["public_key"] != peer.PublicKey {
		t.Errorf("first audit = %v", first)
	}
	if second["to"].(map[string]any)["stale_after_min"] != nil {
		t.Errorf("second audit = %v", second)
	}
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=?`, dev.ID); err != nil {
		t.Fatal(err)
	}
	if all, err := db.WireGuardPeerSettings(ctx, dev.ID); err != nil || len(all) != 0 {
		t.Fatalf("settings outlived the device: %v, %v", all, err)
	}
}
