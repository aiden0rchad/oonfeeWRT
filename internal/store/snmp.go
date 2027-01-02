package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

// Audit events of the owner's SNMP targets. None carries the community.
const (
	SNMPTargetAddedEvent   = "integration.snmp.added"
	SNMPTargetChangedEvent = "integration.snmp.changed"
	SNMPTargetRemovedEvent = "integration.snmp.removed"
	SNMPPausedEvent        = "integration.snmp.paused"
)

// ErrSNMPTargetChanged refuses a change made from a form opened before
// another change of the same target, or its removal.
var ErrSNMPTargetChanged = errors.New("store: the SNMP target changed since it was read")

// ErrSNMPTargetLimit refuses a target over integrations.MaxSNMPTargets.
var ErrSNMPTargetLimit = errors.New("store: the SNMP target limit is reached")

// SNMPTarget is one saved target. Config is nil when it cannot be decrypted,
// so an owner can still remove it.
type SNMPTarget struct {
	ID        int64
	Config    *integrations.SNMPConfig
	Enabled   bool
	Revision  int64
	ChangedAt int64
	ChangedBy string
}

func (db *DB) sealSNMPConfig(id int64, config integrations.SNMPConfig) ([]byte, error) {
	plain, err := json.Marshal(config)
	if err != nil || db.protector == nil {
		return nil, errors.New("store: the SNMP target could not be encrypted")
	}
	blob, err := db.protector.Seal(plain, secretAAD("snmp-target", strconv.FormatInt(id, 10)))
	if err != nil || len(blob) > 16384 {
		return nil, errors.New("store: the SNMP target could not be encrypted")
	}
	return blob, nil
}

func (db *DB) openSNMPConfig(id int64, blob []byte) (*integrations.SNMPConfig, error) {
	if len(blob) == 0 || len(blob) > 16384 {
		return nil, errors.New("store: SNMP target ciphertext is invalid")
	}
	plain, err := db.openText(blob, secretAAD("snmp-target", strconv.FormatInt(id, 10)), "SNMP target")
	if err != nil {
		return nil, errors.New("store: the SNMP target could not be authenticated")
	}
	var config integrations.SNMPConfig
	if json.Unmarshal([]byte(plain), &config) != nil || config.Normalize() != nil {
		return nil, errors.New("store: the SNMP target is invalid")
	}
	return &config, nil
}

// SNMPTargets lists the saved targets, oldest first.
func (db *DB) SNMPTargets(ctx context.Context) ([]SNMPTarget, error) {
	return db.snmpTargetsOn(ctx, db.sql)
}

func (db *DB) snmpTargetsOn(ctx context.Context, q rowsQuerier) ([]SNMPTarget, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,config_enc,enabled,revision,changed_at,changed_by FROM snmp_targets ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: read SNMP targets: %w", err)
	}
	defer rows.Close()
	out := []SNMPTarget{}
	for rows.Next() {
		var target SNMPTarget
		var blob []byte
		var enabled int
		if err := rows.Scan(&target.ID, &blob, &enabled, &target.Revision, &target.ChangedAt, &target.ChangedBy); err != nil {
			return nil, fmt.Errorf("store: read SNMP targets: %w", err)
		}
		target.Enabled = enabled == 1
		target.Config, _ = db.openSNMPConfig(target.ID, blob)
		out = append(out, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read SNMP targets: %w", err)
	}
	return out, nil
}

// AddSNMPTarget saves a new target and returns its id.
func (db *DB) AddSNMPTarget(ctx context.Context, config integrations.SNMPConfig, enabled bool, actor string) (int64, error) {
	if err := config.Normalize(); err != nil {
		return 0, err
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin SNMP target: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM snmp_targets`).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count SNMP targets: %w", err)
	}
	if count >= integrations.MaxSNMPTargets {
		return 0, ErrSNMPTargetLimit
	}
	// The ciphertext is bound to the id, which exists only once the row does.
	result, err := tx.ExecContext(ctx, `INSERT INTO snmp_targets (config_enc,enabled,revision,changed_at,changed_by) VALUES (x'00',?,1,?,?)`,
		enabled, time.Now().Unix(), actor)
	if err != nil {
		return 0, fmt.Errorf("store: add SNMP target: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: add SNMP target: %w", err)
	}
	blob, err := db.sealSNMPConfig(id, config)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE snmp_targets SET config_enc=? WHERE id=?`, blob, id); err != nil {
		return 0, fmt.Errorf("store: add SNMP target: %w", err)
	}
	if err := auditSNMP(ctx, tx, SNMPTargetAddedEvent, id, map[string]any{"actor": actor, "enabled": enabled}); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit SNMP target: %w", err)
	}
	return id, nil
}

