package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

// Audit events of the owner's AdGuard Home history schedule (D32). Turning it
// on, turning it off and changing its interval each leave their own row.
const (
	AdGuardHistoryEnabledEvent  = "integration.adguard.history.enabled"
	AdGuardHistoryDisabledEvent = "integration.adguard.history.disabled"
	AdGuardHistoryIntervalEvent = "integration.adguard.history.interval_changed"
)

// DefaultAdGuardHistoryInterval is the poll interval of a schedule the owner
// never changed. Every allowed interval is at most six hours, so each
// completed hour is still inside the 24 hours a poll reads at least four
// times before it leaves that window.
const DefaultAdGuardHistoryInterval int64 = 3600

// DefaultAdGuardHistoryRetention keeps 90 days of hours: as long as AdGuard
// Home's own longest preset statistics window, and at most
// MaxAdGuardHistoryRows rows of four integers.
const DefaultAdGuardHistoryRetention = 90 * 24 * time.Hour

// MaxAdGuardHistoryRows is the most hours adguard_history holds: one per
// hour of retention. RecordAdGuardHistoryPoll refuses a batch that would pass
// it and recovery refuses a database that does.
const MaxAdGuardHistoryRows = int64(DefaultAdGuardHistoryRetention / time.Hour)

// AdGuardHistoryIntervalAllowed reports whether seconds is one of the poll
// intervals the schema accepts.
func AdGuardHistoryIntervalAllowed(seconds int64) bool {
	return seconds == 900 || seconds == 3600 || seconds == 21600
}

// Poll outcomes the schema accepts in last_outcome.
const (
	AdGuardHistoryOK             = "ok"
	AdGuardHistoryUnreachable    = "unreachable"
	AdGuardHistoryInvalid        = "invalid"
	AdGuardHistoryStatisticsOff  = "statistics_off"
	AdGuardHistoryDailyOnly      = "daily_only"
	AdGuardHistoryNoServerTime   = "no_server_time"
	AdGuardHistoryDeferred       = "deferred"
	AdGuardHistoryClockSkew      = "clock_skew"
	AdGuardHistoryWindowTooShort = "window_too_short"
)

func adguardHistoryOutcomeAllowed(outcome string) bool {
	switch outcome {
	case AdGuardHistoryOK, AdGuardHistoryUnreachable, AdGuardHistoryInvalid, AdGuardHistoryStatisticsOff,
		AdGuardHistoryDailyOnly, AdGuardHistoryNoServerTime, AdGuardHistoryDeferred, AdGuardHistoryClockSkew,
		AdGuardHistoryWindowTooShort:
		return true
	}
	return false
}

// AdGuardHistorySetting is the owner's schedule and its latest poll. Times
// are unix seconds; ChangedAt is nil while the owner never changed the
// schedule, which reads as off with the default interval. SourceID is the
// SourceID of the connection the stored hours belong to, empty when none.
type AdGuardHistorySetting struct {
	Enabled         bool
	IntervalSeconds int64
	Revision        int64
	ChangedAt       *int64
	ChangedBy       string
	SourceID        string
	LastAttemptAt   *int64
	LastSuccessAt   *int64
	LastOutcome     string
}

// AdGuardHour is one completed hour of AdGuard Home's per-hour counts. Hour
// is the hour's start in unix seconds.
type AdGuardHour struct {
	Hour    int64
	Queries int64
	Blocked int64
}

// ErrAdGuardHistoryNotConfigured refuses turning the schedule on while no
// AdGuard Home connection is saved.
var ErrAdGuardHistoryNotConfigured = errors.New("store: save an AdGuard Home connection before turning history on")

// ErrAdGuardHistoryConnectionUnreadable refuses turning the schedule on while
// the saved connection cannot be decrypted.
var ErrAdGuardHistoryConnectionUnreadable = errors.New("store: the saved AdGuard Home connection cannot be read")

// ErrAdGuardHistoryStale is RecordAdGuardHistoryPoll's refusal of a poll
// that started under a schedule or connection that has since changed, or
// while the schedule is off.
var ErrAdGuardHistoryStale = errors.New("store: the AdGuard Home history schedule changed during the poll")

// ErrAdGuardHistoryChanged is SetAdGuardHistory's refusal of a change made
// against a schedule revision that is no longer current: another owner, or a
// connection save or removal, changed it since the form was opened.
var ErrAdGuardHistoryChanged = errors.New("store: the AdGuard Home history schedule changed since it was read")

type adguardHistoryQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// AdGuardHistorySetting reads the schedule. No row means off.
func (db *DB) AdGuardHistorySetting(ctx context.Context) (AdGuardHistorySetting, error) {
	return adguardHistorySettingOn(ctx, db.sql)
}

