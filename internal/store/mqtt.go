package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

// Audit events of MQTT publishing (D31): the owner saving or removing the
// broker connection, turning publishing on or off, turning Home Assistant
// discovery on or off and changing its prefix. Each commits with the change
// it records.
const (
	MQTTConfiguredEvent        = "integration.mqtt.configured"
	MQTTRemovedEvent           = "integration.mqtt.removed"
	MQTTEnabledEvent           = "integration.mqtt.enabled"
	MQTTDisabledEvent          = "integration.mqtt.disabled"
	MQTTDiscoveryEnabledEvent  = "integration.mqtt.discovery_enabled"
	MQTTDiscoveryDisabledEvent = "integration.mqtt.discovery_disabled"
	MQTTDiscoveryPrefixEvent   = "integration.mqtt.discovery_prefix_changed"
)

const mqttConfigAAD = "mqtt-config"

// MQTTSetting is the owner's MQTT connection. Config is nil when none is
// saved; Enabled and Discovery are false then. Revision moves on every
// change, removal included, and is 0 only before the first save. ChangedAt
// is unix seconds. Retained lists the devices whose state is retained on
// that broker.
//
// Discovery is Home Assistant discovery, off by default even while
// publishing is on; DiscoveryPrefix is the topic level it is published
// under; DiscoveryNode is this controller's part of every discovery
// identifier, empty until discovery is first turned on. DiscoveryRetained
// lists the discovery keys (the controller's, or one adoption of a router)
// whose message is retained under DiscoveryRetainedPrefix.
type MQTTSetting struct {
	Config    *integrations.MQTTConfig
	Enabled   bool
	Revision  int64
	ChangedAt *int64
	ChangedBy string
	Retained  []int64

	Discovery               bool
	DiscoveryPrefix         string
	DiscoveryNode           string
	DiscoveryRetainedPrefix string
	DiscoveryRetained       []string
}

// ErrMQTTCredentialChanged refuses an MQTT change when the password the owner
// confirmed is no longer the account's, or the confirmation ran out before
// the change could be made.
var ErrMQTTCredentialChanged = errors.New("store: the account password changed since it was confirmed")

// ErrMQTTNotConfigured refuses to turn publishing on with no broker saved.
var ErrMQTTNotConfigured = errors.New("store: no MQTT broker is configured")

// ErrMQTTStale refuses a save made from settings that changed, or were
// removed, after the form was opened.
var ErrMQTTStale = errors.New("store: the MQTT settings changed since they were opened")

// ErrMQTTPasswordRequired refuses to keep the saved password for a new
// connection, or for a different broker, port, TLS, pin or username.
var ErrMQTTPasswordRequired = errors.New("store: the broker password is required for this change")

// LoadMQTTSetting reads and opens the setting. No row means none, and off.
func (db *DB) LoadMQTTSetting(ctx context.Context) (MQTTSetting, error) {
	return db.mqttSettingOn(ctx, db.sql)
}

func (db *DB) mqttSettingOn(ctx context.Context, q adminQueryer) (MQTTSetting, error) {
	var blob []byte
	var enabled, discovery int
	var at int64
	var retained, discoveryRetained string
	setting := MQTTSetting{DiscoveryPrefix: integrations.DefaultMQTTDiscoveryPrefix}
	err := q.QueryRowContext(ctx, `SELECT config_enc,enabled,revision,changed_at,changed_by,retained_json,
discovery,discovery_prefix,discovery_node,discovery_retained_prefix,discovery_retained_json FROM controller_mqtt_config WHERE id=1`).
		Scan(&blob, &enabled, &setting.Revision, &at, &setting.ChangedBy, &retained,
			&discovery, &setting.DiscoveryPrefix, &setting.DiscoveryNode, &setting.DiscoveryRetainedPrefix, &discoveryRetained)
	if errors.Is(err, sql.ErrNoRows) {
		return setting, nil
	}
	if err != nil {
		return MQTTSetting{}, errors.New("store: MQTT configuration could not be read")
	}
	setting.ChangedAt = &at
	keys, err := validMQTTDiscoveryColumns(discovery, setting.DiscoveryPrefix, setting.DiscoveryNode,
		setting.DiscoveryRetainedPrefix, discoveryRetained, blob != nil)
	if err != nil {
		return MQTTSetting{}, err
	}
	if blob == nil {
		// Removed: only the revision, who removed it, the discovery prefix
		// and identifier remain.
		return setting, nil
	}
	config, err := db.decodeMQTTConfig(blob)
	if err != nil {
		return MQTTSetting{}, err
	}
	if json.Unmarshal([]byte(retained), &setting.Retained) != nil || len(setting.Retained) > maxMQTTRetained {
		return MQTTSetting{}, errors.New("store: the MQTT retained device list is invalid")
	}
	setting.Config, setting.Enabled, setting.Discovery, setting.DiscoveryRetained = config, enabled == 1, discovery == 1, keys
	return setting, nil
}

