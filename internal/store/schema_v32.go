package store

import (
	"context"
	"fmt"
)

// associationReadersTableSQL holds each router log the controller has read
// (migration v32): its device, the controller time of its first read, whether
// it has ever carried a Wi-Fi association line, and when its device was
// removed. A row outlives its device, so removing a router never rewrites the
// history its log took part in, and a device ID used again gets a new row.
// Keep in step with schema.sql.
const associationReadersTableSQL = `CREATE TABLE IF NOT EXISTS association_readers (
  id INTEGER PRIMARY KEY,
  device_id INTEGER NOT NULL,
  since_ms INTEGER NOT NULL,
  wireless INTEGER NOT NULL DEFAULT 0 CHECK (wireless IN (0,1)),
  removed_ms INTEGER,
  CHECK (since_ms > 0 AND (removed_ms IS NULL OR removed_ms >= since_ms))
)`

// associationCoverageTableSQL holds the spans of controller time over which
// one router's log was read without a break (migration v32): a page that
// proved continuity with the last one extends the reader's newest span, a
// page after a ring gap, producer restart or clock step starts a new one, and
// an empty ring extends nothing. Time outside every span is a gap: no
// association there is known, present or absent. Keep in step with
// schema.sql.
const associationCoverageTableSQL = `CREATE TABLE IF NOT EXISTS association_coverage (
  id INTEGER PRIMARY KEY,
  reader_id INTEGER NOT NULL REFERENCES association_readers(id) ON DELETE CASCADE,
  start_ms INTEGER NOT NULL,
  end_ms INTEGER NOT NULL,
  CHECK (start_ms > 0 AND end_ms >= start_ms)
)`

// associationEventsTableSQL keeps hostapd connect, disconnect and roam
// transitions for 30 days, capped at 200,000 rows (owner decision D21), apart
// from the 24-hour router-log rows they came from. at_ms is the router's own
// log time; coverage_id names the span of the page that carried the row (its
// reader is the log that recorded it); from_reader_id is the log of the
// access point a roam left. Both outlive the devices, so a report reads the
// same after a router is removed or its ID is used again. Keep in step with
// schema.sql.
const associationEventsTableSQL = `CREATE TABLE IF NOT EXISTS association_events (
  id INTEGER PRIMARY KEY,
  at_ms INTEGER NOT NULL,
  ingested_at INTEGER NOT NULL,
  client_mac TEXT NOT NULL,
  action TEXT NOT NULL CHECK (action IN ('connect','disconnect','roam')),
  device_id INTEGER REFERENCES devices(id) ON DELETE SET NULL,
  iface TEXT NOT NULL DEFAULT '',
  from_device_id INTEGER REFERENCES devices(id) ON DELETE SET NULL,
  from_iface TEXT NOT NULL DEFAULT '',
  fast_transition INTEGER NOT NULL DEFAULT 0 CHECK (fast_transition IN (0,1)),
  coverage_id INTEGER REFERENCES association_coverage(id) ON DELETE SET NULL,
  from_reader_id INTEGER REFERENCES association_readers(id) ON DELETE SET NULL
)`

// associationRetentionTableSQL records how far retention has deleted
// association rows: the newest router time (a report reaching back to it is
// truncated, so up to that instant is a gap) and the newest controller time
// one of them was read (the roaming alert counts by it). Keep in step with
// schema.sql.
const associationRetentionTableSQL = `CREATE TABLE IF NOT EXISTS association_retention (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  pruned_through_ms INTEGER NOT NULL,
  pruned_ingested_through_ms INTEGER NOT NULL
)`

var associationHistoryMigration = []string{
	associationReadersTableSQL,
	// One current reader per device: a device ID used again starts a new one.
	`CREATE UNIQUE INDEX IF NOT EXISTS association_readers_current ON association_readers(device_id) WHERE removed_ms IS NULL`,
	associationCoverageTableSQL,
	`CREATE INDEX IF NOT EXISTS association_coverage_reader ON association_coverage(reader_id, end_ms)`,
	associationEventsTableSQL,
	`CREATE INDEX IF NOT EXISTS association_events_time ON association_events(at_ms, id)`,
	`CREATE INDEX IF NOT EXISTS association_events_client ON association_events(client_mac, at_ms)`,
	`CREATE INDEX IF NOT EXISTS association_events_device ON association_events(device_id, at_ms)`,
	// A span expiring sets its rows' coverage_id to NULL: without this index
	// each expired span scans the whole table.
	`CREATE INDEX IF NOT EXISTS association_events_coverage ON association_events(coverage_id)`,
	// The roaming alert counts roams by the controller time their page was read.
	`CREATE INDEX IF NOT EXISTS association_events_ingested ON association_events(ingested_at)`,
	associationRetentionTableSQL,
}

