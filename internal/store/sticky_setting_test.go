package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// Each change leaves one audit row with the values before and after; a no-op
// (including saving the default before any row exists) leaves none; a form
// opened before another change saves nothing; out-of-range values are
// refused; turning detection off keeps the row so revisions never repeat.
func TestStickyClientSettingIsAuditedAndRevisioned(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if cur, err := db.StickyClientSetting(ctx); err != nil || cur.RSSIDBm != nil || cur.Revision != 0 || cur.DwellMin != StickyDwellDefaultMin {
		t.Fatalf("default = %+v, %v", cur, err)
	}
	if _, changed, err := db.SetStickyClientSetting(ctx, actorOf(owner), 0, nil, StickyDwellDefaultMin); err != nil || changed {
		t.Fatalf("default no-op changed=%v err=%v", changed, err)
	}
	rssi := -75
	saved, changed, err := db.SetStickyClientSetting(ctx, actorOf(owner), 0, &rssi, 20)
	if err != nil || !changed || saved.Revision != 1 || *saved.RSSIDBm != -75 || saved.DwellMin != 20 || saved.ChangedBy != "owner" {
		t.Fatalf("save = %+v, %v, %v", saved, changed, err)
	}
	if cur, _, err := db.SetStickyClientSetting(ctx, actorOf(owner), 0, nil, 20); !errors.Is(err, ErrStickyClientSettingChanged) || cur.Revision != 1 {
		t.Fatalf("stale revision: %+v, %v", cur, err)
	}
	for _, bad := range []struct {
		rssi  int
		dwell int
	}{{-96, 20}, {-49, 20}, {-75, 0}, {-75, 245}, {-75, 22}} {
		v := bad.rssi
		if _, _, err := db.SetStickyClientSetting(ctx, actorOf(owner), 1, &v, bad.dwell); !errors.Is(err, ErrStickyClientSettingInvalid) {
			t.Errorf("%d dBm / %d min accepted: %v", bad.rssi, bad.dwell, err)
		}
	}
	off, changed, err := db.SetStickyClientSetting(ctx, actorOf(owner), 1, nil, 20)
	if err != nil || !changed || off.Revision != 2 || off.RSSIDBm != nil {
		t.Fatalf("off = %+v, %v, %v", off, changed, err)
	}
	rows, err := db.sql.Query(`SELECT detail_json FROM events WHERE event=? ORDER BY id`, StickyClientSettingEvent)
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
	if len(details) != 2 || details[0]["from_rssi_dbm"] != nil || details[0]["rssi_dbm"] != float64(-75) ||
		details[1]["from_rssi_dbm"] != float64(-75) || details[1]["rssi_dbm"] != nil || details[1]["router_changed"] != false {
		t.Fatalf("audit = %v", details)
	}
}

// The newest bucket's average is returned per series, not some other row's,
// and a series with nothing in the window is absent rather than zero.
func TestLatestStationSignalsTakesTheNewestBucket(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	ap := &Device{MAC: "02:00:00:00:31:01", Host: "192.0.2.31", Name: "ap"}
	if err := db.UpsertDevice(ctx, ap); err != nil {
		t.Fatal(err)
	}
	const base = int64(1_800_000_000) // seconds, aligned to five minutes
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: ap.ID, Kind: "sta_rssi", Key: "aa:bb:cc:00:00:01", TS: base, Avg: -60, Min: -60, Max: -60, Cnt: 3},
		{DeviceID: ap.ID, Kind: "sta_rssi", Key: "aa:bb:cc:00:00:01", TS: base + 600, Avg: -81, Min: -81, Max: -81, Cnt: 3},
		{DeviceID: ap.ID, Kind: "sta_rssi", Key: "aa:bb:cc:00:00:01", TS: base + 300, Avg: -70, Min: -70, Max: -70, Cnt: 3},
		{DeviceID: ap.ID, Kind: "sta_rssi", Key: "aa:bb:cc:00:00:02", TS: base - 7200, Avg: -50, Min: -50, Max: -50, Cnt: 3},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := db.LatestStationSignals(ctx, "sta_rssi", (base-3600)*1000, (base+900)*1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MAC != "aa:bb:cc:00:00:01" || got[0].TS != (base+600)*1000 || got[0].AvgDBm != -81 || got[0].Buckets != 3 {
		t.Fatalf("latest = %+v", got)
	}
}
