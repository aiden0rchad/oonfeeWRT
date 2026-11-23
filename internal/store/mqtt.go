package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

// Audit events of MQTT publishing (D31): the owner saving or removing the
// broker connection, and turning publishing on or off. Each commits with the
// change it records.
const (
	MQTTConfiguredEvent = "integration.mqtt.configured"
	MQTTRemovedEvent    = "integration.mqtt.removed"
	MQTTEnabledEvent    = "integration.mqtt.enabled"
	MQTTDisabledEvent   = "integration.mqtt.disabled"
)

const mqttConfigAAD = "mqtt-config"

// MQTTSetting is the owner's MQTT connection. Config is nil when none is
// saved; Enabled is false then. Revision moves on every change, removal
// included, and is 0 only before the first save. ChangedAt is unix seconds.
// Retained lists the devices whose state is retained on that broker.
type MQTTSetting struct {
	Config    *integrations.MQTTConfig
	Enabled   bool
	Revision  int64
	ChangedAt *int64
	ChangedBy string
	Retained  []int64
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
	var enabled int
	var at int64
	var retained string
	var setting MQTTSetting
	err := q.QueryRowContext(ctx, `SELECT config_enc,enabled,revision,changed_at,changed_by,retained_json FROM controller_mqtt_config WHERE id=1`).
		Scan(&blob, &enabled, &setting.Revision, &at, &setting.ChangedBy, &retained)
	if errors.Is(err, sql.ErrNoRows) {
		return MQTTSetting{}, nil
	}
	if err != nil {
		return MQTTSetting{}, errors.New("store: MQTT configuration could not be read")
	}
	setting.ChangedAt = &at
	if blob == nil {
		// Removed: only the revision and who removed it remain.
		return setting, nil
	}
	config, err := db.decodeMQTTConfig(blob)
	if err != nil {
		return MQTTSetting{}, err
	}
	if json.Unmarshal([]byte(retained), &setting.Retained) != nil || len(setting.Retained) > maxMQTTRetained {
		return MQTTSetting{}, errors.New("store: the MQTT retained device list is invalid")
	}
	setting.Config, setting.Enabled = config, enabled == 1
	return setting, nil
}