func verifySchemaV32(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v32 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "association_readers", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "device_id", typeName: "INTEGER", notNull: 1},
		{name: "since_ms", typeName: "INTEGER", notNull: 1},
		{name: "wireless", typeName: "INTEGER", notNull: 1, defaultSQL: schemaDefault("0")},
		{name: "removed_ms", typeName: "INTEGER"},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyTableColumns(ctx, q, "association_coverage", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "reader_id", typeName: "INTEGER", notNull: 1},
		{name: "start_ms", typeName: "INTEGER", notNull: 1},
		{name: "end_ms", typeName: "INTEGER", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyTableColumns(ctx, q, "association_events", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "at_ms", typeName: "INTEGER", notNull: 1},
		{name: "ingested_at", typeName: "INTEGER", notNull: 1},
		{name: "client_mac", typeName: "TEXT", notNull: 1},
		{name: "action", typeName: "TEXT", notNull: 1},
		{name: "device_id", typeName: "INTEGER"},
		{name: "iface", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("''")},
		{name: "from_device_id", typeName: "INTEGER"},
		{name: "from_iface", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("''")},
		{name: "fast_transition", typeName: "INTEGER", notNull: 1, defaultSQL: schemaDefault("0")},
		{name: "coverage_id", typeName: "INTEGER"},
		{name: "from_reader_id", typeName: "INTEGER"},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyTableColumns(ctx, q, "association_retention", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "pruned_through_ms", typeName: "INTEGER", notNull: 1},
		{name: "pruned_ingested_through_ms", typeName: "INTEGER", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "association_readers", nil); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "association_coverage", []schemaForeignKey{
		{from: "reader_id", table: "association_readers", to: "id", onDelete: "CASCADE"},
	}); err != nil {
		return wrap(err)
	}
	// PRAGMA foreign_key_list lists a table's keys last declared first.
	if err := verifyForeignKeys(ctx, q, "association_events", []schemaForeignKey{
		{from: "from_reader_id", table: "association_readers", to: "id", onDelete: "SET NULL"},
		{from: "coverage_id", table: "association_coverage", to: "id", onDelete: "SET NULL"},
		{from: "from_device_id", table: "devices", to: "id", onDelete: "SET NULL"},
		{from: "device_id", table: "devices", to: "id", onDelete: "SET NULL"},
	}); err != nil {
		return wrap(err)
	}
	for _, index := range []struct {
		table, name string
		columns     []string
	}{
		{"association_coverage", "association_coverage_reader", []string{"reader_id", "end_ms"}},
		{"association_events", "association_events_time", []string{"at_ms", "id"}},
		{"association_events", "association_events_client", []string{"client_mac", "at_ms"}},
		{"association_events", "association_events_device", []string{"device_id", "at_ms"}},
		{"association_events", "association_events_coverage", []string{"coverage_id"}},
		{"association_events", "association_events_ingested", []string{"ingested_at"}},
	} {
		if err := verifyIndex(ctx, q, index.table, index.name, index.columns, 0, 0, ""); err != nil {
			return wrap(err)
		}
	}
	if err := verifyIndex(ctx, q, "association_readers", "association_readers_current", []string{"device_id"},
		1, 1, "removed_ms IS NULL"); err != nil {
		return wrap(err)
	}
	for table, want := range map[string][]string{
		"association_readers":   {"wireless in (0,1)", "since_ms > 0 and (removed_ms is null or removed_ms >= since_ms)"},
		"association_coverage":  {"start_ms > 0 and end_ms >= start_ms"},
		"association_events":    {"action in ('connect','disconnect','roam')", "fast_transition in (0,1)"},
		"association_retention": {"id = 1"},
	} {
		var definition string
		if err := q.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&definition); err != nil {
			return wrap(fmt.Errorf("read %s definition: %w", table, err))
		}
		checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
		if err != nil || !equalSchemaStrings(checks, want) {
			return wrap(fmt.Errorf("table %s has CHECK constraints %q, want %q", table, checks, want))
		}
	}
	return nil
}
