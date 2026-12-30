package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// internetPlanTableSQL holds the owner's contracted internet plan: one row,
// download and upload in Mbit/s, either unset. Controller data only; nothing
// renders it to a router. Keep in step with schema.sql.
const internetPlanTableSQL = `CREATE TABLE IF NOT EXISTS internet_plan (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  download_mbps REAL CHECK (download_mbps IS NULL OR (download_mbps > 0 AND download_mbps <= 100000)),
  upload_mbps REAL CHECK (upload_mbps IS NULL OR (upload_mbps > 0 AND upload_mbps <= 100000)),
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
)`

// speedTestContractsTableSQL keeps, per speed test, the contracted plan in
// force when the test was created, so a result is always read against what
// was paid for then. plan_updated_at is that plan's revision: a plan changed
// and changed back has a new one, so an old result never counts as evidence
// for the plan in force again. A side table rather than new speed_tests
// columns: the v18 attestation pins that table's exact shape. Pruning a test
// deletes its row through the cascade. Keep in step with schema.sql.
const speedTestContractsTableSQL = `CREATE TABLE IF NOT EXISTS speed_test_contracts (
  job_id TEXT PRIMARY KEY REFERENCES speed_tests(id) ON DELETE CASCADE,
  download_mbps REAL CHECK (download_mbps IS NULL OR download_mbps > 0),
  upload_mbps REAL CHECK (upload_mbps IS NULL OR upload_mbps > 0),
  plan_updated_at INTEGER NOT NULL,
  CHECK (download_mbps IS NOT NULL OR upload_mbps IS NOT NULL)
) WITHOUT ROWID`

// speedTestAttemptsTableSQL numbers every speed test in the order it was
// created and keeps its measured finish. History, pruning and the below-plan
// alert read attempts newest first by seq, never by created_at, so a clock
// stepped back or two attempts in one millisecond cannot reorder them.
// measured_finished_at is the finish as the controller clock read it, never
// lifted: speed_tests.finished_at may not precede created_at (a v18 rule), so
// a clock stepped back during a test lifts that column, and the measured
// finish is the time shown and the time the alert ages the result from. A
// side table for the same reason as speed_test_contracts; every test has
// exactly one row, which the v30 attestation checks. Keep in step with
// schema.sql.
const speedTestAttemptsTableSQL = `CREATE TABLE IF NOT EXISTS speed_test_attempts (
  job_id TEXT PRIMARY KEY REFERENCES speed_tests(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL UNIQUE CHECK (seq > 0),
  measured_finished_at INTEGER
) WITHOUT ROWID`

// contractedPlanMigration adds the contracted plan, the per-test record of it
// and the attempt order; tests already stored are numbered in their created_at
// order and keep their recorded finish as the measured one. Speed-test
// retention itself (speedtest.MaxHistory) is enforced by the store on every
// write, so raising it needs no schema change.
var contractedPlanMigration = []string{internetPlanTableSQL, speedTestContractsTableSQL, speedTestAttemptsTableSQL,
	`INSERT OR IGNORE INTO speed_test_attempts (job_id,seq,measured_finished_at)
	 SELECT id, ROW_NUMBER() OVER (ORDER BY created_at,id), finished_at FROM speed_tests`}

func verifySchemaV30(ctx context.Context, q schemaInspector) error {
	if err := verifyTableColumns(ctx, q, "internet_plan", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "download_mbps", typeName: "REAL"},
		{name: "upload_mbps", typeName: "REAL"},
		{name: "updated_at", typeName: "INTEGER", notNull: 1},
		{name: "updated_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return fmt.Errorf("store: schema v30 attestation: %w", err)
	}
	if err := verifyTableColumns(ctx, q, "speed_test_contracts", []schemaColumn{
		// WITHOUT ROWID makes the primary key NOT NULL.
		{name: "job_id", typeName: "TEXT", notNull: 1, primaryKey: 1},
		{name: "download_mbps", typeName: "REAL"},
		{name: "upload_mbps", typeName: "REAL"},
		{name: "plan_updated_at", typeName: "INTEGER", notNull: 1},
	}); err != nil {
		return fmt.Errorf("store: schema v30 attestation: %w", err)
	}
	if err := verifyTableColumns(ctx, q, "speed_test_attempts", []schemaColumn{
		{name: "job_id", typeName: "TEXT", notNull: 1, primaryKey: 1},
		{name: "seq", typeName: "INTEGER", notNull: 1},
		{name: "measured_finished_at", typeName: "INTEGER"},
	}); err != nil {
		return fmt.Errorf("store: schema v30 attestation: %w", err)
	}
	for _, table := range []string{"speed_test_contracts", "speed_test_attempts"} {
		if err := verifyForeignKeys(ctx, q, table, []schemaForeignKey{
			{table: "speed_tests", from: "job_id", to: "id", onDelete: "CASCADE"},
		}); err != nil {
			return fmt.Errorf("store: schema v30 attestation: %w", err)
		}
	}
	for table, want := range map[string][]string{
		"internet_plan": {
			"id = 1",
			"download_mbps is null or (download_mbps > 0 and download_mbps <= 100000)",
			"upload_mbps is null or (upload_mbps > 0 and upload_mbps <= 100000)",
		},
		"speed_test_contracts": {
			"download_mbps is null or download_mbps > 0",
			"upload_mbps is null or upload_mbps > 0",
			"download_mbps is not null or upload_mbps is not null",
		},
		"speed_test_attempts": {"seq > 0"},
	} {
		var definition string
		if err := q.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&definition); err != nil {
			return fmt.Errorf("store: schema v30 attestation: read %s definition: %w", table, err)
		}
		checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
		if err != nil || !equalSchemaStrings(checks, want) {
			return fmt.Errorf("store: schema v30 attestation: table %s has CHECK constraints %q, want %q",
				table, checks, want)
		}
	}
	return verifySpeedTestAttempts(ctx, q)
}

// verifySpeedTestAttempts fails closed unless the attempt order is whole:
// seq is declared unique, and every speed test has exactly one attempt row,
// with a measured finish once it is terminal. A missing row would let the
// newest attempt drop out of the order and an older result read as latest.
func verifySpeedTestAttempts(ctx context.Context, q schemaInspector) error {
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='speed_test_attempts'`).Scan(&definition); err != nil {
		return fmt.Errorf("store: schema v30 attestation: read speed_test_attempts definition: %w", err)
	}
	if !strings.Contains(normalizeSchemaSQL(definition), "seq integer not null unique") {
		return errors.New("store: schema v30 attestation: speed_test_attempts.seq is not declared unique")
	}
	var uncovered int
	if err := q.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM speed_tests s LEFT JOIN speed_test_attempts a ON a.job_id=s.id
  WHERE a.job_id IS NULL OR (s.state IN ('completed','failed') AND a.measured_finished_at IS NULL))
 + (SELECT COUNT(*) FROM speed_test_attempts a LEFT JOIN speed_tests s ON s.id=a.job_id WHERE s.id IS NULL)
 + (SELECT COUNT(*) - COUNT(DISTINCT seq) FROM speed_test_attempts)`).Scan(&uncovered); err != nil {
		return fmt.Errorf("store: schema v30 attestation: read speed-test attempt order: %w", err)
	}
	if uncovered != 0 {
		return errors.New("store: schema v30 attestation: the speed-test attempt order does not cover every test exactly once")
	}
	return nil
}
