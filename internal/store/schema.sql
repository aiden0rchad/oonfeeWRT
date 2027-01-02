-- oonfeeWRT controller schema. This executable baseline, the versioned
-- migrations, and their attestations are authoritative. The schema overview in
-- docs/IMPLEMENTATION.md §3 is intentionally abridged.
--
-- Forward-only migrations: never edit a shipped statement, add a new migration
-- instead. schema_version records how far we have come.

CREATE TABLE IF NOT EXISTS schema_version (
  version    INTEGER NOT NULL,
  applied_at INTEGER NOT NULL
);

-- ===== operators =====
-- Who may open the UI. Distinct from a device credential in every way that
-- matters: this hash is argon2id (internal/secrets), not the SHA-512 crypt that
-- rpcd's on-device format forces, because nothing here has to run on a router.
CREATE TABLE IF NOT EXISTS admins (
  id         INTEGER PRIMARY KEY,
  username   TEXT NOT NULL UNIQUE,
  pass_hash  TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  last_login INTEGER,
  role       TEXT NOT NULL DEFAULT 'owner'
             CHECK (role IN ('owner','admin','operator','viewer')),
  enabled    INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  deleted_at INTEGER
);
-- SQLite's NOCASE collation is deliberately ASCII-only. New account names use
-- the same ASCII grammar, and this index also makes legacy case collisions a
-- migration error instead of choosing one account silently.
CREATE UNIQUE INDEX IF NOT EXISTS admins_username_nocase
  ON admins (username COLLATE NOCASE);

-- ===== inventory =====
CREATE TABLE IF NOT EXISTS devices (
  id           INTEGER PRIMARY KEY,
  mac          TEXT NOT NULL UNIQUE,
  host         TEXT NOT NULL,            -- ip or name
  port         INTEGER NOT NULL DEFAULT 80,
  scheme       TEXT NOT NULL DEFAULT 'http',   -- 'http'|'https'
  cert_fp      TEXT,                     -- sha256 of DER, TOFU-pinned
  host_key_fp  TEXT,                     -- SSH host key, TOFU-pinned (migration v9)
  name         TEXT NOT NULL,
  role         TEXT NOT NULL DEFAULT 'ap',     -- 'gateway'|'ap'|'switch'
  functions_json TEXT NOT NULL DEFAULT '["ap","switch"]', -- independent responsibilities (migration v11)
  adopted_at   INTEGER,                  -- unix; NULL = pending
  cred_enc     BLOB,                     -- chacha20poly1305(username:password)
  class        TEXT,                     -- 'A'|'B'|'C' per DEVICE-BUDGET
  caps_json    TEXT NOT NULL DEFAULT '{}',     -- capability registry snapshot
  fw_release   TEXT,
  last_seen    INTEGER,
  poll_state   TEXT NOT NULL DEFAULT 'baseline', -- 'baseline'|'focused'|'quiesced'|'backoff'
  poll_interval_s INTEGER NOT NULL DEFAULT 0,    -- per-device baseline; 0 = controller default (migration v4)
  management_mode TEXT NOT NULL DEFAULT 'managed' CHECK (management_mode IN ('managed','monitor_only')),
  paused_at    INTEGER,                  -- unix; NULL = polled, else an operator's pause began then (migration v26)
  discovery_token TEXT CHECK (discovery_token IS NULL OR (length(discovery_token)=16 AND discovery_token NOT GLOB '*[^0-9a-f]*'))  -- random, per adoption; Home Assistant discovery identifier (migration v36)
);

