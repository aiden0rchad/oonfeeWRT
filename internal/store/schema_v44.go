package store

import (
	"context"
	"fmt"
	"strings"
)

// radioScanSecondarySideSQL is migration 44: which side of its primary a
// scanned 40 MHz network's second 20 MHz is on, from the HT operation element
// (1 above, 0 below). NULL is "not recorded", which is every row stored before
// this migration; such a network is still drawn centred and marked estimated.
// Controller-side only: nothing here is ever sent to a router. Keep in step
// with schema.sql.
const radioScanSecondarySideSQL = `ALTER TABLE radio_scan_bss ADD COLUMN secondary_above INTEGER
 CHECK (secondary_above IS NULL OR secondary_above IN (0,1))`

var radioScanSecondarySideMigration = []string{radioScanSecondarySideSQL}

func verifySchemaV44(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v44 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "radio_scan_bss", []schemaColumn{
		{name: "scan_id", typeName: "INTEGER", notNull: 1, primaryKey: 1},
		{name: "bssid", typeName: "TEXT", notNull: 1, primaryKey: 2},
		{name: "ssid", typeName: "TEXT", notNull: 1},
		{name: "mhz", typeName: "INTEGER", notNull: 1, primaryKey: 3},
		{name: "channel", typeName: "INTEGER", notNull: 1},
		{name: "signal", typeName: "INTEGER"},
		{name: "width", typeName: "INTEGER"},
		{name: "secondary_above", typeName: "INTEGER"},
	}); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='radio_scan_bss'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read radio_scan_bss definition: %w", err))
	}
	normalized := normalizeSchemaSQL(definition)
	checks, err := schemaCheckExpressions(normalized)
	want := []string{"secondary_above is null or secondary_above in (0,1)"}
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table radio_scan_bss has CHECK constraints %q, want %q", checks, want))
	}
	if !strings.Contains(normalized, "without rowid") {
		return wrap(fmt.Errorf("table radio_scan_bss is missing %q", "without rowid"))
	}
	return nil
}
