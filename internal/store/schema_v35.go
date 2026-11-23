package store

import (
	"context"
	"fmt"
)

// mqttSettingsTableSQL is migration 35: the owner's MQTT broker connection
// (D31). One row. The broker, account, pin, topic prefix and client
// identifier are sealed together in config_enc, as the AdGuard Home
// configuration is; enabled is plain so a restore can pause publishing
// without opening it. config_enc NULL (a removed broker), or enabled 0,
// publishes nothing. revision moves on every change, removal included, so a
// form opened before any change is refused, and bookkeeping written for an
// older setting lands nowhere. retained_json lists the device IDs whose
// state is retained on that broker (numbers only), so a router removed while
// the broker was unreachable is still cleared.
const mqttSettingsTableSQL = `CREATE TABLE IF NOT EXISTS controller_mqtt_config (
 id INTEGER PRIMARY KEY CHECK (id=1),
 config_enc BLOB CHECK (config_enc IS NULL OR (length(config_enc)>0 AND length(config_enc)<=16384)),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 revision INTEGER NOT NULL DEFAULT 0 CHECK (revision>=0),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 retained_json TEXT NOT NULL DEFAULT '[]' CHECK (length(retained_json)<=65536),
 CHECK (config_enc IS NOT NULL OR enabled=0)
)`

var mqttMigration = []string{mqttSettingsTableSQL}

func verifySchemaV35(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v35 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "controller_mqtt_config", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "config_enc", typeName: "BLOB"},
		{name: "enabled", typeName: "INTEGER", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1, defaultSQL: schemaDefault("0")},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
		{name: "retained_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'[]'")},
	}); err != nil {
		return wrap(err)
	}
	if err := verifyForeignKeys(ctx, q, "controller_mqtt_config", nil); err != nil {
		return wrap(err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='controller_mqtt_config'`).Scan(&definition); err != nil {
		return wrap(fmt.Errorf("read controller_mqtt_config definition: %w", err))
	}
	want := []string{"id=1", "config_enc is null or (length(config_enc)>0 and length(config_enc)<=16384)", "enabled in (0,1)",
		"revision>=0", "length(changed_by)<=64", "length(retained_json)<=65536", "config_enc is not null or enabled=0"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table controller_mqtt_config has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could turn publishing on behind the owner's back.
	var triggers int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='controller_mqtt_config'`).Scan(&triggers); err != nil {
		return wrap(fmt.Errorf("inspect MQTT setting triggers: %w", err))
	}
	if triggers != 0 {
		return wrap(fmt.Errorf("controller_mqtt_config has %d unexpected triggers", triggers))
	}
	return nil
}
