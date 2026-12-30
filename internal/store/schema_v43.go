package store

import (
	"context"
	"fmt"
)

// rackLayoutSQL is migration 43: the site's physical rack drawing (Phase 39,
// owner decision D40). One row per site, keyed like topology_layouts, so every
// account sees the same rack. layout_json is the rack an operator entered: its
// name, its height in U, and each placed device's slot and height
// (RackLayout). None of it can be read from a router; it is drawn as entered,
// never as observed. NULL is "no rack entered": removing the rack keeps the
// row, so revisions never repeat and an editor opened before the removal saves
// nothing. Controller-side only: nothing here is ever sent to a router. Keep
// in step with schema.sql.
const rackLayoutSQL = `CREATE TABLE IF NOT EXISTS rack_layouts (
 site_uuid TEXT NOT NULL PRIMARY KEY,
 layout_json TEXT CHECK (layout_json IS NULL OR (json_valid(layout_json) AND length(layout_json)<=65536)),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
) WITHOUT ROWID`

var rackLayoutMigration = []string{rackLayoutSQL}

func verifySchemaV43(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v43 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "rack_layouts", []schemaColumn{
		{name: "site_uuid", typeName: "TEXT", notNull: 1, primaryKey: 1},
		{name: "layout_json", typeName: "TEXT"},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "rack_layouts", nil); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='rack_layouts'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read rack_layouts definition: %w", err))
	}
	want := []string{"layout_json is null or (json_valid(layout_json) and length(layout_json)<=65536)",
		"revision>=1", "length(changed_by)<=64"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table rack_layouts has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could rewrite what an operator entered behind the audit log's back.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='rack_layouts'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect rack_layouts triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("rack_layouts has %d unexpected triggers", triggers))
	}
	// Keyed by site like topology_layouts, and attested the same way (v33).
	var withoutRowid int
	if err := q.QueryRowContext(ctx,
		`SELECT wr FROM pragma_table_list WHERE schema='main' AND name='rack_layouts'`).Scan(&withoutRowid); err != nil {
		return wrap(fmt.Errorf("read rack_layouts kind: %w", err))
	}
	if withoutRowid != 1 {
		return wrap(fmt.Errorf("rack_layouts is not WITHOUT ROWID"))
	}
	return nil
}
