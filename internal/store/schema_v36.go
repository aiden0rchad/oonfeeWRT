package store

import (
	"context"
	"fmt"
)

// mqttDiscoveryMigration is migration 36: Home Assistant discovery (Phase 20,
// D31), its own switch beside MQTT publishing and off by default.
// discovery can be 1 only while a broker is saved. discovery_prefix is the
// first topic level Home Assistant listens on for discovery messages.
// discovery_node is this controller's part of every discovery identifier:
// random, made the first time discovery is turned on and kept across broker
// edits, renames and turning discovery off, so Home Assistant sees the same
// devices; a portable restore empties it, so a copy never takes over the
// original's entities. discovery_retained_json lists the discovery keys (the
// controller's, and router_<id>_<token> for one adoption of a router) whose
// discovery message is retained on the broker under
// discovery_retained_prefix, so they are cleared after an un-adopt, a prefix
// change, or discovery turned off, even across a restart. Its bound fits the
// controller and 4,096 routers with the longest IDs. The table is rebuilt
// rather than altered because migration 35's bound on retained_json (65,536)
// does not fit 4,096 router IDs of the longest length; SQLite cannot change a
// column's CHECK in place. It has one row and nothing refers to it.
//
// devices.discovery_token tells one adoption of a router from another:
// random, written with every adoption and never derived from the router's
// number or adoption time, so a router given a removed router's number in the
// same second still gets its own identifiers. Routers already adopted get one
// here. Keep in step with schema.sql.
var mqttDiscoveryMigration = []string{
	`CREATE TABLE controller_mqtt_config_v36 (
 id INTEGER PRIMARY KEY CHECK (id=1),
 config_enc BLOB CHECK (config_enc IS NULL OR (length(config_enc)>0 AND length(config_enc)<=16384)),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 revision INTEGER NOT NULL DEFAULT 0 CHECK (revision>=0),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 retained_json TEXT NOT NULL DEFAULT '[]' CHECK (length(retained_json)<=131072),
 discovery INTEGER NOT NULL DEFAULT 0 CHECK (discovery IN (0,1) AND (discovery=0 OR config_enc IS NOT NULL)),
 discovery_prefix TEXT NOT NULL DEFAULT 'homeassistant' CHECK (length(discovery_prefix)>=1 AND length(discovery_prefix)<=64),
 discovery_node TEXT NOT NULL DEFAULT '' CHECK (length(discovery_node)<=32),
 discovery_retained_prefix TEXT NOT NULL DEFAULT '' CHECK (length(discovery_retained_prefix)<=64),
 discovery_retained_json TEXT NOT NULL DEFAULT '[]' CHECK (length(discovery_retained_json)<=262144),
 CHECK (config_enc IS NOT NULL OR enabled=0)
)`,
	`INSERT INTO controller_mqtt_config_v36 (id, config_enc, enabled, revision, changed_at, changed_by, retained_json)
SELECT id, config_enc, enabled, revision, changed_at, changed_by, retained_json FROM controller_mqtt_config`,
	`DROP TABLE controller_mqtt_config`,
	`ALTER TABLE controller_mqtt_config_v36 RENAME TO controller_mqtt_config`,
	`ALTER TABLE devices ADD COLUMN discovery_token TEXT CHECK (discovery_token IS NULL OR (length(discovery_token)=16 AND discovery_token NOT GLOB '*[^0-9a-f]*'))`,
	`UPDATE devices SET discovery_token=lower(hex(randomblob(8))) WHERE adopted_at IS NOT NULL`,
}

// verifySchemaV36 attests controller_mqtt_config as migrations 35 and 36
// leave it; the table has no other owner.
func verifySchemaV36(ctx context.Context, q schemaInspector) error {
	wrap := func(err error) error { return fmt.Errorf("store: schema v36 attestation: %w", err) }
	if err := verifyTableColumns(ctx, q, "controller_mqtt_config", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "config_enc", typeName: "BLOB"},
		{name: "enabled", typeName: "INTEGER", notNull: 1},
		{name: "revision", typeName: "INTEGER", notNull: 1, defaultSQL: schemaDefault("0")},
		{name: "changed_at", typeName: "INTEGER", notNull: 1},
		{name: "changed_by", typeName: "TEXT", notNull: 1},
		{name: "retained_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'[]'")},
		{name: "discovery", typeName: "INTEGER", notNull: 1, defaultSQL: schemaDefault("0")},
		{name: "discovery_prefix", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'homeassistant'")},
		{name: "discovery_node", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("''")},
		{name: "discovery_retained_prefix", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("''")},
		{name: "discovery_retained_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'[]'")},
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
		"revision>=0", "length(changed_by)<=64", "length(retained_json)<=131072",
		"discovery in (0,1) and (discovery=0 or config_enc is not null)",
		"length(discovery_prefix)>=1 and length(discovery_prefix)<=64", "length(discovery_node)<=32",
		"length(discovery_retained_prefix)<=64", "length(discovery_retained_json)<=262144",
		"config_enc is not null or enabled=0"}
	checks, err := schemaCheckExpressions(normalizeSchemaSQL(definition))
	if err != nil || !equalSchemaStrings(checks, want) {
		return wrap(fmt.Errorf("table controller_mqtt_config has CHECK constraints %q, want %q", checks, want))
	}
	// A trigger could turn publishing or discovery on behind the owner's back.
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
