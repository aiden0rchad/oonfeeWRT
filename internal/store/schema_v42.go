package store

import (
	"context"
	"fmt"
)

// wireGuardPeerSettingSQL is migration 42: the owner's per-peer stale
// handshake threshold (Phase 33). stale_after_min is how old a peer's latest
// handshake may be before the WireGuard stale-handshake alert counts the peer
// stale; NULL is off, which is every peer's state until an owner opts it in:
// an idle peer handshakes only when it has traffic, so no default could tell
// idle from down. A controller-side setting: nothing here is ever sent to a
// router. No row means off, revision 0. Turning a threshold off keeps the
// row, so revisions never repeat. Only public keys are stored.
const wireGuardPeerSettingSQL = `CREATE TABLE IF NOT EXISTS wireguard_peer_setting (
 device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
 interface TEXT NOT NULL CHECK (length(interface) BETWEEN 1 AND 15),
 public_key TEXT NOT NULL CHECK (length(public_key)=44),
 stale_after_min INTEGER CHECK (stale_after_min IS NULL OR stale_after_min BETWEEN 5 AND 10080),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 PRIMARY KEY (device_id, interface, public_key)
)`

var wireGuardPeerSettingMigration = []string{wireGuardPeerSettingSQL}

func verifySchemaV42(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v42 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "wireguard_peer_setting", []schemaColumn{
		{name: "device_id", typeName: "INTEGER", notNull: 1, primaryKey: 1},
		{name: "interface", typeName: "TEXT", notNull: 1, primaryKey: 2},
		{name: "public_key", typeName: "TEXT", notNull: 1, primaryKey: 3},
		{name: "stale_after_min", typeName: "INTEGER"},
		{name: "revision", typeName: "INTEGER", notNull: 1},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "wireguard_peer_setting", []schemaForeignKey{
		{from: "device_id", table: "devices", to: "id", onDelete: "CASCADE"},
	}); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='wireguard_peer_setting'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read wireguard_peer_setting definition: %w", err))
	}
	want := []string{"length(interface) between 1 and 15", "length(public_key)=44",
		"stale_after_min is null or stale_after_min between 5 and 10080", "revision>=1", "length(changed_by)<=64"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table wireguard_peer_setting has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could change what an alert expects behind the audit log's back.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='wireguard_peer_setting'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect wireguard peer setting triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("wireguard_peer_setting has %d unexpected triggers", triggers))
	}
	return nil
}
