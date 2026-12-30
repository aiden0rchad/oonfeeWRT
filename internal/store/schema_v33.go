package store

import (
	"context"
	"fmt"
	"strings"
)

// topologyLayoutsTableSQL holds the one shared arrangement of the topology map
// per site and mode (migration v33, owner decision D28: shared per site, never
// per user). positions_json is the node-id -> {x,y} object the map draws, within
// the bounds of ui/src/screens/Topology.layout.ts. revision rises by one on
// every save; a save names the revision it was made from, so a second person
// saving over a layout they have not seen is refused instead of overwriting it.
// Appearance only: nothing here reaches a router. Keep in step with schema.sql.
const topologyLayoutsTableSQL = `CREATE TABLE IF NOT EXISTS topology_layouts (
  site_uuid TEXT NOT NULL,
  mode TEXT NOT NULL CHECK (mode IN ('current','history')),
  revision INTEGER NOT NULL CHECK (revision > 0),
  positions_json TEXT NOT NULL CHECK (json_valid(positions_json) AND length(positions_json) <= 1000000),
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL,
  PRIMARY KEY (site_uuid, mode)
) WITHOUT ROWID`

// topologyPinsTableSQL holds operator pins (migration v33): one statement per
// child node of where it connects, parent node and optional parent port. A pin
// is never an observation. It is not written into topology_edges, so history,
// alerts and reports keep only what routers reported; the current map merges
// it as evidence kind "manual" (internal/topology.ApplyPins). AUTOINCREMENT:
// an id is never reused, so a removal or link made from an old reading can
// never reach a later pin. Keep in step with schema.sql.
const topologyPinsTableSQL = `CREATE TABLE IF NOT EXISTS topology_pins (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  child_node TEXT NOT NULL,
  parent_node TEXT NOT NULL,
  parent_port TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL,
  CHECK (child_node <> parent_node)
)`

var topologyPinMigration = []string{
	topologyLayoutsTableSQL,
	topologyPinsTableSQL,
	`CREATE UNIQUE INDEX IF NOT EXISTS topology_pins_child ON topology_pins(child_node)`,
}

func verifySchemaV33(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v33 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "topology_layouts", []schemaColumn{
		{name: "site_uuid", typeName: "TEXT", notNull: 1, primaryKey: 1},
		{name: "mode", typeName: "TEXT", notNull: 1, primaryKey: 2},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "positions_json", typeName: "TEXT", notNull: 1},
		{name: "updated_at", typeName: "INTEGER", notNull: 1},
		{name: "updated_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyTableColumns(ctx, q, "topology_pins", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "child_node", typeName: "TEXT", notNull: 1},
		{name: "parent_node", typeName: "TEXT", notNull: 1},
		{name: "parent_port", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("''")},
		{name: "created_at", typeName: "INTEGER", notNull: 1},
		{name: "created_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	for _, table := range []string{"topology_layouts", "topology_pins"} {
		if err := verifyForeignKeys(ctx, q, table, nil); err != nil {
			return wrap(err)
		}
	}
	if err := verifyIndex(ctx, q, "topology_pins", "topology_pins_child", []string{"child_node"}, 1, 0, ""); err != nil {
		return wrap(err)
	}
	for table, want := range map[string][]string{
		"topology_layouts": {"mode in ('current','history')", "revision > 0",
			"json_valid(positions_json) and length(positions_json) <= 1000000"},
		"topology_pins": {"child_node <> parent_node"},
	} {
		var definition string
		if err := q.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&definition); err != nil {
			return wrap(fmt.Errorf("read %s definition: %w", table, err))
		}
		normalized := normalizeSchemaSQL(definition)
		checks, err := schemaCheckExpressions(normalized)
		if err != nil || !equalSchemaStrings(checks, want) {
			return wrap(fmt.Errorf("table %s has CHECK constraints %q, want %q", table, checks, want))
		}
		if table == "topology_pins" && !strings.Contains(normalized, "id integer primary key autoincrement") {
			return wrap(fmt.Errorf("topology_pins.id is not AUTOINCREMENT, so a removed pin's id could be reused"))
		}
	}
	// SQLite's own word on the table, as v29 reads it for rollup_5m.
	var withoutRowid int
	if err := q.QueryRowContext(ctx,
		`SELECT wr FROM pragma_table_list WHERE schema='main' AND name='topology_layouts'`).Scan(&withoutRowid); err != nil {
		return wrap(fmt.Errorf("read topology_layouts kind: %w", err))
	}
	if withoutRowid != 1 {
		return wrap(fmt.Errorf("topology_layouts is not WITHOUT ROWID"))
	}
	return nil
}
