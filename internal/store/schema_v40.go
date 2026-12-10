package store

import (
	"context"
	"fmt"
)

// devicePortSettingSQL is migration 40: the owner's per-port statements the
// port alerts read (Phase 29, D35). speed_mbps overrides the expected speed,
// which is otherwise the highest the port negotiated in the last seven days;
// expect_empty says nothing should be connected to the port, so a MAC
// learned on it is a ghost; ghost_opt_out leaves the port out of ghost
// rules. Controller-side settings: nothing here is ever sent to a router.
// No row means no override, not expected empty and not opted out. A reset
// keeps the row with every setting cleared, so revisions never repeat.
// expect_empty_since is when expect_empty last became true, kept across
// unrelated edits: a ghost on an expected-empty port is judged from it.
const devicePortSettingSQL = `CREATE TABLE IF NOT EXISTS device_port_setting (
 device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
 port_key TEXT NOT NULL CHECK (length(port_key) BETWEEN 1 AND 19),
 speed_mbps INTEGER CHECK (speed_mbps IS NULL OR speed_mbps BETWEEN 1 AND 400000),
 expect_empty INTEGER NOT NULL CHECK (expect_empty IN (0,1)),
 expect_empty_since INTEGER CHECK ((expect_empty=1) = (expect_empty_since IS NOT NULL)),
 ghost_opt_out INTEGER NOT NULL CHECK (ghost_opt_out IN (0,1)),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 PRIMARY KEY (device_id, port_key)
)`

var devicePortSettingMigration = []string{devicePortSettingSQL}

func verifySchemaV40(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v40 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "device_port_setting", []schemaColumn{
		{name: "device_id", typeName: "INTEGER", notNull: 1, primaryKey: 1},
		{name: "port_key", typeName: "TEXT", notNull: 1, primaryKey: 2},
		{name: "speed_mbps", typeName: "INTEGER"},
		{name: "expect_empty", typeName: "INTEGER", notNull: 1},
		{name: "expect_empty_since", typeName: "INTEGER"},
		{name: "ghost_opt_out", typeName: "INTEGER", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "device_port_setting", []schemaForeignKey{
		{from: "device_id", table: "devices", to: "id", onDelete: "CASCADE"},
	}); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='device_port_setting'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read device_port_setting definition: %w", err))
	}
	want := []string{"length(port_key) between 1 and 19", "speed_mbps is null or speed_mbps between 1 and 400000",
		"expect_empty in (0,1)", "(expect_empty=1) = (expect_empty_since is not null)", "ghost_opt_out in (0,1)",
		"revision>=1", "length(changed_by)<=64"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table device_port_setting has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could change what an alert expects behind the audit log's back.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='device_port_setting'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect device port setting triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("device_port_setting has %d unexpected triggers", triggers))
	}
	return nil
}
