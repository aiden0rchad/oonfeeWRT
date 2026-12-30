package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The owner's per-peer WireGuard stale-handshake thresholds (Phase 33).
// Opt-in: a peer without one is never judged stale, because a peer with no
// traffic does not handshake and idle is not down. Controller-side only: no
// router is told.

// WireGuardPeerSettingEvent is the audit event of every change, written in the
// transaction that makes it.
const WireGuardPeerSettingEvent = "device.wireguard_peer.update"

// Bounds of a stale threshold, in minutes: above the five-minute read
// interval, at most a week, and inside the column's CHECK.
const (
	MinWireGuardStaleMin = 5
	MaxWireGuardStaleMin = 10080
)

// ErrWireGuardPeerSettingChanged refuses a change made against a revision that
// is no longer current.
var ErrWireGuardPeerSettingChanged = errors.New("store: the WireGuard peer setting changed since it was read")

// wireGuardInterfaceName is the interface names wg can print, as
// integrations.ParseWireGuard accepts them.
var wireGuardInterfaceName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,15}$`)

// ValidWireGuardPeer reports an interface name and a public key in wg's form:
// 32 bytes, standard base64, 44 characters.
func ValidWireGuardPeer(iface, publicKey string) bool {
	if !wireGuardInterfaceName.MatchString(iface) || len(publicKey) != 44 {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(publicKey)
	return err == nil && len(raw) == 32 && base64.StdEncoding.EncodeToString(raw) == publicKey
}

// WireGuardPeerKey names one peer of one device.
type WireGuardPeerKey struct {
	Interface string
	PublicKey string
}

// WireGuardPeerSetting is one peer's saved threshold. Revision 0 means never
// saved; StaleAfterMin nil means off.
type WireGuardPeerSetting struct {
	StaleAfterMin *int   `json:"stale_after_min"`
	Revision      int64  `json:"revision"`
	ChangedAt     *int64 `json:"changed_at"`
	ChangedBy     string `json:"changed_by,omitempty"`
}

// WireGuardPeerSettings reads every saved peer setting of one device.
func (db *DB) WireGuardPeerSettings(ctx context.Context, deviceID int64) (map[WireGuardPeerKey]WireGuardPeerSetting, error) {
	return wireGuardPeerSettingsOn(ctx, db.sql, deviceID)
}

func wireGuardPeerSettingsOn(ctx context.Context, q portSettingQueryer, deviceID int64) (map[WireGuardPeerKey]WireGuardPeerSetting, error) {
	rows, err := q.QueryContext(ctx, `SELECT interface,public_key,stale_after_min,revision,changed_at,changed_by