func adguardHistorySettingOn(ctx context.Context, q adguardHistoryQueryer) (AdGuardHistorySetting, error) {
	setting := AdGuardHistorySetting{IntervalSeconds: DefaultAdGuardHistoryInterval}
	var enabled int
	var changedAt, attempt, success sql.NullInt64
	var source, outcome sql.NullString
	err := q.QueryRowContext(ctx, `SELECT enabled,interval_s,revision,changed_at,changed_by,source_id,last_attempt_at,last_success_at,last_outcome
FROM adguard_history_setting WHERE id=1`).Scan(&enabled, &setting.IntervalSeconds, &setting.Revision, &changedAt,
		&setting.ChangedBy, &source, &attempt, &success, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return setting, nil
	}
	if err != nil {
		return AdGuardHistorySetting{}, fmt.Errorf("store: read AdGuard history schedule: %w", err)
	}
	setting.Enabled = enabled == 1
	if changedAt.Valid {
		setting.ChangedAt = &changedAt.Int64
	}
	setting.SourceID = source.String
	if attempt.Valid {
		setting.LastAttemptAt = &attempt.Int64
	}
	if success.Valid {
		setting.LastSuccessAt = &success.Int64
	}
	setting.LastOutcome = outcome.String
	return setting, nil
}

// SetAdGuardHistory sets the owner's schedule, with one audit row for turning
// it on or off and another for changing the interval, in the same
// transaction. revision is the schedule revision the owner's request was
// made against; if it is no longer current nothing is written and
// ErrAdGuardHistoryChanged is returned, so a form opened before another
// change, of the schedule or of the connection, cannot undo it or turn on
// polling of a server it did not show. The actor must be an enabled owner
// when the write commits. Turning it on needs a saved AdGuard Home
// connection that decrypts, and binds the schedule to it: a connection saved
// before Phase 21 is given its SourceID here. A request that changes nothing
// writes nothing and reports changed=false.
func (db *DB) SetAdGuardHistory(ctx context.Context, actor AccountActor, revision int64, enabled bool, intervalSeconds int64) (AdGuardHistorySetting, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return AdGuardHistorySetting{}, false, err
	}
	if !AdGuardHistoryIntervalAllowed(intervalSeconds) {
		return AdGuardHistorySetting{}, false, errors.New("store: the AdGuard Home history interval must be 15 minutes, 1 hour or 6 hours")
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return AdGuardHistorySetting{}, false, fmt.Errorf("store: begin AdGuard history change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return AdGuardHistorySetting{}, false, err
	}
	current, err := adguardHistorySettingOn(ctx, tx)
	if err != nil {
		return AdGuardHistorySetting{}, false, err
	}
	if current.Revision != revision {
		return current, false, ErrAdGuardHistoryChanged
	}
	if current.Enabled == enabled && current.IntervalSeconds == intervalSeconds {
		return current, false, nil
	}
	var source any
	if enabled && !current.Enabled {
		id, err := db.bindAdGuardHistorySource(ctx, tx, current)
		if err != nil {
			return AdGuardHistorySetting{}, false, err
		}
		source = id
	}
	now := time.Now().Unix()
	flag := 0
	if enabled {
		flag = 1
	}
	if _, err := execRows(ctx, tx, 1, "save AdGuard history schedule", `INSERT INTO adguard_history_setting (id,enabled,interval_s,revision,changed_at,changed_by,source_id)
VALUES (1,?,?,1,?,?,?)
ON CONFLICT(id) DO UPDATE SET enabled=excluded.enabled,interval_s=excluded.interval_s,revision=revision+1,
changed_at=excluded.changed_at,changed_by=excluded.changed_by,source_id=COALESCE(excluded.source_id,source_id)`,
		flag, intervalSeconds, now, actor.Username, source); err != nil {
		return AdGuardHistorySetting{}, false, err
	}
	// The account identifies the owner; the caller's network address is not
	// recorded with these events.
	base := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username}
	audit := func(event string, extra map[string]any) error {
		detail := make(map[string]any, len(base)+len(extra))
		for k, v := range base {
			detail[k] = v
		}
		for k, v := range extra {
			detail[k] = v
		}
		e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: event, Detail: detail})
		if err != nil {
			return fmt.Errorf("store: build AdGuard history audit event: %w", err)
		}
		_, err = execRows(ctx, tx, 1, "append AdGuard history audit event", appendEventSQL, eventInsertArgs(e, encoded)...)
		return err
	}
	if current.Enabled != enabled {
		event := AdGuardHistoryDisabledEvent
		if enabled {
			event = AdGuardHistoryEnabledEvent
		}
		if err := audit(event, map[string]any{"enabled": enabled, "interval_s": intervalSeconds}); err != nil {
			return AdGuardHistorySetting{}, false, err
		}
	}
	if current.IntervalSeconds != intervalSeconds {
		if err := audit(AdGuardHistoryIntervalEvent, map[string]any{"from_interval_s": current.IntervalSeconds,
			"interval_s": intervalSeconds, "enabled": enabled}); err != nil {
			return AdGuardHistorySetting{}, false, err
		}
	}
	saved, err := adguardHistorySettingOn(ctx, tx)
	if err != nil {
		return AdGuardHistorySetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AdGuardHistorySetting{}, false, fmt.Errorf("store: commit AdGuard history change: %w", err)
	}
	return saved, true, nil
}

