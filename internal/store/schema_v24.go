package store

import (
	"context"
	"fmt"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
)

func verifySchemaV24(ctx context.Context, q schemaInspector) error {
	if err := verifyTableColumns(ctx, q, "controller_alert_state", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "state_json", typeName: "BLOB", notNull: 1},
	}); err != nil {
		return fmt.Errorf("store: schema v24 attestation: %w", err)
	}
	var definition string
	if err := q.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='controller_alert_state'`).Scan(&definition); err != nil {
		return err
	}
	// The bound was 2097152 until schema 31 raised it to alerts.MaxStateBytes.
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, []string{"id=1", fmt.Sprintf("length(state_json)<=%d", alerts.MaxStateBytes)}) {
		return fmt.Errorf("store: schema v24 attestation: alert state bounds are missing")
	}
	return nil
}