-- ===== site model (desired state) =====
-- One row, id=1. The uuid seeds the deterministic mobility-domain derivation
-- and must never change once written (migration v5).
CREATE TABLE IF NOT EXISTS site (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  uuid TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT 'Site'
);
CREATE TABLE IF NOT EXISTS networks (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE,
  vlan INTEGER NOT NULL UNIQUE, cidr TEXT NOT NULL,
  zone TEXT NOT NULL DEFAULT 'lan',
  dhcp_json TEXT NOT NULL DEFAULT '{}',
  ipv6_json TEXT NOT NULL DEFAULT '{}',
  enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS ap_groups (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE
);
CREATE TABLE IF NOT EXISTS ap_group_members (
  group_id INTEGER REFERENCES ap_groups(id) ON DELETE CASCADE,
  device_id INTEGER REFERENCES devices(id) ON DELETE CASCADE,
  PRIMARY KEY (group_id, device_id)
);
-- AUTOINCREMENT from v28: a deleted WLAN's id is never given to a new one,
-- because its sections (oowrt_wlan<id>_<radio>) stay on access points until an
-- apply prunes them. Keep in step with wlanTableSQL in schema_v28.go.
CREATE TABLE IF NOT EXISTS wlans (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ssid TEXT NOT NULL,
  network_id INTEGER NOT NULL REFERENCES networks(id),
  group_id INTEGER NOT NULL REFERENCES ap_groups(id),
  bands TEXT NOT NULL DEFAULT '2g,5g',
  security_json TEXT NOT NULL,             -- non-secret mode/PMF only (v14)
  security_key_enc BLOB,                   -- sealed PSK, AAD-bound to wlan id (v14)
  roaming_json TEXT NOT NULL DEFAULT '{}',
  options_json TEXT NOT NULL DEFAULT '{}',
  enabled INTEGER NOT NULL DEFAULT 1
);
-- 802.11s mesh backhauls (migration v7). Separate from wlans because a mesh
-- point is a different interface mode, not a WLAN with a flag: a mesh ID rather
-- than an SSID, exactly one band rather than a list, and none of the roaming or
-- isolation options a WLAN carries.
CREATE TABLE IF NOT EXISTS meshes (
  id INTEGER PRIMARY KEY, mesh_id TEXT NOT NULL,
  network_id INTEGER NOT NULL REFERENCES networks(id),
  group_id INTEGER NOT NULL REFERENCES ap_groups(id),
  band TEXT NOT NULL,
  key TEXT NOT NULL DEFAULT '',             -- legacy v7 column; always empty from v14
  key_enc BLOB,                             -- sealed SAE key, AAD-bound to mesh id (v14)
  enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS zones (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE,
  policy_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS fw_rules (
  id INTEGER PRIMARY KEY, sort INTEGER NOT NULL,
  rule_json TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS policy_sets (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS policy_sets_name_nocase
  ON policy_sets(name COLLATE NOCASE);
CREATE TABLE IF NOT EXISTS policy_set_members (
  set_id INTEGER NOT NULL REFERENCES policy_sets(id) ON DELETE CASCADE,
  mac TEXT NOT NULL,
  PRIMARY KEY (set_id, mac)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS policy_set_members_mac_nocase
  ON policy_set_members(mac COLLATE NOCASE);
CREATE TABLE IF NOT EXISTS device_overrides (
  device_id INTEGER REFERENCES devices(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  value_json TEXT NOT NULL,
  PRIMARY KEY (device_id, path)
);

-- ===== reconciliation bookkeeping =====
-- owned_sections is the second-most-important table in the system: it is how we
-- tell our own UCI sections from a human's. A section we wrote carries
-- `option oonfeewrt '1'` on the device AND a row here; anything else is foreign
-- and is read for display, never rewritten.
CREATE TABLE IF NOT EXISTS owned_sections (
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  config TEXT NOT NULL, section TEXT NOT NULL,
  rendered_hash TEXT NOT NULL,         -- legacy clear verifier; always empty from v14
  rendered_hash_enc BLOB,              -- sealed canonical hash, row-bound (v14)
  applied_at INTEGER NOT NULL,
  PRIMARY KEY (device_id, config, section)
);

-- Binds this database to its keyring and makes the post-v13 plaintext scrub
-- crash-resumable. A v14 daemon verifies key_check before it opens any site
-- secret. scrub_complete stays 0 until checkpoint -> VACUUM -> checkpoint has
-- removed the legacy values from WAL, free pages and the main database.
CREATE TABLE IF NOT EXISTS secret_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  key_check BLOB NOT NULL,
  scrub_complete INTEGER NOT NULL DEFAULT 0 CHECK (scrub_complete IN (0,1))
);
CREATE TABLE IF NOT EXISTS changesets (
  id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL,
  author TEXT NOT NULL, status TEXT NOT NULL,
  summary TEXT NOT NULL, detail_json TEXT NOT NULL
);

-- A durable receipt for one fleet Apply request (migration v13).
--
-- request_hash is a controller-keyed digest supplied by the caller. The raw
-- preview token and request body never belong in durable state. result_json is
-- likewise the deliberately redacted public result, not a render or UCI plan.
CREATE TABLE IF NOT EXISTS apply_operations (
  operation_id TEXT PRIMARY KEY,
  request_hash TEXT NOT NULL,
  actor_admin_id INTEGER NOT NULL,
  actor_username TEXT NOT NULL,
  state TEXT NOT NULL CHECK (
    state IN ('queued', 'running', 'completed', 'failed', 'unknown')
  ),
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  finished_at INTEGER,
  result_json BLOB,
  error TEXT,
  write_state TEXT NOT NULL DEFAULT 'none' CHECK (write_state IN ('none', 'possible')),
  http_status INTEGER
);
CREATE TABLE IF NOT EXISTS apply_operation_devices (
  operation_id TEXT NOT NULL REFERENCES apply_operations(operation_id) ON DELETE CASCADE,
  ordinal INTEGER NOT NULL,
  device_id INTEGER NOT NULL,
  device_mac TEXT NOT NULL,
  device_name TEXT NOT NULL,
  state TEXT NOT NULL CHECK (
    state IN ('queued', 'applying', 'completed', 'failed', 'unknown', 'skipped')
  ),
  write_state TEXT NOT NULL CHECK (write_state IN ('none', 'possible')),
  router_outcome TEXT,
  outcome TEXT,
  changes INTEGER NOT NULL DEFAULT 0,
  reason TEXT,
  started_at INTEGER,
  finished_at INTEGER,
  PRIMARY KEY (operation_id, ordinal)
);

-- ===== clients =====
CREATE TABLE IF NOT EXISTS clients (
  mac TEXT PRIMARY KEY, name TEXT, note TEXT,
  ip TEXT,                             -- last observed address (migration v2)
  fixed_ip TEXT, blocked INTEGER NOT NULL DEFAULT 0,
  grp TEXT, first_seen INTEGER, last_seen INTEGER,
  scope TEXT,                          -- local|upstream, NULL = undetermined (migration v3)
  fingerprint_json TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS clients_mac_nocase
  ON clients(mac COLLATE NOCASE);
CREATE TABLE IF NOT EXISTS client_observations (
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  mac TEXT NOT NULL CHECK (mac=lower(mac)),
  scope TEXT NOT NULL CHECK (scope IN ('local','upstream','unknown')),
  last_seen INTEGER NOT NULL,
  PRIMARY KEY (device_id, mac)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS client_observations_mac
  ON client_observations(mac);

-- ===== telemetry (rollups only — the raw ring lives in RAM, decision D4) =====
CREATE TABLE IF NOT EXISTS series (
  id INTEGER PRIMARY KEY,
  device_id INTEGER REFERENCES devices(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  key TEXT NOT NULL,
  UNIQUE (device_id, kind, key)
);
-- poll_first/poll_last (v29): the span of poll identities that wrote the row,
-- NULL when unknown. A later flush with a disjoint span is merged into the row.
-- See rollupPollMigration in schema_v29.go.
CREATE TABLE IF NOT EXISTS rollup_5m (
  series_id INTEGER NOT NULL, ts INTEGER NOT NULL,
  avg REAL, min REAL, max REAL, cnt INTEGER NOT NULL,
  poll_first INTEGER, poll_last INTEGER,
  PRIMARY KEY (series_id, ts)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS rollup_1h (
  series_id INTEGER NOT NULL, ts INTEGER NOT NULL,
  avg REAL, min REAL, max REAL, cnt INTEGER NOT NULL,
  PRIMARY KEY (series_id, ts)
) WITHOUT ROWID;
-- The primary key serves reads (one series over a range). Maintenance goes the
-- other way — every series within a time range — so retention pruning and the
-- 5m->1h fold would otherwise scan the whole table every five minutes.
CREATE INDEX IF NOT EXISTS rollup_5m_ts ON rollup_5m(ts);
CREATE INDEX IF NOT EXISTS rollup_1h_ts ON rollup_1h(ts);
-- The client list asks "has this MAC any recent station telemetry" without
-- knowing which device saw it. The UNIQUE constraint above leads with
-- device_id, so that question cannot use it. (migration v6)
CREATE INDEX IF NOT EXISTS series_kind_key ON series(kind, key);
-- The generation each controller process draws its poll identities under,
-- one per start (v29). Keep in step with pollGenerationTableSQL.
CREATE TABLE IF NOT EXISTS poll_generation (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  generation INTEGER NOT NULL CHECK (generation > 0)
);

-- ===== events =====
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY, ts INTEGER NOT NULL,
  device_id INTEGER, category TEXT NOT NULL,
  severity TEXT NOT NULL,
  event TEXT NOT NULL, detail_json TEXT NOT NULL DEFAULT '{}',
  source TEXT NOT NULL DEFAULT 'controller',
  source_id TEXT, source_boot TEXT, ingested_at INTEGER, -- Unix milliseconds; ts remains legacy seconds
  client_mac TEXT, action TEXT, direction TEXT,
  in_iface TEXT, out_iface TEXT,
  src_ip TEXT, dst_ip TEXT, src_port INTEGER, dst_port INTEGER,
  zone_in TEXT, zone_out TEXT, policy_id INTEGER
);
CREATE INDEX IF NOT EXISTS events_ts ON events(ts);
-- The v16 migration creates the provenance indexes after adding these columns.
-- Keeping those CREATE INDEX statements in schema.sql would run them before
-- ALTER TABLE on an existing v15 database (CREATE TABLE IF NOT EXISTS leaves
-- its old events shape untouched) and make the migration impossible.

-- Durable producer cursors. boot_id includes any producer-local generation
-- needed to distinguish resets (for example kernel boot id + logd generation).
CREATE TABLE IF NOT EXISTS ingest_cursors (
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  source TEXT NOT NULL,
  boot_id TEXT NOT NULL,
  cursor TEXT NOT NULL,
  updated_at INTEGER NOT NULL, -- Unix milliseconds
  continuity_gap_at INTEGER NOT NULL DEFAULT 0, -- Unix milliseconds; 0 means none retained
  PRIMARY KEY (device_id, source)
) WITHOUT ROWID;

-- Association and roaming history (migration v32), kept 30 days and capped at
-- 200,000 rows apart from the 24-hour router-log rows above. Keep in step with
-- the table constants in schema_v32.go.
CREATE TABLE IF NOT EXISTS association_readers (
  id INTEGER PRIMARY KEY,
  device_id INTEGER NOT NULL,
  since_ms INTEGER NOT NULL,
  wireless INTEGER NOT NULL DEFAULT 0 CHECK (wireless IN (0,1)),
  removed_ms INTEGER,
  CHECK (since_ms > 0 AND (removed_ms IS NULL OR removed_ms >= since_ms))
);
CREATE UNIQUE INDEX IF NOT EXISTS association_readers_current ON association_readers(device_id) WHERE removed_ms IS NULL;
CREATE TABLE IF NOT EXISTS association_coverage (
  id INTEGER PRIMARY KEY,
  reader_id INTEGER NOT NULL REFERENCES association_readers(id) ON DELETE CASCADE,
  start_ms INTEGER NOT NULL,
  end_ms INTEGER NOT NULL,
  CHECK (start_ms > 0 AND end_ms >= start_ms)
);
CREATE INDEX IF NOT EXISTS association_coverage_reader ON association_coverage(reader_id, end_ms);
CREATE TABLE IF NOT EXISTS association_events (
  id INTEGER PRIMARY KEY,
  at_ms INTEGER NOT NULL,
  ingested_at INTEGER NOT NULL,
  client_mac TEXT NOT NULL,
  action TEXT NOT NULL CHECK (action IN ('connect','disconnect','roam')),
  device_id INTEGER REFERENCES devices(id) ON DELETE SET NULL,
  iface TEXT NOT NULL DEFAULT '',
  from_device_id INTEGER REFERENCES devices(id) ON DELETE SET NULL,
  from_iface TEXT NOT NULL DEFAULT '',
  fast_transition INTEGER NOT NULL DEFAULT 0 CHECK (fast_transition IN (0,1)),
  coverage_id INTEGER REFERENCES association_coverage(id) ON DELETE SET NULL,
  from_reader_id INTEGER REFERENCES association_readers(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS association_events_time ON association_events(at_ms, id);
CREATE INDEX IF NOT EXISTS association_events_client ON association_events(client_mac, at_ms);
CREATE INDEX IF NOT EXISTS association_events_device ON association_events(device_id, at_ms);
CREATE INDEX IF NOT EXISTS association_events_coverage ON association_events(coverage_id);
CREATE INDEX IF NOT EXISTS association_events_ingested ON association_events(ingested_at);
CREATE TABLE IF NOT EXISTS association_retention (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  pruned_through_ms INTEGER NOT NULL,
  pruned_ingested_through_ms INTEGER NOT NULL
);

-- ===== topology history =====
-- Stable refs, not observed interface aliases, are node identity. Managed
-- devices use device:<inventory-mac>, which survives unadopt/re-adopt; aliases
-- remain evidence so an FDB cannot duplicate one physical device.
CREATE TABLE IF NOT EXISTS topology_edges (
  id INTEGER PRIMARY KEY,
  child_node TEXT NOT NULL,
  child_mac TEXT,
  parent_node TEXT NOT NULL,
  parent_device_id INTEGER REFERENCES devices(id) ON DELETE SET NULL,
  parent_port TEXT,
  medium TEXT NOT NULL,
  confidence TEXT NOT NULL,
  valid_from INTEGER NOT NULL, -- Unix milliseconds
  valid_to INTEGER,           -- exclusive Unix-millisecond bound; NULL=current
  last_seen INTEGER NOT NULL, -- Unix milliseconds
  evidence_json TEXT NOT NULL DEFAULT '[]',
  ambiguity_json TEXT NOT NULL DEFAULT '[]',
  CHECK (valid_to IS NULL OR valid_to >= valid_from),
  CHECK (last_seen >= valid_from),
  CHECK (valid_to IS NULL OR last_seen <= valid_to)
);
CREATE INDEX IF NOT EXISTS topology_edges_active
  ON topology_edges(child_node, valid_to, last_seen);
CREATE INDEX IF NOT EXISTS topology_edges_replay
  ON topology_edges(valid_from, valid_to);
CREATE INDEX IF NOT EXISTS topology_edges_closed_latest
  ON topology_edges(valid_to, child_node)
  WHERE valid_to IS NOT NULL;

-- A successful empty observation is distinct from a source nobody could read.
CREATE TABLE IF NOT EXISTS topology_source_states (
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  source TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('unknown','empty','observed','error')),
  reason TEXT NOT NULL DEFAULT '',
  observed_at INTEGER NOT NULL, -- Unix milliseconds
  PRIMARY KEY (device_id, source)
) WITHOUT ROWID;

-- The shared topology map arrangement per site and mode, and operator pins
-- (migration v33). Appearance and operator statements only: a pin is never
-- written into topology_edges. Keep in step with schema_v33.go.
CREATE TABLE IF NOT EXISTS topology_layouts (
  site_uuid TEXT NOT NULL,
  mode TEXT NOT NULL CHECK (mode IN ('current','history')),
  revision INTEGER NOT NULL CHECK (revision > 0),
  positions_json TEXT NOT NULL CHECK (json_valid(positions_json) AND length(positions_json) <= 1000000),
  updated_at INTEGER NOT NULL, -- Unix milliseconds
  updated_by TEXT NOT NULL,
  PRIMARY KEY (site_uuid, mode)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS topology_pins (
  id INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused: a stale removal cannot reach a later pin
  child_node TEXT NOT NULL,
  parent_node TEXT NOT NULL,
  parent_port TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, -- Unix milliseconds
  created_by TEXT NOT NULL,
  CHECK (child_node <> parent_node)
);
CREATE UNIQUE INDEX IF NOT EXISTS topology_pins_child ON topology_pins(child_node);

-- Assistant access over MCP (migration v34, D29). No row in mcp_settings
-- means off. mcp_tokens marks API tokens usable only on /mcp; a revoked or
-- purged token takes its row with it. Keep in step with schema_v34.go.
CREATE TABLE IF NOT EXISTS mcp_settings (
 id INTEGER PRIMARY KEY CHECK (id=1),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
);
CREATE TABLE IF NOT EXISTS mcp_tokens (
 token_id INTEGER NOT NULL PRIMARY KEY REFERENCES api_tokens(id) ON DELETE CASCADE
) WITHOUT ROWID;

-- MQTT publishing (migration v35, D31). No row, config_enc NULL (a removed
-- broker) or enabled 0 publishes nothing. config_enc is sealed like
-- controller_adguard_config. revision moves on every change, removal
-- included. retained_json lists the device IDs whose state is retained on
-- the broker, so a removed router's copy is cleared. The discovery columns
-- (migration v36, Phase 20) hold Home Assistant discovery: its own switch,
-- off by default and only with a broker saved, its prefix, the controller's
-- random identifier part, and the discovery keys (the controller's, and
-- router_<id>_<token>) whose discovery message is retained under
-- discovery_retained_prefix. retained_json's bound fits 4,096 router IDs of
-- any length (migration 36 raised it). Keep in step with schema_v35.go and
-- schema_v36.go.
CREATE TABLE IF NOT EXISTS controller_mqtt_config (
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
);

-- AdGuard Home history (migration v37, Phase 21, D32). No row in
-- adguard_history_setting means off. adguard_history holds completed hours of
-- AdGuard Home's own per-hour counts, aggregate only, first reading kept;
-- they belong to the connection whose SourceID is source_id.
-- Keep in step with schema_v37.go.
CREATE TABLE IF NOT EXISTS adguard_history_setting (
 id INTEGER PRIMARY KEY CHECK (id=1),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 interval_s INTEGER NOT NULL CHECK (interval_s IN (900,3600,21600)),
 revision INTEGER NOT NULL CHECK (revision>=0),
 changed_at INTEGER,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 source_id TEXT CHECK (source_id IS NULL OR length(source_id)=32),
 last_attempt_at INTEGER,
 last_success_at INTEGER,
 last_outcome TEXT CHECK (last_outcome IS NULL OR last_outcome IN ('ok','unreachable','invalid','statistics_off','daily_only','no_server_time','deferred','clock_skew','window_too_short'))
);
CREATE TABLE IF NOT EXISTS adguard_history (
 hour INTEGER NOT NULL PRIMARY KEY CHECK (hour>0 AND hour%3600=0),
 queries INTEGER NOT NULL CHECK (queries>=0 AND queries<=9007199254740991),
 blocked INTEGER NOT NULL CHECK (blocked>=0 AND blocked<=queries),
 observed_at INTEGER NOT NULL
) WITHOUT ROWID;

-- The owner's speed-test provider (migration v38, Phase 23, D33). No row
-- means Cloudflare. server_url is set exactly for the owner's own LibreSpeed
-- server. Keep in step with schema_v38.go.
CREATE TABLE IF NOT EXISTS speed_test_provider (
 id INTEGER PRIMARY KEY CHECK (id=1),
 provider TEXT NOT NULL CHECK (provider IN ('cloudflare','librespeed')),
 server_url TEXT NOT NULL CHECK (length(server_url)<=256 AND (provider='librespeed')=(server_url<>'')),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
);

-- The owner's correction of a switch's drawn port order (migration v39,
-- Phase 28a). Controller-side only; never sent to a router. No row means
-- name order. Keep in step with schema_v39.go.
CREATE TABLE IF NOT EXISTS device_port_order (
 device_id INTEGER PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
 order_json TEXT NOT NULL CHECK (length(order_json)<=8192),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
);

-- The owner's per-port alert settings (migration v40, Phase 29, D35): an
-- expected-speed override, "nothing should be connected here", and a ghost
-- opt-out. Controller-side only; never sent to a router. No row means no
-- override, not expected empty, not opted out. Keep in step with schema_v40.go.
CREATE TABLE IF NOT EXISTS device_port_setting (
 device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
 port_key TEXT NOT NULL CHECK (length(port_key) BETWEEN 1 AND 19),
 speed_mbps INTEGER CHECK (speed_mbps IS NULL OR speed_mbps BETWEEN 1 AND 400000),
 expect_empty INTEGER NOT NULL CHECK (expect_empty IN (0,1)),
 expect_empty_since INTEGER CHECK ((expect_empty=1) = (expect_empty_since IS NOT NULL)),
 ghost_opt_out INTEGER NOT NULL CHECK (ghost_opt_out IN (0,1)),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 PRIMARY KEY (device_id, port_key)
);

-- The owner's sticky-client threshold (migration v41, Phase 31): the stored
-- per-AP RSSI below which a client counts as weak (NULL: detection off) and
-- how long it must stay below. Controller-side only; never sent to a router.
-- No row means off. Keep in step with schema_v41.go.
CREATE TABLE IF NOT EXISTS sticky_client_setting (
 id INTEGER PRIMARY KEY CHECK (id=1),
 rssi_dbm INTEGER CHECK (rssi_dbm IS NULL OR rssi_dbm BETWEEN -95 AND -50),
 dwell_min INTEGER NOT NULL CHECK (dwell_min BETWEEN 5 AND 240 AND dwell_min%5=0),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
);

-- The owner's per-peer WireGuard stale-handshake threshold (Phase 33). NULL
-- (and no row) is off; only public keys are stored. Controller-side only;
-- never sent to a router. Keep in step with schema_v42.go.
CREATE TABLE IF NOT EXISTS wireguard_peer_setting (
 device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
 interface TEXT NOT NULL CHECK (length(interface) BETWEEN 1 AND 15),
 public_key TEXT NOT NULL CHECK (length(public_key)=44),
 stale_after_min INTEGER CHECK (stale_after_min IS NULL OR stale_after_min BETWEEN 5 AND 10080),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64),
 PRIMARY KEY (device_id, interface, public_key)
);

-- The site's physical rack drawing (migration v43, Phase 39, D40): the rack
-- name, its height in U and each placed device's slot and height, as an
-- operator entered them; none of it is read from a router. NULL layout_json
-- is "no rack entered" (a removal keeps the row, so revisions never repeat).
-- Controller-side only; never sent to a router. Keep in step with schema_v43.go.
CREATE TABLE IF NOT EXISTS rack_layouts (
 site_uuid TEXT NOT NULL PRIMARY KEY,
 layout_json TEXT CHECK (layout_json IS NULL OR (json_valid(layout_json) AND length(layout_json)<=65536)),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
) WITHOUT ROWID;

-- The owner's read-only SNMP targets (schema_snmp.go). config_enc holds the
-- name, address and community, sealed with the id. Keep the two in step.
CREATE TABLE IF NOT EXISTS snmp_targets (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 config_enc BLOB NOT NULL CHECK (length(config_enc)>0 AND length(config_enc)<=16384),
 enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
 revision INTEGER NOT NULL CHECK (revision>=1),
 changed_at INTEGER NOT NULL,
 changed_by TEXT NOT NULL CHECK (length(changed_by)<=64)
);

-- ===== explicit RF scans =====
-- radio_key is the UCI wifi-device section (radio0, radio1, ...), never a
-- runtime phy/interface. Scans are operator-triggered; no schedule lives here.
CREATE TABLE IF NOT EXISTS radio_scans (
  id INTEGER PRIMARY KEY,
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  radio_key TEXT NOT NULL,
  started_at INTEGER NOT NULL, -- Unix milliseconds
  finished_at INTEGER,        -- Unix milliseconds
  status TEXT NOT NULL CHECK (status IN ('pending','running','completed','failed')),
  detail_json TEXT NOT NULL DEFAULT '{}',
  CHECK (finished_at IS NULL OR finished_at >= started_at)
);
CREATE INDEX IF NOT EXISTS radio_scans_radio_time
  ON radio_scans(device_id, radio_key, started_at, id);
CREATE TABLE IF NOT EXISTS radio_scan_bss (
  scan_id INTEGER NOT NULL REFERENCES radio_scans(id) ON DELETE CASCADE,
  bssid TEXT NOT NULL,
  ssid TEXT NOT NULL,
  mhz INTEGER NOT NULL,
  channel INTEGER NOT NULL,
  signal INTEGER,
  width INTEGER,
  -- Which side of the primary a 40 MHz network's second 20 MHz is on (migration
  -- v44): 1 above, 0 below, NULL not recorded (every scan stored before v44).
  -- Keep in step with schema_v44.go.
  secondary_above INTEGER CHECK (secondary_above IS NULL OR secondary_above IN (0,1)),
  PRIMARY KEY (scan_id, bssid, mhz)
) WITHOUT ROWID;

-- Wireless uplinks (migration v8). One row per device by UNIQUE: a router with
-- two wireless uplinks into the same network is a layer-2 loop rather than
-- redundancy, so the constraint says it once instead of every writer
-- remembering. ON DELETE CASCADE because an un-adopted device's uplink
-- describes how it reaches a network it is no longer part of.
CREATE TABLE IF NOT EXISTS uplinks (
  id INTEGER PRIMARY KEY,
  device_id INTEGER NOT NULL UNIQUE REFERENCES devices(id) ON DELETE CASCADE,
  wlan_id INTEGER NOT NULL REFERENCES wlans(id),
  band TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1
);

-- A decision an operator recorded ABOUT a foreign wireless section.
--
-- It holds no copy of the section: no values, no passphrase, nothing to leak
-- and nothing that could later be restored wrongly. The section stays where it
-- has always been — on the operator's device, owned by them. All this records
-- is that a human looked at it and decided something, so the controller can
-- stop reporting it as an open question.
CREATE TABLE IF NOT EXISTS foreign_ssid_notes (
  device_id  INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  section    TEXT NOT NULL,
  ssid       TEXT NOT NULL,   -- as seen when the note was written
  note       TEXT NOT NULL,
  decided_at INTEGER NOT NULL,
  decided_by TEXT NOT NULL,
  PRIMARY KEY (device_id, section)
);

-- ===== optional device capability ownership (migration v17) =====
-- This is a rollback ledger, not detected package inventory. Rows exist only
-- for router state the controller was explicitly authorized to change.
CREATE TABLE IF NOT EXISTS device_capability_installs (
  device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE RESTRICT,
  capability TEXT NOT NULL,
  package_manager TEXT NOT NULL CHECK (package_manager IN ('apk','opkg')),
  requested_packages_json TEXT NOT NULL,
  baseline_packages_json TEXT NOT NULL DEFAULT '[]',
  added_packages_json TEXT NOT NULL DEFAULT '[]',
  services_json TEXT NOT NULL DEFAULT '[]',
  state TEXT NOT NULL CHECK (state IN ('installing','installed','removing','error')),
  detail TEXT NOT NULL DEFAULT '',
  installed_at INTEGER,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (device_id, capability)
) WITHOUT ROWID;

-- ===== controller-host speed tests (migration v18) =====
-- No device reference exists: these jobs run in the controller process and
-- make no router management call. Terminal rows are capped by the store.
CREATE TABLE IF NOT EXISTS speed_tests (
  id TEXT PRIMARY KEY,
  state TEXT NOT NULL CHECK (state IN ('queued','running','cancelling','completed','failed')),
  phase TEXT NOT NULL,
  progress_percent INTEGER NOT NULL DEFAULT 0 CHECK (progress_percent BETWEEN 0 AND 100),
  provider TEXT NOT NULL,
  method TEXT NOT NULL,
  provenance TEXT NOT NULL CHECK (provenance = 'controller-host'),
  endpoint TEXT NOT NULL,
  estimated_bytes INTEGER NOT NULL CHECK (estimated_bytes > 0),
  actor_admin_id INTEGER NOT NULL,
  actor_username TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  finished_at INTEGER,
  plan_id TEXT NOT NULL CHECK (length(plan_id) > 0),
  download_mbps REAL,
  upload_mbps REAL,
  idle_latency_ms REAL,
  idle_jitter_ms REAL,
  loaded_latency_ms REAL,
  loaded_jitter_ms REAL,
  bytes_downloaded INTEGER NOT NULL DEFAULT 0,
  bytes_uploaded INTEGER NOT NULL DEFAULT 0,
  error TEXT,
  CHECK (started_at IS NULL OR started_at >= created_at),
  CHECK (finished_at IS NULL OR finished_at >= created_at)
);
CREATE UNIQUE INDEX IF NOT EXISTS speed_tests_one_active
  ON speed_tests (provenance) WHERE state IN ('queued','running','cancelling');
CREATE INDEX IF NOT EXISTS speed_tests_history
  ON speed_tests (created_at DESC, id DESC);

-- ===== contracted internet plan (migration v30) =====
-- One row; either rate may be unset. Controller data only, never rendered to
-- a router. Keep in step with internetPlanTableSQL.
CREATE TABLE IF NOT EXISTS internet_plan (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  download_mbps REAL CHECK (download_mbps IS NULL OR (download_mbps > 0 AND download_mbps <= 100000)),
  upload_mbps REAL CHECK (upload_mbps IS NULL OR (upload_mbps > 0 AND upload_mbps <= 100000)),
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
);
-- The plan in force when each speed test was created, with the plan's
-- updated_at as its revision; pruned with its test.
-- Keep in step with speedTestContractsTableSQL.
CREATE TABLE IF NOT EXISTS speed_test_contracts (
  job_id TEXT PRIMARY KEY REFERENCES speed_tests(id) ON DELETE CASCADE,
  download_mbps REAL CHECK (download_mbps IS NULL OR download_mbps > 0),
  upload_mbps REAL CHECK (upload_mbps IS NULL OR upload_mbps > 0),
  plan_updated_at INTEGER NOT NULL,
  CHECK (download_mbps IS NOT NULL OR upload_mbps IS NOT NULL)
) WITHOUT ROWID;
-- The order speed tests were created in and each test's measured finish (the
-- clock as read, never lifted to created_at); history, pruning and the
-- below-plan alert read newest first by seq, not by created_at, and the alert
-- ages a result from measured_finished_at. Keep in step with
-- speedTestAttemptsTableSQL.
CREATE TABLE IF NOT EXISTS speed_test_attempts (
  job_id TEXT PRIMARY KEY REFERENCES speed_tests(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL UNIQUE CHECK (seq > 0),
  measured_finished_at INTEGER
) WITHOUT ROWID;