// bindAdGuardHistorySource returns the SourceID of the saved connection that
// turning the schedule on binds it to, giving a connection saved before
// Phase 21 one. Hours stored for any other source are deleted with the last
// poll's status, so a schedule never mixes two servers' counts.
func (db *DB) bindAdGuardHistorySource(ctx context.Context, tx *adminTx, current AdGuardHistorySetting) (string, error) {
	var blob []byte
	err := tx.QueryRowContext(ctx, `SELECT config_enc FROM controller_adguard_config WHERE id=1`).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAdGuardHistoryNotConfigured
	}
	if err != nil {
		return "", fmt.Errorf("store: read AdGuard Home connection: %w", err)
	}
	config, err := db.decodeAdGuardConfig(blob)
	if err != nil {
		return "", ErrAdGuardHistoryConnectionUnreadable
	}
	if config.SourceID == "" {
		config.SourceID = newAdGuardSourceID()
		sealed, err := db.sealAdGuardConfig(config)
		if err != nil {
			return "", err
		}
		if _, err := execRows(ctx, tx, 1, "bind AdGuard Home connection", `UPDATE controller_adguard_config SET config_enc=? WHERE id=1`, sealed); err != nil {
			return "", err
		}
	}
	if current.SourceID != config.SourceID {
		if _, err := tx.ExecContext(ctx, `DELETE FROM adguard_history`); err != nil {
			return "", fmt.Errorf("store: clear unbound AdGuard history: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE adguard_history_setting SET last_attempt_at=NULL,last_success_at=NULL,last_outcome=NULL WHERE id=1`); err != nil {
			return "", fmt.Errorf("store: clear unbound AdGuard history status: %w", err)
		}
	}
	return config.SourceID, nil
}

// RecordAdGuardHistoryPoll stores one poll's outcome and, for a successful
// poll, the completed hours it read. revision is the schedule revision the
// poll started under: if the schedule is off or has changed since (an owner
// change, or the connection saved or removed), nothing is written and
// ErrAdGuardHistoryStale is returned. attemptedAt is the controller's clock
// when the poll started. An hour already stored keeps its first reading;
// hours older than DefaultAdGuardHistoryRetention are not stored and are
// removed in the same transaction, so the table never holds more than
// MaxAdGuardHistoryRows. A batch with an hour that would not have been
// completed by attemptedAt plus integrations.HistoryMaxClockSkew is refused
// whole: a fast server clock cannot reserve hours ahead of time. It returns
// how many hours were added.
func (db *DB) RecordAdGuardHistoryPoll(ctx context.Context, revision, attemptedAt int64, outcome string, hours []AdGuardHour) (int, error) {
	if !adguardHistoryOutcomeAllowed(outcome) {
		return 0, fmt.Errorf("store: unknown AdGuard history poll outcome %q", outcome)
	}
	if outcome != AdGuardHistoryOK && len(hours) > 0 {
		return 0, errors.New("store: only a successful AdGuard history poll stores hours")
	}
	latestEnd := attemptedAt + int64(integrations.HistoryMaxClockSkew/time.Second)
	for _, h := range hours {
		if h.Hour+3600 > latestEnd {
			return 0, fmt.Errorf("store: AdGuard history hour %d was not completed at %d", h.Hour, attemptedAt)
		}
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin AdGuard history poll record: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var enabled int
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT enabled,revision FROM adguard_history_setting WHERE id=1`).Scan(&enabled, &current)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (enabled != 1 || current != revision)) {
		return 0, ErrAdGuardHistoryStale
	}
	if err != nil {
		return 0, fmt.Errorf("store: read AdGuard history schedule: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE adguard_history_setting SET last_attempt_at=?,last_outcome=?,
last_success_at=CASE WHEN ?='ok' THEN ? ELSE last_success_at END WHERE id=1`,
		attemptedAt, outcome, outcome, attemptedAt); err != nil {
		return 0, fmt.Errorf("store: record AdGuard history poll: %w", err)
	}
	added := 0
	if len(hours) > 0 {
		oldest := attemptedAt - int64(DefaultAdGuardHistoryRetention/time.Second)
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO adguard_history (hour,queries,blocked,observed_at) VALUES (?,?,?,?)
ON CONFLICT(hour) DO NOTHING`)
		if err != nil {
			return 0, fmt.Errorf("store: prepare AdGuard history insert: %w", err)
		}
		defer stmt.Close()
		for _, h := range hours {
			if h.Hour < oldest {
				continue
			}
			res, err := stmt.ExecContext(ctx, h.Hour, h.Queries, h.Blocked, attemptedAt)
			if err != nil {
				return 0, fmt.Errorf("store: store AdGuard history hour: %w", err)
			}
			n, _ := res.RowsAffected()
			added += int(n)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM adguard_history WHERE hour < ?`, oldest); err != nil {
			return 0, fmt.Errorf("store: prune AdGuard history: %w", err)
		}
		var rows int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM adguard_history`).Scan(&rows); err != nil {
			return 0, fmt.Errorf("store: count AdGuard history: %w", err)
		}
		if rows > MaxAdGuardHistoryRows {
			return 0, fmt.Errorf("store: AdGuard history would hold %d hours, more than %d", rows, MaxAdGuardHistoryRows)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit AdGuard history poll record: %w", err)
	}
	return added, nil
}

// AdGuardHistory returns the stored hours with from <= hour < to, oldest
// first. Retention bounds the result to 2,160 rows.
func (db *DB) AdGuardHistory(ctx context.Context, from, to int64) ([]AdGuardHour, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT hour,queries,blocked FROM adguard_history
WHERE hour>=? AND hour<? ORDER BY hour`, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: read AdGuard history: %w", err)
	}
	defer rows.Close()
	out := []AdGuardHour{}
	for rows.Next() {
		var h AdGuardHour
		if err := rows.Scan(&h.Hour, &h.Queries, &h.Blocked); err != nil {
			return nil, fmt.Errorf("store: read AdGuard history: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read AdGuard history: %w", err)
	}
	return out, nil
}

