package store

import (
	"context"
	"fmt"
	"strings"
)

// wlanTableSQL is the wlans table from v28. AUTOINCREMENT keeps a deleted
// WLAN's id from being given to a new one: the sections a WLAN wrote are named
// by its id (oowrt_wlan<id>_<radio>) and stay on access points until an apply
// prunes them, so a reused id would file the old network's sections under the
// new one. It must match the wlans definition in schema.sql.
const wlanTableSQL = `CREATE TABLE wlans (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ssid TEXT NOT NULL,
  network_id INTEGER NOT NULL REFERENCES networks(id),
  group_id INTEGER NOT NULL REFERENCES ap_groups(id),
  bands TEXT NOT NULL DEFAULT '2g,5g',
  security_json TEXT NOT NULL,
  security_key_enc BLOB,
  roaming_json TEXT NOT NULL DEFAULT '{}',
  options_json TEXT NOT NULL DEFAULT '{}',
  enabled INTEGER NOT NULL DEFAULT 1
)`

const wlanColumns = `id, ssid, network_id, group_id, bands, security_json, security_key_enc, roaming_json, options_json, enabled`

// wlanIDMigration rebuilds wlans with AUTOINCREMENT, keeping every row and its
// id (a sealed passphrase is bound to its WLAN's id, and uplinks refer to it).
//
// It runs inside the migration transaction, where foreign_keys cannot be
// switched off, so the checks are deferred to COMMIT instead: dropping the old
// table counts the uplinks that refer to it, and putting the same ids back
// clears them. The rebuild is safe to repeat, and keeps a sequence an earlier
// run already set.
//
// The sequence starts above the highest id still named by a WLAN section in
// the ownership ledger as well as the highest id in the table: a WLAN deleted
// before this migration whose sections are still on an access point keeps its
// id to itself. A ledger id counts when it is a run of digits, leading zeros
// included, whose value leaves the next id a whole number the browser holds
// exactly (at most 2^53-2, so the next is at most 2^53-1): the API carries
// WLAN ids as JSON numbers, and two ids above that would be one number to the
// UI. This controller names sections only after WLANs it created, so a larger
// id is no section of its own; casting it would saturate the sequence besides.
var wlanIDMigration = []string{
	`PRAGMA defer_foreign_keys = ON`,
	`CREATE TABLE wlans_v28_rows AS SELECT ` + wlanColumns + ` FROM wlans`,
	`CREATE TABLE wlans_v28_seq AS SELECT COALESCE(MAX(seq), 0) AS seq FROM sqlite_sequence WHERE name = 'wlans'`,
	`DROP TABLE wlans`,
	wlanTableSQL,
	`INSERT INTO wlans (` + wlanColumns + `) SELECT ` + wlanColumns + ` FROM wlans_v28_rows ORDER BY id`,
	`INSERT INTO sqlite_sequence (name, seq) SELECT 'wlans', 0
	  WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'wlans')`,
	`UPDATE sqlite_sequence SET seq = MAX(seq,
	   (SELECT seq FROM wlans_v28_seq),
	   COALESCE((SELECT MAX(id) FROM wlans), 0),
	   COALESCE((SELECT MAX(CAST(trimmed AS INTEGER)) FROM (
	     SELECT ltrim(digits, '0') AS trimmed FROM (
	       SELECT substr(section, 11, instr(substr(section, 11), '_') - 1) AS digits
	         FROM owned_sections
	        WHERE config = 'wireless' AND substr(section, 1, 10) = 'oowrt_wlan')
	      WHERE digits <> '' AND digits NOT GLOB '*[^0-9]*')
	    WHERE length(trimmed) < 16 OR (length(trimmed) = 16 AND trimmed <= '9007199254740990')), 0))
	 WHERE name = 'wlans'`,
	`DROP TABLE wlans_v28_rows`,
	`DROP TABLE wlans_v28_seq`,
}

func verifySchemaV28(ctx context.Context, q schemaInspector) error {
	if err := verifyTableColumns(ctx, q, "wlans", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "ssid", typeName: "TEXT", notNull: 1},
		{name: "network_id", typeName: "INTEGER", notNull: 1},
		{name: "group_id", typeName: "INTEGER", notNull: 1},
		{name: "bands", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'2g,5g'")},
		{name: "security_json", typeName: "TEXT", notNull: 1},
		{name: "security_key_enc", typeName: "BLOB"},
		{name: "roaming_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'{}'")},
		{name: "options_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'{}'")},
		{name: "enabled", typeName: "INTEGER", notNull: 1, defaultSQL: schemaDefault("1")},
	}); err != nil {
		return fmt.Errorf("store: schema v28 attestation: %w", err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='wlans'`).Scan(&definition); err != nil {
		return fmt.Errorf("store: schema v28 attestation: read wlans definition: %w", err)
	}
	if !strings.Contains(normalizeSchemaSQL(definition), "autoincrement") {
		return fmt.Errorf("store: schema v28 attestation: wlans ids could be reused")
	}
	return nil
}