// maxMQTTRetained matches the publisher's DeviceQueueLimit. The discovery
// list holds one more: the controller's own entry.
const maxMQTTRetained = 4096

// validDiscoveryNode accepts the identifier part SetMQTTDiscovery makes:
// lowercase hexadecimal, so every discovery topic level and identifier built
// from it stays within Home Assistant's [a-zA-Z0-9_-].
func validDiscoveryNode(node string) bool {
	return len(node) <= 32 && strings.Trim(node, "0123456789abcdef") == ""
}

// validMQTTDiscoveryColumns checks the discovery columns as the publisher
// uses them, for a saved broker and a removed one alike, and returns the
// record of retained discovery keys. The settings loader and restore
// validation both run it, so a restored database the loader would refuse
// never passes restore.
func validMQTTDiscoveryColumns(discovery int, prefix, node, retainedPrefix, retainedJSON string, configured bool) ([]string, error) {
	invalid := errors.New("store: the MQTT discovery setting is invalid")
	if normalized, err := integrations.NormalizeMQTTDiscoveryPrefix(prefix); err != nil || normalized != prefix ||
		!validDiscoveryNode(node) || (discovery != 0 && (discovery != 1 || !configured || node == "")) {
		return nil, invalid
	}
	if retainedPrefix != "" {
		if normalized, err := integrations.NormalizeMQTTDiscoveryPrefix(retainedPrefix); err != nil || normalized != retainedPrefix {
			return nil, invalid
		}
	}
	keys := []string{}
	if json.Unmarshal([]byte(retainedJSON), &keys) != nil || keys == nil || len(keys) > maxMQTTRetained+1 ||
		(len(keys) > 0 && (retainedPrefix == "" || node == "" || !configured)) {
		return nil, errors.New("store: the MQTT retained discovery list is invalid")
	}
	for _, key := range keys {
		if !integrations.ValidMQTTDiscoveryKey(key) {
			return nil, errors.New("store: the MQTT retained discovery list is invalid")
		}
	}
	return keys, nil
}

// newDiscoveryNode is a fresh random identifier part: 12 hexadecimal digits.
func newDiscoveryNode() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("store: a discovery identifier could not be generated")
	}
	return hex.EncodeToString(b[:]), nil
}

// newDiscoveryToken is a fresh random adoption token for a router's
// discovery identifiers: 16 hexadecimal digits (integrations'
// MQTTDiscoveryKeyDevice).
func newDiscoveryToken() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("store: a discovery token could not be generated")
	}
	return hex.EncodeToString(b[:]), nil
}

// SetMQTTDiscoveryRetained records the discovery keys whose message is
// retained under prefix on the broker of the setting at revision. Like
// SetMQTTRetained it is bookkeeping: no audit row, no new revision, and
// nothing written once the setting has moved on.
func (db *DB) SetMQTTDiscoveryRetained(ctx context.Context, revision int64, prefix string, keys []string) error {
	if len(keys) > maxMQTTRetained+1 {
		return errors.New("store: too many retained MQTT discovery messages")
	}
	if keys == nil {
		keys = []string{}
	}
	blob, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	// Any non-empty node passes here: the record belongs to the node the
	// setting already holds.
	if _, err := validMQTTDiscoveryColumns(0, integrations.DefaultMQTTDiscoveryPrefix, "0", prefix, string(blob), true); err != nil {
		return err
	}
	res, err := db.sql.ExecContext(ctx, `UPDATE controller_mqtt_config SET discovery_retained_prefix=?,discovery_retained_json=?
WHERE id=1 AND revision=? AND config_enc IS NOT NULL`, prefix, string(blob), revision)
	if err != nil {
		return fmt.Errorf("store: record retained MQTT discovery messages: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: record retained MQTT discovery messages: %w", err)
	} else if n != 1 {
		return ErrMQTTStale
	}
	return nil
}

