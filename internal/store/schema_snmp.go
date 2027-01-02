package store

import (
	"context"
	"fmt"
)

// snmpSchemaVersion is the migration that adds the SNMP table. It is the one
// place that numbers it: schemaVersion and the migrations map follow it. The
// release smoke tool's expectedSchema repeats the number on purpose.
const snmpSchemaVersion = 45

// snmpTargetsSQL is that migration: the owner's read-only SNMP targets.
// config_enc holds the name, address and community together, sealed with the
// target's id. Ids are never reused, so what was read from a removed target
// can never be taken for a later one. Keep in step with schema.sql.
const snmpTargetsSQL = `CREATE TABLE IF NOT EXISTS snmp_targets (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 config_enc BLOB NOT NULL CHECK (length(config_enc)>0 AND length(config_enc)<=16384),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
)`

var snmpMigration = []string{snmpTargetsSQL}

func verifySchemaSNMP(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v%d attestation: %w", snmpSchemaVersion, err) }
	for _, table := range []struct {
		name    string
		columns []schemaColumn
		keys    []schemaForeignKey
		checks  []string
		wr      int
	}{
		{name: "snmp_targets", columns: []schemaColumn{
			{name: "id", typeName: "INTEGER", primaryKey: 1},
			{name: "config_enc", typeName: "BLOB", notNull: 1},
			{name: "enabled", typeName: "INTEGER", notNull: 1},
			{name: "revision", typeName: "INTEGER", notNull: 1},
			{name: "changed_at", typeName: "INTEGER", notNull: 1},
			{name: "changed_by", typeName: "TEXT", notNull: 1},
		}, checks: []string{"length(config_enc)>0 and length(config_enc)<=16384", "enabled in (0,1)", "revision>=1", "length(changed_by)<=64"}},
	} {
		if err := verifyTableColumns(ctx, q, table.name, table.columns); err != nil {
			return wrap(err)
		}
		if err := verifyForeignKeys(ctx, q, table.name, table.keys); err != nil {
			return wrap(err)
		}
		var definition string
		if err := q.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table.name).Scan(&definition); err != nil {
			return wrap(fmt.Errorf("read %s definition: %w", table.name, err))
		}
		checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
		if err != nil || !equalSchemaStrings(checks, table.checks) {
			return wrap(fmt.Errorf("table %s has CHECK constraints %q, want %q", table.name, checks, table.checks))
		}
		var triggers int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name=?`, table.name).Scan(&triggers); err != nil {
			return wrap(fmt.Errorf("inspect %s triggers: %w", table.name, err))
		}
		if triggers != 0 {
			return wrap(fmt.Errorf("%s has %d unexpected triggers", table.name, triggers))
		}
		var withoutRowid int
		if err := q.QueryRowContext(ctx,
			`SELECT wr FROM pragma_table_list WHERE schema='main' AND name=?`, table.name).Scan(&withoutRowid); err != nil {
			return wrap(fmt.Errorf("read %s kind: %w", table.name, err))
		}
		if withoutRowid != table.wr {
			return wrap(fmt.Errorf("%s WITHOUT ROWID is %d, want %d", table.name, withoutRowid, table.wr))
		}
	}
	return nil
}