// maxMQTTRetained matches the publisher's DeviceQueueLimit.
const maxMQTTRetained = 4096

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
		if !time.Now().Before(confirmedUntil) {
			tx.Rollback()
			return nil, actor, ErrMQTTCredentialChanged
		}
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT pass_hash FROM admins WHERE id=?`, actor.AdminID).Scan(&current); err != nil {
			tx.Rollback()
			return nil, actor, fmt.Errorf("store: read MQTT actor credential: %w", err)
		}
		if credential == "" || subtle.ConstantTimeCompare([]byte(current), []byte(credential)) != 1 {
			tx.Rollback()
			return nil, actor, ErrMQTTCredentialChanged
		}
	}
	return tx, actor, nil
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
	now := mqttChangeTime(before.ChangedAt)
	revision := before.Revision + 1
	if _, err := execRows(ctx, tx, 1, "save MQTT configuration", `INSERT INTO controller_mqtt_config (id,config_enc,enabled,revision,changed_at,changed_by,retained_json) VALUES (1,?,0,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET config_enc=excluded.config_enc,revision=excluded.revision,changed_at=excluded.changed_at,changed_by=excluded.changed_by,retained_json=excluded.retained_json`,
		blob, revision, now, actor.Username, string(retainedJSON)); err != nil {
		return MQTTSetting{}, false, err
	}
	passwordChanged := before.Config == nil || before.Config.Password != config.Password
	if err := mqttAudit(ctx, tx, MQTTConfiguredEvent, actor, map[string]any{
		"host": config.Host, "port": config.Port, "tls": config.TLS, "pinned": config.TLSFingerprint != "",
		"topic_prefix": config.TopicPrefix, "has_username": config.Username != "", "password_changed": passwordChanged,
		"publishing": before.Enabled,
	}); err != nil {
		return MQTTSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MQTTSetting{}, false, fmt.Errorf("store: commit MQTT configuration: %w", err)
	}
	return MQTTSetting{Config: &config, Enabled: before.Enabled, Revision: revision, ChangedAt: &now, ChangedBy: actor.Username,
		Retained: retained}, true, nil
}

// DeleteMQTTConfig removes the broker connection, which also stops
// publishing, with its audit row. The row stays, without the sealed
// settings, so its revision keeps moving forward. Removing nothing writes
// nothing and reports false.
func (db *DB) DeleteMQTTConfig(ctx context.Context, actor AccountActor) (bool, error) {
	tx, actor, err := db.mqttOwnerTx(ctx, actor, "", time.Time{}, false)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var enabled int
	var at int64
	err = tx.QueryRowContext(ctx, `SELECT enabled,changed_at FROM controller_mqtt_config WHERE id=1 AND config_enc IS NOT NULL`).Scan(&enabled, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read MQTT setting: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "remove MQTT configuration", `UPDATE controller_mqtt_config
SET config_enc=NULL,enabled=0,retained_json='[]',revision=revision+1,changed_at=?,changed_by=? WHERE id=1`,
		mqttChangeTime(&at), actor.Username); err != nil {
		return false, err
	}
	if err := mqttAudit(ctx, tx, MQTTRemovedEvent, actor, map[string]any{"was_publishing": enabled == 1}); err != nil {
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

// mqttChangeTime is now, but always after the last change, so every change
// moves changed_at and a form opened before it is recognised as stale.
func mqttChangeTime(last *int64) int64 {
	now := time.Now().Unix()
	if last != nil && now <= *last {
		now = *last + 1
	}
	return now
}

// mqttPauseAudit records publishing turned off by a restore step rather than
// by an owner.
func mqttPauseAudit(ctx context.Context, tx *sql.Tx, reason string) error {
	audit, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "warning", Event: MQTTDisabledEvent,
		Detail: map[string]any{"enabled": false, "reason": reason}})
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
// publishing on again.
func (db *DB) PausePortableRestoreMQTT(ctx context.Context) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var blob []byte
	var enabled int
	err = tx.QueryRowContext(ctx, `SELECT config_enc,enabled FROM controller_mqtt_config WHERE id=1 AND config_enc IS NOT NULL`).Scan(&blob, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("store: MQTT recovery configuration could not be read")
	}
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
	sealed, err := db.protector.Seal(plain, secretAAD(mqttConfigAAD))
	if err != nil {
		return errors.New("store: MQTT configuration could not be encrypted")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE controller_mqtt_config SET config_enc=?,enabled=0,revision=revision+1 WHERE id=1`, sealed); err != nil {
		return err
	}
	if enabled == 1 {
		if err := mqttPauseAudit(ctx, tx, "portable_restore"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pauseMQTTOffline turns MQTT publishing off in a stopped controller's
// database, with its audit row. A filesystem copy otherwise starts
// publishing again, with the copied account and client identifier, as soon
// as a controller starts on it. It opens no keyring: enabled is plain.
func pauseMQTTOffline(ctx context.Context, sqldb *sql.DB) (bool, error) {
	tx, err := sqldb.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin MQTT pause: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.ExecContext(ctx, `UPDATE controller_mqtt_config SET enabled=0,revision=revision+1 WHERE id=1 AND enabled=1`)
	if err != nil {
		return false, fmt.Errorf("store: pause MQTT publishing: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: pause MQTT publishing: %w", err)
	}
	if n == 1 {
		if err := mqttPauseAudit(ctx, tx, "offline_recovery"); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit MQTT pause: %w", err)
	}
	return n == 1, nil
}

func validateRecoveryMQTT(ctx context.Context, tx *sql.Tx, db *DB) error {
	var blob []byte
	err := tx.QueryRowContext(ctx, `SELECT config_enc FROM controller_mqtt_config WHERE id=1 AND config_enc IS NOT NULL`).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("store: MQTT recovery configuration could not be read")
	}
	_, err = db.decodeMQTTConfig(blob)
	return err
}