// adguardHistoryOffOn turns the schedule off for a reason other than an
// owner's click (the connection removed, a portable restore), with its audit
// row when it had been on. It always moves the revision, so a poll in flight
// stores nothing.
func adguardHistoryOffOn(ctx context.Context, tx *sql.Tx, reason, actor string) error {
	var enabled int
	err := tx.QueryRowContext(ctx, `SELECT enabled FROM adguard_history_setting WHERE id=1`).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: read AdGuard history schedule: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE adguard_history_setting SET enabled=0,revision=revision+1 WHERE id=1`); err != nil {
		return fmt.Errorf("store: turn AdGuard history off: %w", err)
	}
	if enabled == 0 {
		return nil
	}
	detail := map[string]any{"enabled": false, "reason": reason}
	if actor != "" {
		detail["actor_username"] = actor
	}
	e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "warning", Event: AdGuardHistoryDisabledEvent, Detail: detail})
	if err != nil {
		return fmt.Errorf("store: build AdGuard history audit event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return fmt.Errorf("store: append AdGuard history audit event: %w", err)
	}
	return nil
}

// PausePortableRestoreAdGuardHistory applies only to the disposable restored
// database. Copying a controller must not copy the owner's permission to poll
// AdGuard Home on a schedule with the saved credentials; the stored hours
// and the interval are kept for the owner to turn it on again. The restored
// integrations are validated first, in the same transaction: pausing must
// not hide a schedule that was left on for no connection.
func (db *DB) PausePortableRestoreAdGuardHistory(ctx context.Context) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := db.validateRecoveryIntegrations(ctx, tx); err != nil {
		return err
	}
	if err := adguardHistoryOffOn(ctx, tx, "portable_restore", ""); err != nil {
		return err
	}
	return tx.Commit()
}

// pauseAdGuardHistoryOffline turns the AdGuard Home history schedule off in
// a stopped controller's database, with its audit row, for
// RevokeAllAPITokensOffline: a filesystem copy must not carry the owner's
// permission to poll with the saved credentials. Hours and the interval are
// kept. It reports whether the schedule had been on.
func pauseAdGuardHistoryOffline(ctx context.Context, sqldb *sql.DB) (bool, error) {
	tx, err := sqldb.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin AdGuard history pause: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	setting, err := adguardHistorySettingOn(ctx, tx)
	if err != nil {
		return false, err
	}
	if err := adguardHistoryOffOn(ctx, tx, "offline_recovery", ""); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit AdGuard history pause: %w", err)
	}
	return setting.Enabled, nil
}