// SetMQTTRetained records the devices whose state is retained on the broker
// of the setting at revision. It is bookkeeping, not an owner change: no
// audit row, no new revision. Once the setting has changed (another broker
// or prefix, publishing turned off, removal) it writes nothing and returns
// ErrMQTTStale, so a record made for the old setting never lands on the new.
func (db *DB) SetMQTTRetained(ctx context.Context, revision int64, ids []int64) error {
	if len(ids) > maxMQTTRetained {
		return errors.New("store: too many retained MQTT device states")
	}
	if ids == nil {
		ids = []int64{}
	}
	blob, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	res, err := db.sql.ExecContext(ctx, `UPDATE controller_mqtt_config SET retained_json=?
WHERE id=1 AND revision=? AND config_enc IS NOT NULL`, string(blob), revision)
	if err != nil {
		return fmt.Errorf("store: record retained MQTT device states: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: record retained MQTT device states: %w", err)
	} else if n != 1 {
		return ErrMQTTStale
	}
	return nil
}

func (db *DB) decodeMQTTConfig(blob []byte) (*integrations.MQTTConfig, error) {
	if len(blob) == 0 || len(blob) > 16384 {
		return nil, errors.New("store: MQTT ciphertext is invalid")
	}
	plain, err := db.openText(blob, secretAAD(mqttConfigAAD), "MQTT configuration")
	if err != nil {
		return nil, errors.New("store: MQTT configuration could not be authenticated")
	}
	var config integrations.MQTTConfig
	if json.Unmarshal([]byte(plain), &config) != nil || config.ClientID == "" || config.Normalize() != nil {
		return nil, errors.New("store: MQTT configuration is invalid")
	}
	return &config, nil
}

// mqttOwnerTx opens the write of an MQTT change for an enabled owner whose
// confirmed password is still the account's and whose confirmation is still
// ahead once the transaction holds the database, as SetMCPAccess checks
// before turning access on. Every MQTT change can send fleet state somewhere
// new, so every one is checked; turning publishing off is the exception.
func (db *DB) mqttOwnerTx(ctx context.Context, actor AccountActor, credential string, confirmedUntil time.Time,
	checkCredential bool) (*adminTx, AccountActor, error) {
	if err := validateAccountActor(actor); err != nil {
		return nil, actor, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return nil, actor, fmt.Errorf("store: begin MQTT change: %w", err)
	}
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		tx.Rollback()
		return nil, actor, err
	}
	if checkCredential {
		if err := checkMQTTCredential(ctx, tx, actor, credential, confirmedUntil); err != nil {
			tx.Rollback()
			return nil, actor, err
		}
	}
	return tx, actor, nil
}

