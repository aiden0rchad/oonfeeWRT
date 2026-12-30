package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The owner's per-port statements the port alerts read (Phase 29, D35).
// Controller-side only: no router is told.

// PortSettingEvent is the audit event of every change, written in the
// transaction that makes it.
const PortSettingEvent = "device.port_setting.update"

// MaxPortSpeedMbps bounds an expected-speed override: above any Ethernet
// rate OpenWrt drives today, and inside the column's CHECK.
const MaxPortSpeedMbps = 400000

// ErrPortSettingChanged refuses a change made against a revision that is no
// longer current.
var ErrPortSettingChanged = errors.New("store: the port setting changed since it was read")

// PortSettingInput is what an owner states about one port.
type PortSettingInput struct {
	// SpeedMbps overrides the expected speed; nil keeps the default, the
	// highest speed the port negotiated in the last seven days.
	SpeedMbps *int `json:"speed_mbps"`
	// ExpectEmpty says nothing should be connected: a MAC learned on the port
	// is a ghost while its link is up, too.
	ExpectEmpty bool `json:"expect_empty"`
	// GhostOptOut leaves the port out of every ghost rule on its device.
	GhostOptOut bool `json:"ghost_opt_out"`
}

// PortSetting is one port's saved settings. Revision 0 means never saved.
// ExpectEmptySince is when ExpectEmpty last became true (Unix seconds); an
// edit that leaves ExpectEmpty on keeps it.
type PortSetting struct {
	PortSettingInput
	ExpectEmptySince *int64 `json:"expect_empty_since"`
	Revision         int64  `json:"revision"`
	ChangedAt        *int64 `json:"changed_at"`
	ChangedBy        string `json:"changed_by,omitempty"`
}

func (in PortSettingInput) validate() error {
	if in.SpeedMbps != nil && (*in.SpeedMbps < 1 || *in.SpeedMbps > MaxPortSpeedMbps) {
		return fmt.Errorf("an expected speed must be from 1 to %d Mb/s", MaxPortSpeedMbps)
	}
	return nil
}

func (in PortSettingInput) equal(other PortSettingInput) bool {
	sameSpeed := (in.SpeedMbps == nil) == (other.SpeedMbps == nil) &&
		(in.SpeedMbps == nil || *in.SpeedMbps == *other.SpeedMbps)
	return sameSpeed && in.ExpectEmpty == other.ExpectEmpty && in.GhostOptOut == other.GhostOptOut
}

func (in PortSettingInput) auditDetail() map[string]any {
	var speed any
	if in.SpeedMbps != nil {
		speed = *in.SpeedMbps
	}
	return map[string]any{"speed_mbps": speed, "expect_empty": in.ExpectEmpty, "ghost_opt_out": in.GhostOptOut}
}

type portSettingQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// PortSettings reads every saved port setting of one device, by port key.
func (db *DB) PortSettings(ctx context.Context, deviceID int64) (map[string]PortSetting, error) {
	return portSettingsOn(ctx, db.sql, deviceID)
}

func portSettingsOn(ctx context.Context, q portSettingQueryer, deviceID int64) (map[string]PortSetting, error) {
	rows, err := q.QueryContext(ctx, `SELECT port_key,speed_mbps,expect_empty,expect_empty_since,ghost_opt_out,revision,
changed_at,changed_by FROM device_port_setting WHERE device_id=?`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("store: read port settings: %w", err)
	}
	defer rows.Close()
	out := map[string]PortSetting{}
	for rows.Next() {
		var key string
		var speed, since sql.NullInt64
		var setting PortSetting
		var changedAt int64
		if err := rows.Scan(&key, &speed, &setting.ExpectEmpty, &since, &setting.GhostOptOut, &setting.Revision, &changedAt,
			&setting.ChangedBy); err != nil {
			return nil, fmt.Errorf("store: read port settings: %w", err)
		}
		if speed.Valid {
			v := int(speed.Int64)
			setting.SpeedMbps = &v
		}
		if since.Valid {
			setting.ExpectEmptySince = &since.Int64
		}
		setting.ChangedAt = &changedAt
		out[key] = setting
	}
	return out, rows.Err()
}

