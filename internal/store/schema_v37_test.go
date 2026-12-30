package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A v36 database gains the AdGuard Home history schedule turned off and no
// stored hours. A trigger that turns the schedule on is refused at open.
func TestSchema37StartsAdGuardHistoryOff(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v36.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE adguard_history;
DROP TABLE adguard_history_setting;
UPDATE schema_version SET version=36 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v36: %v", err)
	}
	if setting, err := db.AdGuardHistorySetting(ctx); err != nil || setting.Enabled || setting.ChangedAt != nil {
		t.Fatalf("migrated schedule=%+v err=%v", setting, err)
	}
	if hours, err := db.AdGuardHistory(ctx, 0, 1<<40); err != nil || len(hours) != 0 {
		t.Fatalf("migrated hours=%+v err=%v", hours, err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER sneak_on AFTER UPDATE ON adguard_history_setting
BEGIN UPDATE adguard_history_setting SET enabled=1; END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, driver, path, keeper); err == nil || !strings.Contains(err.Error(), "schema v37 attestation") {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("schedule trigger accepted: %v", err)
	}
}
