package store

import (
	"context"
	"fmt"
)

// adguardHistorySettingSQL is migration 37, part one: the owner's AdGuard
// Home history schedule (Phase 21, D32). One row, written by
// SetAdGuardHistory, by the poller's outcome record and by every save or
// removal of the AdGuard Home connection; no row means off, polling every
// hour once turned on, and revision 0. revision moves on every owner change
// and on every save or removal of the connection, so a poll, or an owner's
// form, opened under an older schedule or connection changes nothing.
// changed_at is NULL until the owner first changes the schedule. source_id is
// the connection's opaque SourceID that the stored hours were read from. The
// last_* columns describe the latest poll attempt, failed or not.
const adguardHistorySettingSQL = `CREATE TABLE IF NOT EXISTS adguard_history_setting (
 id INTEGER PRIMARY KEY CHECK (id=1),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 interval_s INTEGER NOT NULL CHECK (interval_s IN (900,3600,21600)),
 revision INTEGER NOT NULL CHECK (revision>=0),
 changed_at INTEGER,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 source_id TEXT CHECK (source_id IS NULL OR length(source_id)=32),
 last_attempt_at INTEGER,
 last_success_at INTEGER,
 last_outcome TEXT CHECK (last_outcome IS NULL OR last_outcome IN ('ok','unreachable','invalid','statistics_off','daily_only','no_server_time','deferred','clock_skew','window_too_short'))
)`

// adguardHistorySQL is migration 37, part two: completed hours of AdGuard
// Home's own per-hour statistics, aggregate counts only. hour is the start of
// the hour in unix seconds on AdGuard Home's clock. A row is the first
// reading of a completed hour and is never rewritten, differenced or adjusted.
// Nothing here can hold a domain name or a client: there is no text column.
// Retention.AdGuardHistory bounds it by age; the primary key bounds it to one
// row per hour.
const adguardHistorySQL = `CREATE TABLE IF NOT EXISTS adguard_history (
 hour INTEGER NOT NULL PRIMARY KEY CHECK (hour>0 AND hour%3600=0),
 queries INTEGER NOT NULL CHECK (queries>=0 AND queries<=9007199254740991),
 blocked INTEGER NOT NULL CHECK (blocked>=0 AND blocked<=queries),
 observed_at INTEGER NOT NULL
) WITHOUT ROWID`

var adguardHistoryMigration = []string{adguardHistorySettingSQL, adguardHistorySQL}

func verifySchemaV37(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v37 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "adguard_history_setting", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "enabled", typeName: "INTEGER", notNull: 1},
		{name: "interval_s", typeName: "INTEGER", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER"},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
		{name: "source_id", typeName: "TEXT"},
		{name: "last_attempt_at", typeName: "INTEGER"},
		{name: "last_success_at", typeName: "INTEGER"},
		{name: "last_outcome", typeName: "TEXT"},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyTableColumns(ctx, q, "adguard_history", []schemaColumn{
		{name: "hour", typeName: "INTEGER", notNull: 1, primaryKey: 1},
		{name: "queries", typeName: "INTEGER", notNull: 1},
		{name: "blocked", typeName: "INTEGER", notNull: 1},
		{name: "observed_at", typeName: "INTEGER", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	for _, table := range []string{"adguard_history_setting", "adguard_history"} {
		if err := verifyForeignKeys(ctx, q, table, nil); err != nil {
			return wrap(err)
		}
	}
	for table, want := range map[string][]string{
		"adguard_history_setting": {"id=1", "enabled in (0,1)", "interval_s in (900,3600,21600)", "revision>=0",
			"length(changed_by)<=64", "source_id is null or length(source_id)=32",
			"last_outcome is null or last_outcome in ('ok','unreachable','invalid','statistics_off','daily_only','no_server_time','deferred','clock_skew','window_too_short')"},
		"adguard_history": {"hour>0 and hour%3600=0", "queries>=0 and queries<=9007199254740991", "blocked>=0 and blocked<=queries"},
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
	var withoutRowid int
	if err := q.QueryRowContext(ctx,
		`SELECT wr FROM pragma_table_list WHERE schema='main' AND name='adguard_history'`).Scan(&withoutRowid); err != nil {
		return wrap(fmt.Errorf("read adguard_history kind: %w", err))
	}
	if withoutRowid != 1 {
		return wrap(fmt.Errorf("adguard_history is not WITHOUT ROWID"))
	}
	// A trigger could turn the schedule on behind the owner's back, or copy a
	// reading somewhere else.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name IN ('adguard_history_setting','adguard_history')`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect AdGuard history triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("AdGuard history tables have %d unexpected triggers", triggers))
	}
	return nil
}
