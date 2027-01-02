package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

const integrationSchemaSQL = `CREATE TABLE IF NOT EXISTS controller_adguard_config (
 id INTEGER PRIMARY KEY CHECK (id=1),
 config_enc BLOB NOT NULL CHECK (length(config_enc)>0 AND length(config_enc)<=16384)
)`

func (db *DB) LoadAdGuardConfig(ctx context.Context) (*integrations.AdGuardConfig, error) {
	var blob []byte
	err := db.sql.QueryRowContext(ctx, `SELECT config_enc FROM controller_adguard_config WHERE id=1`).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("store: integration configuration could not be read")
	}
	return db.decodeAdGuardConfig(blob)
}

func (db *DB) decodeAdGuardConfig(blob []byte) (*integrations.AdGuardConfig, error) {
	if len(blob) == 0 || len(blob) > 16384 {
		return nil, errors.New("store: integration ciphertext is invalid")
	}
	plain, err := db.openText(blob, secretAAD("adguard-config"), "AdGuard Home configuration")
	if err != nil {
		return nil, errors.New("store: integration configuration could not be authenticated")
	}
	var config integrations.AdGuardConfig
	if json.Unmarshal([]byte(plain), &config) != nil || config.Normalize() != nil {
		return nil, errors.New("store: integration configuration is invalid")
	}
	return &config, nil
}

// ErrAdGuardConnectionChanged refuses a connection save or removal made from
// a form opened before another change of the AdGuard Home settings: the
// connection, or the history schedule, changed since (revision).
var ErrAdGuardConnectionChanged = errors.New("store: the AdGuard Home settings changed since they were read")

// SaveAdGuardConfig saves the connection. revision is the AdGuard Home
// history revision (AdGuardHistorySetting.Revision) the owner's form was
// opened with; a stale one writes nothing and returns
// ErrAdGuardConnectionChanged.
func (db *DB) SaveAdGuardConfig(ctx context.Context, config integrations.AdGuardConfig, actor string, revision int64) error {
	if err := config.Normalize(); err != nil {
		return err
	}
	return db.writeAdGuardConfig(ctx, &config, actor, revision)
}

// DeleteAdGuardConfig removes the connection, under the same revision check
// as SaveAdGuardConfig.
func (db *DB) DeleteAdGuardConfig(ctx context.Context, actor string, revision int64) error {
	return db.writeAdGuardConfig(ctx, nil, actor, revision)
}

// newAdGuardSourceID is an opaque identifier of one AdGuard Home server
// origin: it says which connection stored hours belong to without naming the
// server.
func newAdGuardSourceID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// sealAdGuardConfig encrypts the connection for controller_adguard_config.
func (db *DB) sealAdGuardConfig(config *integrations.AdGuardConfig) ([]byte, error) {
	plain, err := json.Marshal(config)
	if err != nil {
		return nil, errors.New("store: integration configuration could not be encoded")
	}
	defer clear(plain)
	blob, err := db.protector.Seal(plain, secretAAD("adguard-config"))
	if err != nil {
		return nil, errors.New("store: integration configuration could not be encrypted")
	}
	return blob, nil
}

