package store

import (
	"context"
	"fmt"
)

// speedTestProviderSQL is migration 38: the owner's speed-test provider
// (Phase 23, D33). One row, written only by SetSpeedTestProvider; no row
// means Cloudflare, revision 0, so nothing changes for a controller whose
// owner never chooses. server_url is the owner's LibreSpeed server, set
// exactly when that is the provider, in speedtest.NormalizeServerURL's form;
// the store checks the form again on every read. revision moves on every
// change, so a form opened before another owner's change saves nothing.
const speedTestProviderSQL = `CREATE TABLE IF NOT EXISTS speed_test_provider (
 id INTEGER PRIMARY KEY CHECK (id=1),
 provider TEXT NOT NULL CHECK (provider IN ('cloudflare','librespeed')),
 server_url TEXT NOT NULL CHECK (length(server_url)<=256 AND (provider='librespeed')=(server_url<>'')),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
)`

var speedTestProviderMigration = []string{speedTestProviderSQL}

func verifySchemaV38(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v38 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "speed_test_provider", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "provider", typeName: "TEXT", notNull: 1},
		{name: "server_url", typeName: "TEXT", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "speed_test_provider", nil); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='speed_test_provider'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read speed_test_provider definition: %w", err))
	}
	want := []string{"id=1", "provider in ('cloudflare','librespeed')",
		"length(server_url)<=256 and (provider='librespeed')=(server_url<>'')", "revision>=1", "length(changed_by)<=64"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table speed_test_provider has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could change the provider behind the owner's back, so tests
	// would go somewhere the audit log never recorded.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='speed_test_provider'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect speed-test provider triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("speed_test_provider has %d unexpected triggers", triggers))
	}
	return nil
}
