package store

import (
	"context"
	"path/filepath"
	"testing"
)

// v25 databases gain an unpaused paused_at column without touching any device,
// and a pause keeps its original time across a repeat and a reopen.
func TestSchema26AddsPauseAndKeepsItAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v25.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	adopted := int64(1)
	dev := &Device{MAC: "aa:bb:cc:00:26:01", Host: "192.0.2.26", Name: "kept", AdoptedAt: &adopted, PollInterval: 0}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `
ALTER TABLE devices DROP COLUMN discovery_token;
ALTER TABLE devices DROP COLUMN paused_at;
UPDATE schema_version SET version=25 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v25: %v", err)
	}
	got, err := db.DeviceByID(ctx, dev.ID)
	if err != nil || got.Paused() || got.Name != "kept" || !got.Adopted() {
		t.Fatalf("migrated device=%+v err=%v", got, err)
	}
	first, second := int64(1000), int64(2000)
	if changed, err := db.SetDevicePaused(ctx, dev.ID, &first); err != nil || !changed {
		t.Fatalf("pause: changed=%v err=%v", changed, err)
	}
	if changed, err := db.SetDevicePaused(ctx, dev.ID, &second); err != nil || changed {
		t.Fatalf("repeat pause: changed=%v err=%v", changed, err)
	}
	if _, err := db.SetDevicePaused(ctx, 9999, &first); err != ErrNotFound {
		t.Fatalf("missing device: %v", err)
	}
	// A full upsert, as adoption and re-probes do, must not clear the pause.
	got.Name = "renamed"
	if err := db.UpsertDevice(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	got, err = db.DeviceByID(ctx, dev.ID)
	if err != nil || got.PausedAt == nil || *got.PausedAt != first {
		t.Fatalf("pause after reopen=%v err=%v, want %d", got.PausedAt, err, first)
	}
	if changed, err := db.SetDevicePaused(ctx, dev.ID, nil); err != nil || !changed {
		t.Fatalf("resume: changed=%v err=%v", changed, err)
	}
	if got, _ = db.DeviceByID(ctx, dev.ID); got.Paused() {
		t.Fatal("resume left the device paused")
	}
}