// checkMQTTCredential refuses a change once the owner's confirmation ran
// out or the confirmed password is no longer the account's.
func checkMQTTCredential(ctx context.Context, tx *adminTx, actor AccountActor, credential string, confirmedUntil time.Time) error {
	if !time.Now().Before(confirmedUntil) {
		return ErrMQTTCredentialChanged
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT pass_hash FROM admins WHERE id=?`, actor.AdminID).Scan(&current); err != nil {
		return fmt.Errorf("store: read MQTT actor credential: %w", err)
	}
	if credential == "" || subtle.ConstantTimeCompare([]byte(current), []byte(credential)) != 1 {
		return ErrMQTTCredentialChanged
	}
	return nil
}

func mqttAudit(ctx context.Context, tx *adminTx, event string, actor AccountActor, extra map[string]any) error {
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username}
	if actor.Address != "" {
		detail["addr"] = actor.Address
	}
	for k, v := range extra {
		detail[k] = v
	}
	audit, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "warning", Event: event, Detail: detail})
	if err != nil {
		return fmt.Errorf("store: build MQTT audit event: %w", err)
	}
	_, err = execRows(ctx, tx, 1, "append MQTT audit event", appendEventSQL, eventInsertArgs(audit, encoded)...)
	return err
}

// MQTTSave is one save of the broker connection. KeepPassword reuses the
// saved password, which only the same broker as the same account may.
// ExpectedRevision is the revision of the setting the form was opened from,
// 0 when none was ever saved.
type MQTTSave struct {
	Config           integrations.MQTTConfig
	KeepPassword     bool
	ExpectedRevision int64
}

// SaveMQTTConfig stores the broker connection for the acting owner, sealed,
// with its audit row in the same transaction. The saved password and the
// client identifier are taken from the row the transaction holds, so a save
// can neither bring back a password replaced meanwhile nor recreate a removed
// setting; a save from a form opened on a different setting is refused
// (ErrMQTTStale). A save that changes nothing writes nothing and reports
// changed=false. It keeps whether publishing is on. The audit row names the
// broker, port, TLS, pin, topic prefix and whether the password changed;
// never the password.
func (db *DB) SaveMQTTConfig(ctx context.Context, actor AccountActor, credential string, confirmedUntil time.Time,
	save MQTTSave) (MQTTSetting, bool, error) {
	config := save.Config
	config.ClientID = ""
	if err := config.Normalize(); err != nil {
		return MQTTSetting{}, false, err
	}
	tx, actor, err := db.mqttOwnerTx(ctx, actor, credential, confirmedUntil, true)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	defer tx.Rollback()
	before, err := db.mqttSettingOn(ctx, tx)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	if before.Revision != save.ExpectedRevision {
		return MQTTSetting{}, false, ErrMQTTStale
	}
	if before.Config != nil {
		// One broker client for the life of the connection.
		config.ClientID = before.Config.ClientID
	}
	if save.KeepPassword {
		if before.Config == nil || !config.SameBroker(*before.Config) {
			return MQTTSetting{}, false, ErrMQTTPasswordRequired
		}
		config.Password = before.Config.Password
	}
	if before.Config != nil && config == *before.Config {
		return before, false, nil
	}
	plain, err := json.Marshal(config)
	if err != nil {
		return MQTTSetting{}, false, errors.New("store: MQTT configuration could not be encoded")
	}
	defer clear(plain)
	blob, err := db.protector.Seal(plain, secretAAD(mqttConfigAAD))
	if err != nil {
		return MQTTSetting{}, false, errors.New("store: MQTT configuration could not be encrypted")
	}
	// The retained list belongs to a broker and prefix. A new one starts
	// empty; what the old one holds is the owner's to clear there.
	retained := before.Retained
	if before.Config == nil || before.Config.Host != config.Host || before.Config.Port != config.Port ||
		before.Config.TopicPrefix != config.TopicPrefix {
		retained = []int64{}
	}
	retainedJSON, err := json.Marshal(retained)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	// Discovery messages are under the discovery prefix, which a topic
	// prefix change leaves alone: their record follows the broker only.
	discoveryPrefix, discoveryRetained := before.DiscoveryRetainedPrefix, before.DiscoveryRetained
	if before.Config == nil || before.Config.Host != config.Host || before.Config.Port != config.Port {
		discoveryPrefix, discoveryRetained = "", []string{}
	}
	if discoveryRetained == nil {
		discoveryRetained = []string{}
	}
	discoveryJSON, err := json.Marshal(discoveryRetained)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	now := mqttChangeTime(before.ChangedAt)
	revision := before.Revision + 1
	if _, err := execRows(ctx, tx, 1, "save MQTT configuration", `INSERT INTO controller_mqtt_config
(id,config_enc,enabled,revision,changed_at,changed_by,retained_json,discovery_retained_prefix,discovery_retained_json) VALUES (1,?,0,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET config_enc=excluded.config_enc,revision=excluded.revision,changed_at=excluded.changed_at,changed_by=excluded.changed_by,
retained_json=excluded.retained_json,discovery_retained_prefix=excluded.discovery_retained_prefix,discovery_retained_json=excluded.discovery_retained_json`,
		blob, revision, now, actor.Username, string(retainedJSON), discoveryPrefix, string(discoveryJSON)); err != nil {
		return MQTTSetting{}, false, err
	}
	passwordChanged := before.Config == nil || before.Config.Password != config.Password
	if err := mqttAudit(ctx, tx, MQTTConfiguredEvent, actor, map[string]any{
		"host": config.Host, "port": config.Port, "tls": config.TLS, "pinned": config.TLSFingerprint != "",
		"topic_prefix": config.TopicPrefix, "has_username": config.Username != "", "password_changed": passwordChanged,
		"publishing": before.Enabled, "discovery": before.Discovery,
	}); err != nil {
		return MQTTSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MQTTSetting{}, false, fmt.Errorf("store: commit MQTT configuration: %w", err)
	}
	after := before
	after.Config, after.Revision, after.ChangedAt, after.ChangedBy, after.Retained = &config, revision, &now, actor.Username, retained
	after.DiscoveryRetainedPrefix, after.DiscoveryRetained = discoveryPrefix, discoveryRetained
	return after, true, nil
}

// DeleteMQTTConfig removes the broker connection, which also stops
// publishing and turns discovery off, with its audit row. The row stays,
// without the sealed settings, so its revision keeps moving forward; the
// discovery prefix and identifier stay too, so the same broker saved again
// gives Home Assistant the same identifiers once discovery is turned back
// on. Removing nothing writes nothing and reports false.
func (db *DB) DeleteMQTTConfig(ctx context.Context, actor AccountActor) (bool, error) {
	tx, actor, err := db.mqttOwnerTx(ctx, actor, "", time.Time{}, false)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var enabled, discovery int
	var at int64
	err = tx.QueryRowContext(ctx, `SELECT enabled,discovery,changed_at FROM controller_mqtt_config WHERE id=1 AND config_enc IS NOT NULL`).Scan(&enabled, &discovery, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read MQTT setting: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "remove MQTT configuration", `UPDATE controller_mqtt_config
SET config_enc=NULL,enabled=0,retained_json='[]',discovery=0,discovery_retained_prefix='',discovery_retained_json='[]',
revision=revision+1,changed_at=?,changed_by=? WHERE id=1`,
		mqttChangeTime(&at), actor.Username); err != nil {
		return false, err
	}
	if err := mqttAudit(ctx, tx, MQTTRemovedEvent, actor, map[string]any{"was_publishing": enabled == 1, "had_discovery": discovery == 1}); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit MQTT removal: %w", err)
	}
	return true, nil
}

// SetMQTTEnabled turns publishing on or off for the acting owner, with its
// audit row in the same transaction. Turning it on needs a saved broker, a
// confirmation that still holds (mqttOwnerTx) and expectedRevision equal to
// the setting's revision, so a confirmation given for one broker cannot turn
// on another saved meanwhile (ErrMQTTStale). Turning it off needs only an
// enabled owner and ignores expectedRevision. A request that changes nothing
// writes nothing and reports changed=false.
func (db *DB) SetMQTTEnabled(ctx context.Context, actor AccountActor, credential string, confirmedUntil time.Time,
	enabled bool, expectedRevision int64) (MQTTSetting, bool, error) {
	tx, actor, err := db.mqttOwnerTx(ctx, actor, credential, confirmedUntil, enabled)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	defer tx.Rollback()
	current, err := db.mqttSettingOn(ctx, tx)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	if current.Config == nil {
		if enabled {
			return MQTTSetting{}, false, ErrMQTTNotConfigured
		}
		return current, false, nil
	}
	if enabled && current.Revision != expectedRevision {
		return MQTTSetting{}, false, ErrMQTTStale
	}
	if current.Enabled == enabled {
		return current, false, nil
	}
	now := mqttChangeTime(current.ChangedAt)
	flag := 0
	event := MQTTDisabledEvent
	if enabled {
		flag, event = 1, MQTTEnabledEvent
	}
	if _, err := execRows(ctx, tx, 1, "save MQTT publishing setting",
		`UPDATE controller_mqtt_config SET enabled=?,revision=revision+1,changed_at=?,changed_by=? WHERE id=1`, flag, now, actor.Username); err != nil {
		return MQTTSetting{}, false, err
	}
	if err := mqttAudit(ctx, tx, event, actor, map[string]any{
		"enabled": enabled, "host": current.Config.Host, "port": current.Config.Port, "topic_prefix": current.Config.TopicPrefix,
	}); err != nil {
		return MQTTSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MQTTSetting{}, false, fmt.Errorf("store: commit MQTT publishing setting: %w", err)
	}
	current.Enabled, current.Revision, current.ChangedAt, current.ChangedBy = enabled, current.Revision+1, &now, actor.Username
	return current, true, nil
}

// MQTTDiscoveryChange is one change of Home Assistant discovery: whether it
// is on, and its prefix ("" for the default). ExpectedRevision is the
// revision the confirmation was shown for.
type MQTTDiscoveryChange struct {
	Enabled          bool
	Prefix           string
	ExpectedRevision int64
}

// SetMQTTDiscovery turns Home Assistant discovery on or off and sets its
// prefix for the acting owner, each change with its own audit row in the
// same transaction. Like publishing, turning it on or changing the prefix
// needs a saved broker, a confirmation that still holds and the revision
// the confirmation was shown for (ErrMQTTStale); turning it off alone needs
// only an enabled owner. The controller's identifier part is made the first
// time discovery is turned on and kept afterwards. A request that changes
// nothing writes nothing and reports changed=false.
func (db *DB) SetMQTTDiscovery(ctx context.Context, actor AccountActor, credential string, confirmedUntil time.Time,
	change MQTTDiscoveryChange) (MQTTSetting, bool, error) {
	prefix, err := integrations.NormalizeMQTTDiscoveryPrefix(change.Prefix)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	tx, actor, err := db.mqttOwnerTx(ctx, actor, "", time.Time{}, false)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	defer tx.Rollback()
	current, err := db.mqttSettingOn(ctx, tx)
	if err != nil {
		return MQTTSetting{}, false, err
	}
	prefixChanged := prefix != current.DiscoveryPrefix
	switched := change.Enabled != current.Discovery
	if !prefixChanged && !switched {
		return current, false, nil
	}
	if change.Enabled || prefixChanged {
		if current.Config == nil {
			return MQTTSetting{}, false, ErrMQTTNotConfigured
		}
		if current.Revision != change.ExpectedRevision {
			return MQTTSetting{}, false, ErrMQTTStale
		}
		if err := checkMQTTCredential(ctx, tx, actor, credential, confirmedUntil); err != nil {
			return MQTTSetting{}, false, err
		}
	}
	node := current.DiscoveryNode
	if change.Enabled && node == "" {
		if node, err = newDiscoveryNode(); err != nil {
			return MQTTSetting{}, false, err
		}
	}
	flag := 0
	if change.Enabled {
		flag = 1
	}
	now := mqttChangeTime(current.ChangedAt)
	if _, err := execRows(ctx, tx, 1, "save MQTT discovery setting", `UPDATE controller_mqtt_config
SET discovery=?,discovery_prefix=?,discovery_node=?,revision=revision+1,changed_at=?,changed_by=? WHERE id=1`,
		flag, prefix, node, now, actor.Username); err != nil {
		return MQTTSetting{}, false, err
	}
	if switched {
		event := MQTTDiscoveryDisabledEvent
		if change.Enabled {
			event = MQTTDiscoveryEnabledEvent
		}
		if err := mqttAudit(ctx, tx, event, actor, map[string]any{
			"discovery": change.Enabled, "discovery_prefix": prefix, "publishing": current.Enabled,
		}); err != nil {
			return MQTTSetting{}, false, err
		}
	}
	if prefixChanged {
		if err := mqttAudit(ctx, tx, MQTTDiscoveryPrefixEvent, actor, map[string]any{
			"from": current.DiscoveryPrefix, "to": prefix, "discovery": change.Enabled, "publishing": current.Enabled,
		}); err != nil {
			return MQTTSetting{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return MQTTSetting{}, false, fmt.Errorf("store: commit MQTT discovery setting: %w", err)
	}
	current.Discovery, current.DiscoveryPrefix, current.DiscoveryNode = change.Enabled, prefix, node
	current.Revision, current.ChangedAt, current.ChangedBy = current.Revision+1, &now, actor.Username
	return current, true, nil
}

// mqttChangeTime is now, but always after the last change, so every change
// moves changed_at and a form opened before it is recognised as stale.
func mqttChangeTime(last *int64) int64 {
	now := time.Now().Unix()
	if last != nil && now <= *last {
		now = *last + 1
	}
	return now
}

// mqttPauseAudit records publishing or discovery turned off by a restore
// step rather than by an owner.
func mqttPauseAudit(ctx context.Context, tx *sql.Tx, event, reason string) error {
	detail := map[string]any{"enabled": false, "reason": reason}
	if event == MQTTDiscoveryDisabledEvent {
		detail = map[string]any{"discovery": false, "reason": reason}
	}
	audit, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "warning", Event: event, Detail: detail})
	if err != nil {
		return fmt.Errorf("store: build MQTT pause audit: %w", err)
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(audit, encoded)...); err != nil {
		return fmt.Errorf("store: append MQTT pause audit: %w", err)
	}
	return nil
}

// PausePortableRestoreMQTT applies only to the disposable restored database.
// Copying a controller must not copy permission to publish to the owner's
// broker, nor its client identifier: a copy turned on while the original
// still publishes would make the broker drop one of the two sessions. The
// broker settings are kept, with a new identifier, for the owner to turn
// publishing on again. Discovery is turned off and its identifier part and
// record are emptied, also when the broker was removed before the backup
// (removal keeps the identifier part): a copy must neither take over the
// original's Home Assistant entities nor clear them.
func (db *DB) PausePortableRestoreMQTT(ctx context.Context) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var blob []byte
	var enabled, discovery int
	err = tx.QueryRowContext(ctx, `SELECT config_enc,enabled,discovery FROM controller_mqtt_config WHERE id=1`).
		Scan(&blob, &enabled, &discovery)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("store: MQTT recovery configuration could not be read")
	}
	if blob != nil {
		config, err := db.decodeMQTTConfig(blob)
		if err != nil {
			return err
		}
		old := config.ClientID
		for config.ClientID == old {
			config.ClientID = ""
			if err := config.Normalize(); err != nil {
				return err
			}
		}
		plain, err := json.Marshal(config)
		if err != nil {
			return errors.New("store: MQTT configuration could not be encoded")
		}
		defer clear(plain)
		if blob, err = db.protector.Seal(plain, secretAAD(mqttConfigAAD)); err != nil {
			return errors.New("store: MQTT configuration could not be encrypted")
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE controller_mqtt_config SET config_enc=?,enabled=0,discovery=0,discovery_node='',
discovery_retained_prefix='',discovery_retained_json='[]',revision=revision+1 WHERE id=1`, blob); err != nil {
		return err
	}
	if enabled == 1 {
		if err := mqttPauseAudit(ctx, tx, MQTTDisabledEvent, "portable_restore"); err != nil {
			return err
		}
	}
	if discovery == 1 {
		if err := mqttPauseAudit(ctx, tx, MQTTDiscoveryDisabledEvent, "portable_restore"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pauseMQTTOffline turns MQTT publishing and Home Assistant discovery off in
// a stopped controller's database, each with its audit row, and empties
// discovery's identifier part and record. A filesystem copy otherwise starts
// publishing again, with the copied account and client identifier, as soon
// as a controller starts on it; and once discovery is on again it would
// announce under the original's identifiers, or clear the original's
// devices. It opens no keyring: these columns are plain. It reports whether
// publishing or discovery had been on.
func pauseMQTTOffline(ctx context.Context, sqldb *sql.DB) (bool, error) {
	tx, err := sqldb.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin MQTT pause: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var enabled, discovery int
	err = tx.QueryRowContext(ctx, `SELECT enabled,discovery FROM controller_mqtt_config WHERE id=1`).Scan(&enabled, &discovery)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read MQTT setting: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE controller_mqtt_config SET enabled=0,discovery=0,discovery_node='',
discovery_retained_prefix='',discovery_retained_json='[]',revision=revision+1 WHERE id=1`); err != nil {
		return false, fmt.Errorf("store: pause MQTT publishing: %w", err)
	}
	if enabled == 1 {
		if err := mqttPauseAudit(ctx, tx, MQTTDisabledEvent, "offline_recovery"); err != nil {
			return false, err
		}
	}
	if discovery == 1 {
		if err := mqttPauseAudit(ctx, tx, MQTTDiscoveryDisabledEvent, "offline_recovery"); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit MQTT pause: %w", err)
	}
	return enabled == 1 || discovery == 1, nil
}

// validateRecoveryMQTT checks the MQTT row of a database about to be
// restored as the settings loader will read it, a removed broker's
// included.
func validateRecoveryMQTT(ctx context.Context, tx *sql.Tx, db *DB) error {
	var blob []byte
	var discovery int
	var prefix, node, retainedPrefix, retained string
	err := tx.QueryRowContext(ctx, `SELECT config_enc,discovery,discovery_prefix,discovery_node,discovery_retained_prefix,
discovery_retained_json FROM controller_mqtt_config WHERE id=1`).Scan(&blob, &discovery, &prefix, &node, &retainedPrefix, &retained)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("store: MQTT recovery configuration could not be read")
	}
	if _, err := validMQTTDiscoveryColumns(discovery, prefix, node, retainedPrefix, retained, blob != nil); err != nil {
		return err
	}
	if blob == nil {
		return nil
	}
	_, err = db.decodeMQTTConfig(blob)
	return err
}
