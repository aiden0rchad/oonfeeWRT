package store

import (
	"context"
	"fmt"
)

// devicePortOrderSQL is migration 39: the owner's correction of the order a
// switch's ports are drawn in (Phase 28a). The controller draws ports in name
// order because no stock interface says where each connector sits; this row
// is the owner's statement of the real order. It is a controller-side
// presentation setting: nothing here is ever sent to a router. No row means
// name order. order_json is a JSON array of port keys, checked again on every
// read (validPortOrder). revision moves on every change, so an editor opened
// before another change saves nothing.
const devicePortOrderSQL = `CREATE TABLE IF NOT EXISTS device_port_order (
 device_id INTEGER PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
 order_json TEXT NOT NULL CHECK (length(order_json)<=8192),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
)`

var devicePortOrderMigration = []string{devicePortOrderSQL}

func verifySchemaV39(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v39 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "device_port_order", []schemaColumn{
		{name: "device_id", typeName: "INTEGER", primaryKey: 1},
		{name: "order_json", typeName: "TEXT", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "device_port_order", []schemaForeignKey{
		{from: "device_id", table: "devices", to: "id", onDelete: "CASCADE"},
	}); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='device_port_order'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read device_port_order definition: %w", err))
	}
	want := []string{"length(order_json)<=8192", "revision>=1", "length(changed_by)<=64"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table device_port_order has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could reorder the drawing behind the audit log's back.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='device_port_order'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect device port order triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("device_port_order has %d unexpected triggers", triggers))
	}
	return nil
}
