package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// StickyClientSettingEvent is the audit event of every change of the owner's
// sticky-client threshold, written in the transaction that makes it.
const StickyClientSettingEvent = "clients.sticky_threshold.update"

// Bounds of the sticky-client setting, the same as the table's CHECKs.
const (
	StickyRSSIMinDBm  = -95
	StickyRSSIMaxDBm  = -50
	StickyDwellMinMin = 5
	StickyDwellMaxMin = 240
	// StickyDwellDefaultMin is the dwell offered before an owner saves one.
	StickyDwellDefaultMin = 30
)

// StickyClientSetting is the owner's threshold as stored. RSSIDBm nil is
// detection off. ChangedAt is nil and Revision 0 until an owner first saves.
type StickyClientSetting struct {
	RSSIDBm   *int
	DwellMin  int
	Revision  int64
	ChangedAt *int64
	ChangedBy string
}

// ErrStickyClientSettingChanged refuses a change made against a revision that
// is no longer current.
var ErrStickyClientSettingChanged = errors.New("store: the sticky-client threshold changed since it was read")

// ErrStickyClientSettingInvalid refuses a value outside the bounds.
var ErrStickyClientSettingInvalid = errors.New("store: the sticky-client threshold is out of range")

// ValidStickyClientSetting reports whether a threshold and dwell are inside
// the bounds.
func ValidStickyClientSetting(rssi *int, dwellMin int) bool {
	if rssi != nil && (*rssi < StickyRSSIMinDBm || *rssi > StickyRSSIMaxDBm) {
		return false
	}
	return dwellMin >= StickyDwellMinMin && dwellMin <= StickyDwellMaxMin && dwellMin%5 == 0
}

// StickyClientSetting reads the owner's threshold. No row is off.
func (db *DB) StickyClientSetting(ctx context.Context) (StickyClientSetting, error) {
	return stickyClientSettingOn(ctx, db.sql)
}

func stickyClientSettingOn(ctx context.Context, q adguardHistoryQueryer) (StickyClientSetting, error) {
	setting := StickyClientSetting{DwellMin: StickyDwellDefaultMin}
	var rssi sql.NullInt64
	var changedAt int64
	err := q.QueryRowContext(ctx, `SELECT rssi_dbm,dwell_min,revision,changed_at,changed_by FROM sticky_client_setting WHERE id=1`).
		Scan(&rssi, &setting.DwellMin, &setting.Revision, &changedAt, &setting.ChangedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return setting, nil
	}
	if err != nil {
		return StickyClientSetting{}, fmt.Errorf("store: read sticky-client threshold: %w", err)
	}
	if rssi.Valid {
		v := int(rssi.Int64)
		setting.RSSIDBm = &v
	}
	setting.ChangedAt = &changedAt
	return setting, nil
}

// SetStickyClientSetting saves the owner's threshold with one audit row
// naming the values before and after, in the same transaction. revision is
// the one the owner's form was opened with; if it is no longer current
// nothing is written and ErrStickyClientSettingChanged is returned. The actor
// must be an enabled owner when the write commits. A request that changes
// nothing writes nothing and reports changed=false.
func (db *DB) SetStickyClientSetting(ctx context.Context, actor AccountActor, revision int64,
	rssi *int, dwellMin int) (StickyClientSetting, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return StickyClientSetting{}, false, err
	}
	if !ValidStickyClientSetting(rssi, dwellMin) {
		return StickyClientSetting{}, false, ErrStickyClientSettingInvalid
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return StickyClientSetting{}, false, fmt.Errorf("store: begin sticky-client threshold change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return StickyClientSetting{}, false, err
	}
	current, err := stickyClientSettingOn(ctx, tx)
	if err != nil {
		return StickyClientSetting{}, false, err
	}
	if current.Revision != revision {
		return current, false, ErrStickyClientSettingChanged
	}
	if sameIntPtr(current.RSSIDBm, rssi) && current.DwellMin == dwellMin {
		return current, false, nil
	}
	var stored any
	if rssi != nil {
		stored = *rssi
	}
	if _, err := execRows(ctx, tx, 1, "save sticky-client threshold", `INSERT INTO sticky_client_setting (id,rssi_dbm,dwell_min,revision,changed_at,changed_by)
VALUES (1,?,?,1,?,?)
ON CONFLICT(id) DO UPDATE SET rssi_dbm=excluded.rssi_dbm,dwell_min=excluded.dwell_min,revision=revision+1,
changed_at=excluded.changed_at,changed_by=excluded.changed_by`,
		stored, dwellMin, time.Now().Unix(), actor.Username); err != nil {
		return StickyClientSetting{}, false, err
	}
	// The account identifies the owner; the caller's network address is not
	// recorded, as with the other owner settings.
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username,
		"from_rssi_dbm": intPtrValue(current.RSSIDBm), "from_dwell_min": current.DwellMin,
		"rssi_dbm": intPtrValue(rssi), "dwell_min": dwellMin, "router_changed": false}
	e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: StickyClientSettingEvent, Detail: detail})
	if err != nil {
		return StickyClientSetting{}, false, fmt.Errorf("store: build sticky-client threshold audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append sticky-client threshold audit event", appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return StickyClientSetting{}, false, err
	}
	saved, err := stickyClientSettingOn(ctx, tx)
	if err != nil {
		return StickyClientSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StickyClientSetting{}, false, fmt.Errorf("store: commit sticky-client threshold change: %w", err)
	}
	return saved, true, nil
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// intPtrValue is nil for an absent value, so the audit row says "off" as
// JSON null rather than as a made-up number.
func intPtrValue(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