// SaveSNMPTarget replaces a target the caller read at revision.
func (db *DB) SaveSNMPTarget(ctx context.Context, id, revision int64, config integrations.SNMPConfig, enabled bool, actor string) error {
	if err := config.Normalize(); err != nil {
		return err
	}
	blob, err := db.sealSNMPConfig(id, config)
	if err != nil {
		return err
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin SNMP target: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM snmp_targets WHERE id=? AND revision=?`, id, revision).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSNMPTargetChanged
	}
	if err != nil {
		return fmt.Errorf("store: read SNMP target: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE snmp_targets SET config_enc=?,enabled=?,revision=revision+1,changed_at=?,changed_by=? WHERE id=?`,
		blob, enabled, time.Now().Unix(), actor, id); err != nil {
		return fmt.Errorf("store: save SNMP target: %w", err)
	}
	if err := auditSNMP(ctx, tx, SNMPTargetChangedEvent, id, map[string]any{"actor": actor, "enabled": enabled}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit SNMP target: %w", err)
	}
	return nil
}

// DeleteSNMPTarget removes a target the caller read at revision.
func (db *DB) DeleteSNMPTarget(ctx context.Context, id, revision int64, actor string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin SNMP target removal: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	result, err := tx.ExecContext(ctx, `DELETE FROM snmp_targets WHERE id=? AND revision=?`, id, revision)
	if err != nil {
		return fmt.Errorf("store: remove SNMP target: %w", err)
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrSNMPTargetChanged
	}
	if err := auditSNMP(ctx, tx, SNMPTargetRemovedEvent, id, map[string]any{"actor": actor}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit SNMP target removal: %w", err)
	}
	return nil
}

func auditSNMP(ctx context.Context, tx *sql.Tx, name string, id int64, detail map[string]any) error {
	if id > 0 {
		detail["target_id"] = id
	}
	event, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: name, Detail: detail})
	if err != nil {
		return fmt.Errorf("store: build SNMP audit event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(event, encoded)...); err != nil {
		return fmt.Errorf("store: append SNMP audit event: %w", err)
	}
	return nil
}

// pauseSNMPOn turns every target off with one audit row, for a copy of a
// controller's database: a copy must not carry the owner's permission to poll
// with the saved communities. It reports whether any had been on.
func pauseSNMPOn(ctx context.Context, tx *sql.Tx, reason string) (bool, error) {
	result, err := tx.ExecContext(ctx, `UPDATE snmp_targets SET enabled=0,revision=revision+1 WHERE enabled=1`)
	if err != nil {
		return false, fmt.Errorf("store: pause SNMP targets: %w", err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return false, nil
	}
	return true, auditSNMP(ctx, tx, SNMPPausedEvent, 0, map[string]any{"targets": n, "reason": reason})
}

// PausePortableRestoreSNMP applies only to the disposable restored database.
// The targets are kept, for the owner to turn on again.
func (db *DB) PausePortableRestoreSNMP(ctx context.Context) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := pauseSNMPOn(ctx, tx, "portable_restore"); err != nil {
		return err
	}
	return tx.Commit()
}

func pauseSNMPOffline(ctx context.Context, sqldb *sql.DB) (bool, error) {
	tx, err := sqldb.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin SNMP pause: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	paused, err := pauseSNMPOn(ctx, tx, "offline_recovery")
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit SNMP pause: %w", err)
	}
	return paused, nil
}

// validateRecoverySNMP opens every stored target inside the recovery snapshot.
func validateRecoverySNMP(ctx context.Context, tx *sql.Tx, db *DB) error {
	targets, err := db.snmpTargetsOn(ctx, tx)
	if err != nil {
		return errors.New("store: SNMP recovery targets could not be read")
	}
	for _, target := range targets {
		if target.Config == nil {
			return errors.New("store: an SNMP recovery target could not be opened")
		}
	}
	return nil
}