FROM wireguard_peer_setting WHERE device_id=?`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("store: read WireGuard peer settings: %w", err)
	}
	defer rows.Close()
	out := map[WireGuardPeerKey]WireGuardPeerSetting{}
	for rows.Next() {
		var key WireGuardPeerKey
		var minutes sql.NullInt64
		var setting WireGuardPeerSetting
		var changedAt int64
		if err := rows.Scan(&key.Interface, &key.PublicKey, &minutes, &setting.Revision, &changedAt, &setting.ChangedBy); err != nil {
			return nil, fmt.Errorf("store: read WireGuard peer settings: %w", err)
		}
		if minutes.Valid {
			v := int(minutes.Int64)
			setting.StaleAfterMin = &v
		}
		setting.ChangedAt = &changedAt
		out[key] = setting
	}
	return out, rows.Err()
}

func staleAudit(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

// SetWireGuardPeerSetting saves one peer's stale threshold (nil turns it off)
// with one audit row naming the threshold before and after, in the same
// transaction. deviceMAC is the device the editor was opened on: if the ID now
// names another device nothing is written and ErrPortOrderDeviceReplaced is
// returned. revision is the one the editor opened with (0 for a peer never
// saved); if it is no longer current nothing is written and
// ErrWireGuardPeerSettingChanged is returned with the current setting. The
// actor must be an enabled owner when the write commits. A request that
// changes nothing writes nothing and reports false.
func (db *DB) SetWireGuardPeerSetting(ctx context.Context, actor AccountActor, deviceID int64, deviceMAC string,
	peer WireGuardPeerKey, revision int64, staleAfterMin *int) (WireGuardPeerSetting, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return WireGuardPeerSetting{}, false, err
	}
	if !ValidWireGuardPeer(peer.Interface, peer.PublicKey) {
		return WireGuardPeerSetting{}, false, errors.New("not a WireGuard interface and public key")
	}
	if staleAfterMin != nil && (*staleAfterMin < MinWireGuardStaleMin || *staleAfterMin > MaxWireGuardStaleMin) {
		return WireGuardPeerSetting{}, false, fmt.Errorf("a stale threshold must be from %d to %d minutes",
			MinWireGuardStaleMin, MaxWireGuardStaleMin)
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return WireGuardPeerSetting{}, false, fmt.Errorf("store: begin WireGuard peer setting change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return WireGuardPeerSetting{}, false, err
	}
	var mac, name string
	if err := tx.QueryRowContext(ctx, `SELECT mac,name FROM devices WHERE id=?`, deviceID).Scan(&mac, &name); errors.Is(err, sql.ErrNoRows) {
		return WireGuardPeerSetting{}, false, ErrNotFound
	} else if err != nil {
		return WireGuardPeerSetting{}, false, fmt.Errorf("store: read device for WireGuard peer setting: %w", err)
	}
	if !strings.EqualFold(mac, deviceMAC) {
		return WireGuardPeerSetting{}, false, ErrPortOrderDeviceReplaced
	}
	all, err := wireGuardPeerSettingsOn(ctx, tx, deviceID)
	if err != nil {
		return WireGuardPeerSetting{}, false, err
	}
	current := all[peer]
	if current.Revision != revision {
		return current, false, ErrWireGuardPeerSettingChanged
	}
	same := (current.StaleAfterMin == nil) == (staleAfterMin == nil) &&
		(staleAfterMin == nil || *current.StaleAfterMin == *staleAfterMin)
	if same {
		return current, false, nil
	}
	var minutes any
	if staleAfterMin != nil {
		minutes = *staleAfterMin
	}
	now := time.Now().Unix()
	if _, err := execRows(ctx, tx, 1, "save WireGuard peer setting", `INSERT INTO wireguard_peer_setting
(device_id,interface,public_key,stale_after_min,revision,changed_at,changed_by) VALUES (?,?,?,?,1,?,?)
ON CONFLICT(device_id,interface,public_key) DO UPDATE SET stale_after_min=excluded.stale_after_min,
revision=revision+1,changed_at=excluded.changed_at,changed_by=excluded.changed_by`,
		deviceID, peer.Interface, peer.PublicKey, minutes, now, actor.Username); err != nil {
		return WireGuardPeerSetting{}, false, err
	}
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username,
		"device_id": deviceID, "device_mac": mac, "device_name": name,
		"interface": peer.Interface, "public_key": peer.PublicKey,
		"from": map[string]any{"stale_after_min": staleAudit(current.StaleAfterMin)},
		"to":   map[string]any{"stale_after_min": staleAudit(staleAfterMin)}, "router_changed": false}
	e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: WireGuardPeerSettingEvent,
		DeviceID: &deviceID, Detail: detail})
	if err != nil {
		return WireGuardPeerSetting{}, false, fmt.Errorf("store: build WireGuard peer setting audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append WireGuard peer setting audit event", appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return WireGuardPeerSetting{}, false, err
	}
	all, err = wireGuardPeerSettingsOn(ctx, tx, deviceID)
	if err != nil {
		return WireGuardPeerSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WireGuardPeerSetting{}, false, fmt.Errorf("store: commit WireGuard peer setting change: %w", err)
	}
	return all[peer], true, nil
}
