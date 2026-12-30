package store

import (
	"context"
	"fmt"
)

// stickyClientSettingSQL is migration 41: the owner's sticky-client threshold
// (Phase 31). One row, written only by SetStickyClientSetting. rssi_dbm is
// the stored per-AP RSSI below which a client counts as weak, NULL while
// detection is off; dwell_min is how long it must stay below before it is
// flagged. A controller-side setting: nothing here is ever sent to a router.
// No row means off, revision 0. Turning detection off keeps the row, so
// revisions never repeat and a form opened before another owner's change
// saves nothing.
const stickyClientSettingSQL = `CREATE TABLE IF NOT EXISTS sticky_client_setting (
 id INTEGER PRIMARY KEY CHECK (id=1),
 rssi_dbm INTEGER CHECK (rssi_dbm IS NULL OR rssi_dbm BETWEEN -95 AND -50),
 dwell_min INTEGER NOT NULL CHECK (dwell_min BETWEEN 5 AND 240 AND dwell_min%5=0),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
)`

var stickyClientSettingMigration = []string{stickyClientSettingSQL}

func verifySchemaV41(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v41 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "sticky_client_setting", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "rssi_dbm", typeName: "INTEGER"},
		{name: "dwell_min", typeName: "INTEGER", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "sticky_client_setting", nil); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='sticky_client_setting'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read sticky_client_setting definition: %w", err))
	}
	want := []string{"id=1", "rssi_dbm is null or rssi_dbm between -95 and -50",
		"dwell_min between 5 and 240 and dwell_min%5=0", "revision>=1", "length(changed_by)<=64"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table sticky_client_setting has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could move the threshold behind the audit log's back.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='sticky_client_setting'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect sticky client setting triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("sticky_client_setting has %d unexpected triggers", triggers))
	}
	return nil
}
