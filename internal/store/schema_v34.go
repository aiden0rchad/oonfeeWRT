package store

import (
	"context"
	"fmt"
)

// mcpSettingsTableSQL is migration 34, part one: the owner's assistant-access
// setting (D29). One row, written only by SetMCPAccess; no row means off, so
// a controller that never had the setting answers nothing on /mcp. The setting
// changes no router and reaches no device.
const mcpSettingsTableSQL = `CREATE TABLE IF NOT EXISTS mcp_settings (
 id INTEGER PRIMARY KEY CHECK (id=1),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
)`

// mcpTokensTableSQL is migration 34, part two: which API tokens are assistant
// tokens. A side table rather than a column on api_tokens, because the v27
// attestation pins that table's exact shape. An assistant token is accepted
// only on /mcp and never on /api/v1, and is created read only; revoking or
// purging the token row removes this row with it.
const mcpTokensTableSQL = `CREATE TABLE IF NOT EXISTS mcp_tokens (
 token_id INTEGER NOT NULL PRIMARY KEY REFERENCES api_tokens(id) ON DELETE CASCADE
) WITHOUT ROWID`

var mcpMigration = []string{mcpSettingsTableSQL, mcpTokensTableSQL}

func verifySchemaV34(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v34 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "mcp_settings", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "enabled", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyTableColumns(ctx, q, "mcp_tokens", []schemaColumn{
		{name: "token_id", typeName: "INTEGER", notNull: 1, primaryKey: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "mcp_settings", nil); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "mcp_tokens", []schemaForeignKey{{
		from: "token_id", table: "api_tokens", to: "id", onDelete: "CASCADE",
	}}); err != nil {
		return wrap(err)
	}
	for table, want := range map[string][]string{
		"mcp_settings": {"id=1", "enabled in (0,1)", "length(changed_by)<=64"},
		"mcp_tokens":   nil,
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
		`SELECT wr FROM pragma_table_list WHERE schema='main' AND name='mcp_tokens'`).Scan(&withoutRowid); err != nil {
		return wrap(fmt.Errorf("read mcp_tokens kind: %w", err))
	}
	if withoutRowid != 1 {
		return wrap(fmt.Errorf("mcp_tokens is not WITHOUT ROWID"))
	}
	// A trigger could mark a token as an assistant token behind the owner's
	// back, or turn the setting on.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name IN ('mcp_settings','mcp_tokens')`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect assistant-access triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("assistant-access tables have %d unexpected triggers", triggers))
	}
	return nil
}