// SetPortSetting saves one port's settings with one audit row naming the
// settings before and after, in the same transaction. deviceMAC is the device
// the editor was opened on: if the ID now names another device nothing is
// written and ErrPortOrderDeviceReplaced is returned. revision is the one the
// editor opened with (0 for a port never saved); if it is no longer current
// nothing is written and ErrPortSettingChanged is returned with the current
// setting. The actor must be an enabled owner when the write commits, so a
// request in flight across a demotion writes nothing. A request that changes
// nothing writes nothing and reports false.
func (db *DB) SetPortSetting(ctx context.Context, actor AccountActor, deviceID int64, deviceMAC, portKey string,
	revision int64, in PortSettingInput) (PortSetting, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return PortSetting{}, false, err
	}
	if !ValidPortKey(portKey) {
		return PortSetting{}, false, fmt.Errorf("%q is not a port name", portKey)
	}
	if err := in.validate(); err != nil {
		return PortSetting{}, false, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return PortSetting{}, false, fmt.Errorf("store: begin port setting change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return PortSetting{}, false, err
	}
	var mac, name string
	if err := tx.QueryRowContext(ctx, `SELECT mac,name FROM devices WHERE id=?`, deviceID).Scan(&mac, &name); errors.Is(err, sql.ErrNoRows) {
		return PortSetting{}, false, ErrNotFound
	} else if err != nil {
		return PortSetting{}, false, fmt.Errorf("store: read device for port setting: %w", err)
	}
	if !strings.EqualFold(mac, deviceMAC) {
		return PortSetting{}, false, ErrPortOrderDeviceReplaced
	}
	all, err := portSettingsOn(ctx, tx, deviceID)
	if err != nil {
		return PortSetting{}, false, err
	}
	current := all[portKey]
	if current.Revision != revision {
		return current, false, ErrPortSettingChanged
	}
	if current.PortSettingInput.equal(in) {
		return current, false, nil
	}
	now := time.Now().Unix()
	var speed, since any
	if in.SpeedMbps != nil {
		speed = *in.SpeedMbps
	}
	if in.ExpectEmpty {
		// The expect-empty clock starts when the owner turns it on, not at
		// every later edit of another setting.
		since = now
		if current.ExpectEmpty && current.ExpectEmptySince != nil {
			since = *current.ExpectEmptySince
		}
	}
	if _, err := execRows(ctx, tx, 1, "save port setting", `INSERT INTO device_port_setting
(device_id,port_key,speed_mbps,expect_empty,expect_empty_since,ghost_opt_out,revision,changed_at,changed_by)
VALUES (?,?,?,?,?,?,1,?,?)
ON CONFLICT(device_id,port_key) DO UPDATE SET speed_mbps=excluded.speed_mbps,expect_empty=excluded.expect_empty,
expect_empty_since=excluded.expect_empty_since,ghost_opt_out=excluded.ghost_opt_out,revision=revision+1,
changed_at=excluded.changed_at,changed_by=excluded.changed_by`,
		deviceID, portKey, speed, in.ExpectEmpty, since, in.GhostOptOut, now, actor.Username); err != nil {
		return PortSetting{}, false, err
	}
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username,
		"device_id": deviceID, "device_mac": mac, "device_name": name, "port": portKey,
		"from": current.PortSettingInput.auditDetail(), "to": in.auditDetail(), "router_changed": false}
	e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: PortSettingEvent,
		DeviceID: &deviceID, Detail: detail})
	if err != nil {
		return PortSetting{}, false, fmt.Errorf("store: build port setting audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append port setting audit event", appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return PortSetting{}, false, err
	}
	all, err = portSettingsOn(ctx, tx, deviceID)
	if err != nil {
		return PortSetting{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PortSetting{}, false, fmt.Errorf("store: commit port setting change: %w", err)
	}
	return all[portKey], true, nil
}