// writeAdGuardConfig saves (config set) or removes (nil) the connection.
// Stored AdGuard Home history belongs to the server it was read from, which
// the connection's SourceID and the schedule's source_id both name: saving
// the same origin (in canonical form) keeps the SourceID and the hours;
// removing the connection, or saving another origin (or replacing one that
// cannot be decrypted), gives a new SourceID, deletes the stored hours and
// clears the last poll's status in the same transaction, and the audit row
// says how many hours. The schedule's revision moves either way, creating
// its row if needed, so a poll in flight stores nothing and a form opened
// before this change is refused.
func (db *DB) writeAdGuardConfig(ctx context.Context, config *integrations.AdGuardConfig, actor string, revision int64) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("store: integration configuration could not be saved")
	}
	defer tx.Rollback()
	current, err := adguardHistorySettingOn(ctx, tx)
	if err != nil {
		return errors.New("store: integration configuration could not be saved")
	}
	if current.Revision != revision {
		return ErrAdGuardConnectionChanged
	}
	sameServer := false
	var blob []byte
	if config != nil {
		var before []byte
		switch err := tx.QueryRowContext(ctx, `SELECT config_enc FROM controller_adguard_config WHERE id=1`).Scan(&before); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return errors.New("store: integration configuration could not be saved")
		default:
			if previous, err := db.decodeAdGuardConfig(before); err == nil && previous.URL == config.URL && previous.SourceID != "" &&
				previous.SourceID == current.SourceID {
				sameServer = true
				config.SourceID = previous.SourceID
			}
		}
		if !sameServer {
			config.SourceID = newAdGuardSourceID()
		}
		if blob, err = db.sealAdGuardConfig(config); err != nil {
			return err
		}
	}
	action := "integration.adguard.configured"
	var source any
	if blob == nil {
		action = "integration.adguard.removed"
		_, err = tx.ExecContext(ctx, `DELETE FROM controller_adguard_config WHERE id=1`)
	} else {
		source = config.SourceID
		_, err = tx.ExecContext(ctx, `INSERT INTO controller_adguard_config(id,config_enc) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET config_enc=excluded.config_enc`, blob)
	}
	if err != nil {
		return errors.New("store: integration configuration could not be saved")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO adguard_history_setting (id,enabled,interval_s,revision,changed_by,source_id)
VALUES (1,0,?,1,'',?) ON CONFLICT(id) DO UPDATE SET revision=revision+1,source_id=excluded.source_id`,
		DefaultAdGuardHistoryInterval, source); err != nil {
		return errors.New("store: integration configuration could not be saved")
	}
	// Removing the connection also turns the schedule off, with its own
	// audit row.
	if blob == nil {
		if err := adguardHistoryOffOn(ctx, tx, "connection_removed", actor); err != nil {
			return errors.New("store: integration configuration could not be saved")
		}
	}
	detail := map[string]string{"actor": actor}
	if !sameServer {
		res, err := tx.ExecContext(ctx, `DELETE FROM adguard_history`)
		if err != nil {
			return errors.New("store: integration configuration could not be saved")
		}
		if cleared, _ := res.RowsAffected(); cleared > 0 {
			detail["history_hours_cleared"] = strconv.FormatInt(cleared, 10)
		}
		// The last poll was of the server this replaces: its outcome is not the
		// new server's. With no attempt recorded, the next poll is due at once.
		if _, err := tx.ExecContext(ctx, `UPDATE adguard_history_setting SET last_attempt_at=NULL,last_success_at=NULL,last_outcome=NULL WHERE id=1`); err != nil {
			return errors.New("store: integration configuration could not be saved")
		}
	}
	event, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: action, Detail: detail})
	if err != nil {
		return errors.New("store: integration change could not be audited")
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(event, encoded)...); err != nil {
		return errors.New("store: integration change could not be audited")
	}
	return tx.Commit()
}

// errAdGuardHistoryUnbound refuses a recovered database whose AdGuard Home
// history or schedule is not bound to its saved connection.
var errAdGuardHistoryUnbound = errors.New("store: the AdGuard Home history does not belong to the saved AdGuard Home connection")

// errAdGuardHistoryRows refuses recovered AdGuard Home hours that the poller
// could never have written.
var errAdGuardHistoryRows = errors.New("store: the recovered AdGuard Home history holds a row that is not a completed hour's aggregate counts")

// validateRecoveryIntegrations checks the AdGuard Home connection decrypts,
// and that stored history and a schedule that is on belong to it: their
// source_id is the connection's SourceID. Hours or a schedule left on with
// no source, or with another connection's, would let a re-enabled schedule
// mix two servers' counts or poll a server nobody consented to. Every hour
// must also be what a poll writes: four integers (the table is not STRICT,
// so a column could hold text), an hour that had ended, by the controller's
// clock plus the 5-minute skew allowance, when it was read and by now. An
// hour from the future would otherwise keep its first reading for good.
func (db *DB) validateRecoveryIntegrations(ctx context.Context, tx *sql.Tx) error {
	var config *integrations.AdGuardConfig
	var blob []byte
	err := tx.QueryRowContext(ctx, `SELECT config_enc FROM controller_adguard_config WHERE id=1`).Scan(&blob)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return errors.New("store: integration recovery configuration could not be read")
	default:
		if config, err = db.decodeAdGuardConfig(blob); err != nil {
			return err
		}
	}
	setting, err := adguardHistorySettingOn(ctx, tx)
	if err != nil {
		return err
	}
	var hours, bad int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),
 COALESCE(SUM(typeof(hour)!='integer' OR typeof(queries)!='integer' OR typeof(blocked)!='integer' OR typeof(observed_at)!='integer'
  OR hour+3600>observed_at+300 OR hour+3600>?+300),0)
FROM adguard_history`, time.Now().Unix()).Scan(&hours, &bad); err != nil {
		return errors.New("store: integration recovery history could not be read")
	}
	if bad > 0 {
		return errAdGuardHistoryRows
	}
	if setting.SourceID == "" {
		if hours > 0 || setting.Enabled {
			return errAdGuardHistoryUnbound
		}
	} else if config == nil || config.SourceID != setting.SourceID {
		return errAdGuardHistoryUnbound
	}
	if err := validateRecoverySNMP(ctx, tx, db); err != nil {
		return err
	}
	return validateRecoveryMQTT(ctx, tx, db)
}
