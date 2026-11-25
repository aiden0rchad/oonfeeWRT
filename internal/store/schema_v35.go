package store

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
