package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

// SpeedTestProviderEvent is the audit event of every change of the owner's
// speed-test provider, written in the transaction that makes it.
const SpeedTestProviderEvent = "speedtest.provider.update"

// SpeedTestProviderSetting is the owner's provider as stored. ChangedAt is
// nil and Revision 0 until an owner first chooses one.
type SpeedTestProviderSetting struct {
	speedtest.ProviderSetting
	Revision  int64
	ChangedAt *int64
	ChangedBy string
}

// ErrSpeedTestProviderChanged refuses a change made against a revision that
// is no longer current: another owner changed the provider since the form
// was opened.
var ErrSpeedTestProviderChanged = errors.New("store: the speed-test provider changed since it was read")

// SpeedTestProvider reads the owner's provider. No row is Cloudflare. A row
// the provider rules refuse (only reachable by editing the database or
// restoring a hand-made backup) is an error, so no test starts against an
// address that was never validated.
func (db *DB) SpeedTestProvider(ctx context.Context) (SpeedTestProviderSetting, error) {
	return speedTestProviderOn(ctx, db.sql)
}

func speedTestProviderOn(ctx context.Context, q adguardHistoryQueryer) (SpeedTestProviderSetting, error) {
	setting := SpeedTestProviderSetting{ProviderSetting: speedtest.ProviderSetting{Provider: speedtest.ProviderCloudflare}}
	var changedAt int64
	err := q.QueryRowContext(ctx, `SELECT provider,server_url,revision,changed_at,changed_by FROM speed_test_provider WHERE id=1`).
		Scan(&setting.Provider, &setting.ServerURL, &setting.Revision, &changedAt, &setting.ChangedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return setting, nil
	}
	if err != nil {
		return SpeedTestProviderSetting{}, fmt.Errorf("store: read speed-test provider: %w", err)
	}
	setting.ChangedAt = &changedAt
	if err := speedtest.ValidateProviderSetting(setting.ProviderSetting); err != nil {
		return setting, fmt.Errorf("store: the saved speed-test provider is invalid: %w", err)
	}
	return setting, nil
}

// SetSpeedTestProvider saves the owner's provider with one audit row naming
// the provider and server before and after, in the same transaction.
// revision is the one the owner's form was opened with; if it is no longer
// current nothing is written and ErrSpeedTestProviderChanged is returned. The
// actor must be an enabled owner when the write commits. A request that
// changes nothing writes nothing and reports changed=false. The setting must
// already be valid (speedtest.ValidateProviderSetting).
func (db *DB) SetSpeedTestProvider(ctx context.Context, actor AccountActor, revision int64,
	next speedtest.ProviderSetting) (SpeedTestProviderSetting, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return SpeedTestProviderSetting{}, false, err
	}
	if err := speedtest.ValidateProviderSetting(next); err != nil {
		return SpeedTestProviderSetting{}, false, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return SpeedTestProviderSetting{}, false, fmt.Errorf("store: begin speed-test provider change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return SpeedTestProviderSetting{}, false, err
	}
	current, readErr := speedTestProviderOn(ctx, tx)
	// An invalid saved row can still be replaced: that is how it is repaired.
	if readErr != nil && current.Revision == 0 {
		return SpeedTestProviderSetting{}, false, readErr
	}
	if current.Revision != revision {
		return current, false, ErrSpeedTestProviderChanged
	}
	if readErr == nil && current.ProviderSetting == next {
		return current, false, nil
	}
	if _, err := execRows(ctx, tx, 1, "save speed-test provider", `INSERT INTO speed_test_provider (id,provider,server_url,revision,changed_at,changed_by)
VALUES (1,?,?,1,?,?)
ON CONFLICT(id) DO UPDATE SET provider=excluded.provider,server_url=excluded.server_url,revision=revision+1,
changed_at=excluded.changed_at,changed_by=excluded.changed_by`,
		next.Provider, next.ServerURL, time.Now().Unix(), actor.Username); err != nil {
		return SpeedTestProviderSetting{}, false, err
	}
	// The account identifies the owner; the caller's network address is not
	// recorded, as with the other owner settings. A saved setting that failed
	// validation is not copied into the event: it may hold a password or
	// token, and the event outlives the repair.
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username,
		"from_provider": current.Provider, "from_server_url": current.ServerURL,
		"provider": next.Provider, "server_url": next.ServerURL}
	if readErr != nil {
		delete(detail, "from_provider")
		delete(detail, "from_server_url")
		detail["previous_setting_invalid"] = true
	}
	e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: SpeedTestProviderEvent, Detail: detail})
	if err != nil {
		return SpeedTestProviderSetting{}, false, fmt.Errorf("store: build speed-test provider audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append speed-test provider audit event", appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return SpeedTestProviderSetting{}, false, err
	}
	saved, err := speedTestProviderOn(ctx, tx)
	if err != nil {
		return SpeedTestProviderSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SpeedTestProviderSetting{}, false, fmt.Errorf("store: commit speed-test provider change: %w", err)
	}
	return saved, true, nil
}
