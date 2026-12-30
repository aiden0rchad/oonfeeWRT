package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// A scan stored before v44 keeps its rows with no recorded side, and a scan
// stored after it keeps the side exactly, above and below.
func TestSchema44AddsSecondarySideAndKeepsOlderScansUnrecorded(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v43.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	device := addObservationDevice(t, db)
	scan := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"},
		StartedAt: 100, Status: model.RadioScanRunning}
	if err := db.CreateRadioScan(ctx, scan); err != nil {
		t.Fatal(err)
	}
	// Put the database back at v43: no side column, one old row.
	if _, err := db.SQL().ExecContext(ctx, `
INSERT INTO radio_scan_bss (scan_id,bssid,ssid,mhz,channel,width) VALUES (?, 'aa:bb:cc:dd:ee:01','old',2412,1,40);
ALTER TABLE radio_scan_bss DROP COLUMN secondary_above;
UPDATE schema_version SET version=43 WHERE version=(SELECT MAX(version) FROM schema_version)`, scan.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v43: %v", err)
	}
	defer db.Close()
	_, old, err := db.RadioScanByID(ctx, scan.ID)
	if err != nil || len(old) != 1 || old[0].SecondaryAbove != nil || old[0].Width == nil || *old[0].Width != 40 {
		t.Fatalf("migrated row=%+v err=%v, want the width kept and no side", old, err)
	}

	next := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"},
		StartedAt: 200, Status: model.RadioScanRunning}
	if err := db.CreateRadioScan(ctx, next); err != nil {
		t.Fatal(err)
	}
	width, yes, no := 40, true, false
	if err := db.FinishRadioScan(ctx, next.ID, model.RadioScanCompleted, 210, nil, []model.RadioScanBSS{
		{BSSID: "aa:bb:cc:dd:ee:02", MHz: 2412, Channel: 1, Width: &width, SecondaryAbove: &yes},
		{BSSID: "aa:bb:cc:dd:ee:03", MHz: 2462, Channel: 11, Width: &width, SecondaryAbove: &no},
		{BSSID: "aa:bb:cc:dd:ee:04", MHz: 2437, Channel: 6},
	}); err != nil {
		t.Fatal(err)
	}
	_, rows, err := db.RadioScanByID(ctx, next.ID)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	for _, row := range rows {
		switch row.Channel {
		case 1:
			if row.SecondaryAbove == nil || !*row.SecondaryAbove {
				t.Errorf("channel 1 side=%v, want above", row.SecondaryAbove)
			}
		case 11:
			if row.SecondaryAbove == nil || *row.SecondaryAbove {
				t.Errorf("channel 11 side=%v, want below", row.SecondaryAbove)
			}
		default:
			if row.SecondaryAbove != nil {
				t.Errorf("channel %d side=%v, want none", row.Channel, row.SecondaryAbove)
			}
		}
	}
	if _, err := db.SQL().ExecContext(ctx,
		`UPDATE radio_scan_bss SET secondary_above=2 WHERE scan_id=?`, next.ID); err == nil ||
		!strings.Contains(err.Error(), "CHECK") {
		t.Fatalf("a side other than 0 or 1 was accepted: %v", err)
	}
}
