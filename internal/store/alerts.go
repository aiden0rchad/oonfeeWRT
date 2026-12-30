package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
)

// alertSchemaSQL bounds the state at alerts.MaxStateBytes; the v24
// attestation compares the two, so they cannot drift apart.
const alertSchemaSQL = `CREATE TABLE IF NOT EXISTS controller_alert_state (
 id INTEGER PRIMARY KEY CHECK (id=1),
 state_json BLOB NOT NULL CHECK (length(state_json)<=2162688)
)`

// alertStateHeadroomMigration (schema 31) rebuilds the table under the
// raised bound, keeping its one row. State stored under the old 2 MiB bound
// grows when it gains categories and urgency; the headroom lets it save.
var alertStateHeadroomMigration = []string{
	`CREATE TABLE controller_alert_state_v31 AS SELECT id, state_json FROM controller_alert_state`,
	`DROP TABLE controller_alert_state`,
	alertSchemaSQL,
	`INSERT INTO controller_alert_state(id,state_json) SELECT id, state_json FROM controller_alert_state_v31`,
	`DROP TABLE controller_alert_state_v31`,
}

func (db *DB) LoadAlertState(ctx context.Context) (alerts.PersistentState, error) {
	var state alerts.PersistentState
	var raw []byte
	err := db.sql.QueryRowContext(ctx, `SELECT state_json FROM controller_alert_state WHERE id=1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("store: read alert state: %w", err)
	}
	if len(raw) > alerts.MaxStateBytes || json.Unmarshal(raw, &state) != nil {
		return state, errors.New("store: alert state is invalid")
	}
	// State written before categories and urgency gains them here; the next
	// save persists the upgraded form.
	alerts.UpgradeState(&state)
	if err := alerts.ValidatePersistentState(state); err != nil {
		return state, err
	}
	return state, nil
}

func (db *DB) SaveAlertState(ctx context.Context, state alerts.PersistentState) error {
	raw, err := encodeAlertState(state)
	if err != nil {
		return err
	}
	if _, err := db.sql.ExecContext(ctx, saveAlertStateSQL, raw); err != nil {
		return fmt.Errorf("store: save alert state: %w", err)
	}
	return nil
}

// SaveAlertStateAudited saves the state and appends its audit record in one
// transaction, so a setting never changes without its record, nor the
// reverse.
func (db *DB) SaveAlertStateAudited(ctx context.Context, state alerts.PersistentState, audit alerts.Audit) error {
	raw, err := encodeAlertState(state)
	if err != nil {
		return err
	}
	now := time.Now()
	event, detail, err := normalizeEvent(Event{TS: now.Unix(), IngestedAt: now.UnixMilli(), Category: "audit",
		Severity: audit.Severity, Event: audit.Event, Detail: audit.Detail})
	if err != nil {
		return err
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin alert state save: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, saveAlertStateSQL, raw); err != nil {
		return fmt.Errorf("store: save alert state: %w", err)
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(event, detail)...); err != nil {
		return fmt.Errorf("store: audit alert state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit alert state save: %w", err)
	}
	return nil
}

const saveAlertStateSQL = `INSERT INTO controller_alert_state(id,state_json) VALUES(1,?)
 ON CONFLICT(id) DO UPDATE SET state_json=excluded.state_json`

func encodeAlertState(state alerts.PersistentState) ([]byte, error) {
	if err := alerts.ValidatePersistentState(state); err != nil {
		return nil, err
	}
	raw, err := alerts.EncodeState(&state)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return raw, nil
}

// PausePortableRestoreAlertDelivery applies only to the disposable restored
// database. Copying a controller must not copy permission to send notifications.
func (db *DB) PausePortableRestoreAlertDelivery(ctx context.Context) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.validateRecoveryAlerts(ctx, tx); err != nil {
		return err
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT state_json FROM controller_alert_state WHERE id=1`).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	} else if err != nil {
		return err
	}
	var state alerts.PersistentState
	if err := json.Unmarshal(raw, &state); err != nil {
		return errors.New("store: restored alert state is invalid")
	}
	alerts.UpgradeState(&state)
	alerts.PauseForRestore(&state)
	if err := alerts.ValidatePersistentState(state); err != nil {
		return err
	}
	raw, err = alerts.EncodeRestoredState(&state)
	if err != nil {
		return errors.New("store: restored alert state could not be encoded")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE controller_alert_state SET state_json=? WHERE id=1`, raw); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) validateRecoveryAlerts(ctx context.Context, q siteReader) error {
	var size int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(length(state_json)),0) FROM controller_alert_state`).Scan(&size); err != nil || size > alerts.MaxStateBytes {
		return errors.New("stored alert state bounds could not be verified")
	}
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT state_json FROM controller_alert_state WHERE id=1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("stored alert state could not be read")
	}
	var state alerts.PersistentState
	if json.Unmarshal(raw, &state) != nil {
		return errors.New("stored alert state failed validation")
	}
	alerts.UpgradeState(&state)
	if alerts.ValidatePersistentState(state) != nil {
		return errors.New("stored alert state failed validation")
	}
	// A restore rewrites the state (PausePortableRestoreAlertDelivery); the
	// rewritten form must fit too, so preview refuses what preparation would.
	paused := state
	paused.Rules = append([]alerts.RuleRecord(nil), state.Rules...)
	paused.Incidents = append([]alerts.Incident(nil), state.Incidents...)
	for i := range paused.Incidents {
		paused.Incidents[i].Channels = append([]alerts.ChannelOutcome(nil), state.Incidents[i].Channels...)
	}
	paused.Channels = append([]alerts.Channel(nil), state.Channels...)
	alerts.PauseForRestore(&paused)
	if _, err := alerts.EncodeRestoredState(&paused); err != nil {
		return errors.New("stored alert state would exceed its bound once restored")
	}
	if len(state.DestinationCiphertext) != 0 {
		plain, err := db.protector.Unseal(state.DestinationCiphertext, []byte(alerts.DestinationContext))
		if err != nil {
			return errors.New("stored alert destination failed authentication")
		}
		err = alerts.ValidateDestination(plain, state.Delivery.Host)
		clear(plain)
		if err != nil {
			return errors.New("stored alert destination failed validation")
		}
	}
	// Each channel's destination is sealed under its own ID and kind, so a
	// ciphertext moved to another channel fails authentication here.
	for _, c := range state.Channels {
		plain, err := db.protector.Unseal(c.Ciphertext, []byte(alerts.ChannelContext(c.ID, c.Kind)))
		if err != nil {
			return errors.New("stored alert channel failed authentication")
		}
		err = alerts.ValidateChannelSecret(plain, c.Kind, c.Status.Host, c.EndpointID)
		clear(plain)
		if err != nil {
			return errors.New("stored alert channel failed validation")
		}
	}
	// The VAPID private key is sealed under its public key, so it is never
	// paired with another one.
	if state.VAPIDPublicKey != "" {
		plain, err := db.protector.Unseal(state.VAPIDCiphertext, []byte(alerts.VAPIDContext(state.VAPIDPublicKey)))
		if err != nil {
			return errors.New("stored push key failed authentication")
		}
		err = alerts.ValidateVAPIDKey(plain, state.VAPIDPublicKey)
		clear(plain)
		if err != nil {
			return errors.New("stored push key failed validation")
		}
	}
	return nil
}
