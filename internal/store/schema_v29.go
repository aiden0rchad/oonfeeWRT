package store

import (
	"context"
	"fmt"
)

// pollGenerationTableSQL holds the one counter a controller process draws
// its poll identities under. Keep in step with schema.sql.
const pollGenerationTableSQL = `CREATE TABLE IF NOT EXISTS poll_generation (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  generation INTEGER NOT NULL CHECK (generation > 0)
)`

// rollupPollMigration gives each five-minute rollup the span of poll
// identities that wrote it (telemetry.Rollup.PollFirst/PollLast), and the
// controller a durable generation those identities are drawn under, one per
// process start. Rows of one window can come from different flushes (a poll
// observed after its window was flushed, a clock step back, a restart inside
// a window); because every process's identities lie above every earlier
// one's, two flushes' spans never overlap, and WriteRollups merges a later
// flush into the row rather than replacing it. Existing rows keep NULL:
// nobody recorded which polls wrote them. Hourly rows fold several flushes
// and get no span.
var rollupPollMigration = []string{
	`ALTER TABLE rollup_5m ADD COLUMN poll_first INTEGER`,
	`ALTER TABLE rollup_5m ADD COLUMN poll_last INTEGER`,
	pollGenerationTableSQL,
}

func verifySchemaV29(ctx context.Context, q schemaInspector) error {
	if err := verifyTableColumns(ctx, q, "rollup_5m", []schemaColumn{
		{name: "series_id", typeName: "INTEGER", notNull: 1, primaryKey: 1},
		{name: "ts", typeName: "INTEGER", notNull: 1, primaryKey: 2},
		{name: "avg", typeName: "REAL"},
		{name: "min", typeName: "REAL"},
		{name: "max", typeName: "REAL"},
		{name: "cnt", typeName: "INTEGER", notNull: 1},
		{name: "poll_first", typeName: "INTEGER"},
		{name: "poll_last", typeName: "INTEGER"},
	}); err != nil {
		return fmt.Errorf("store: schema v29 attestation: %w", err)
	}
	// Retention and the hourly fold scan by time; without the index each
	// maintenance tick reads the whole table.
	if err := verifyIndex(ctx, q, "rollup_5m", "rollup_5m_ts", []string{"ts"}, 0, 0, ""); err != nil {
		return fmt.Errorf("store: schema v29 attestation: %w", err)
	}
	if err := verifyTableColumns(ctx, q, "poll_generation", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "generation", typeName: "INTEGER", notNull: 1},
	}); err != nil {
		return fmt.Errorf("store: schema v29 attestation: %w", err)
	}
	// SQLite's own word on the table, not the text of its definition, which a
	// constraint named "without rowid" would also match.
	var withoutRowid int
	if err := q.QueryRowContext(ctx,
		`SELECT wr FROM pragma_table_list WHERE schema='main' AND name='rollup_5m'`).Scan(&withoutRowid); err != nil {
		return fmt.Errorf("store: schema v29 attestation: read rollup_5m kind: %w", err)
	}
	if withoutRowid != 1 {
		return fmt.Errorf("store: schema v29 attestation: rollup_5m is not WITHOUT ROWID")
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='poll_generation'`).Scan(&definition); err != nil {
		return fmt.Errorf("store: schema v29 attestation: read poll_generation definition: %w", err)
	}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, []string{"id = 1", "generation > 0"}) {
		return fmt.Errorf("store: schema v29 attestation: poll_generation lacks its one-row and positive checks")
	}
	return nil
}

// NextPollGeneration starts a new poll generation and returns it. The
// daemon calls it once per start, before anything is polled, and gives it
// to telemetry.Store.SetPollGeneration; each generation's identities lie
// above every earlier one's. Read-only tools never call it.
func (db *DB) NextPollGeneration(ctx context.Context) (int64, error) {
	var generation int64
	if err := db.sql.QueryRowContext(ctx,
		`INSERT INTO poll_generation (id, generation) VALUES (1, 1)
		 ON CONFLICT(id) DO UPDATE SET generation = generation + 1
		 RETURNING generation`).Scan(&generation); err != nil {
		return 0, fmt.Errorf("store: next poll generation: %w", err)
	}
	return generation, nil
}
