package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The owner's port order for one switch (Phase 28a, D17). Ports are drawn in
// name order because the physical connector layout is in no stock interface;
// this is the owner's correction. Controller-side only: no router is told.

// PortOrderEvent is the audit event of every change, written in the
// transaction that makes it.
const PortOrderEvent = "device.port_order.update"

// MaxPortOrderKeys bounds the list: more ports than any switch OpenWrt
// drives, and well inside order_json's 8192-byte CHECK.
const MaxPortOrderKeys = 128

// portKeyPattern is a port key: a Linux interface name (DSA; IFNAMSIZ allows
// 15 bytes) or "<switch>:<port number>" (swconfig).
var portKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,15}(:[0-9]{1,3})?$`)

// ValidPortKey reports whether key could name a port.
func ValidPortKey(key string) bool { return portKeyPattern.MatchString(key) }

// ErrPortOrderChanged refuses a change made against a revision that is no
// longer current.
var ErrPortOrderChanged = errors.New("store: the port order changed since it was read")

// ErrPortOrderDeviceReplaced refuses a change whose device ID now names a
// different device than the one the editor was opened on.
var ErrPortOrderDeviceReplaced = errors.New("store: the device was replaced since the port order was read")

// PortOrder is one device's saved order. Keys is nil in name order: never
// saved (Revision 0) or cleared (Revision above 0, so it never repeats).
type PortOrder struct {
	Keys      []string
	Revision  int64
	ChangedAt *int64
	ChangedBy string
}

func validPortOrder(keys []string) error {
	if len(keys) > MaxPortOrderKeys {
		return fmt.Errorf("a port order may name at most %d ports", MaxPortOrderKeys)
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if !ValidPortKey(k) {
			return fmt.Errorf("%q is not a port name", k)
		}
		if seen[k] {
			return fmt.Errorf("port %q is listed twice", k)
		}
		seen[k] = true
	}
	return nil
}

type portOrderQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// PortOrder reads one device's saved order. A row that fails validation
// (only reachable by editing the database) is an error with the revision
// set, so it can still be replaced or cleared.
func (db *DB) PortOrder(ctx context.Context, deviceID int64) (PortOrder, error) {
	return portOrderOn(ctx, db.sql, deviceID)
}

func portOrderOn(ctx context.Context, q portOrderQueryer, deviceID int64) (PortOrder, error) {
	var out PortOrder
	var raw string
	var changedAt int64
	err := q.QueryRowContext(ctx, `SELECT order_json,revision,changed_at,changed_by FROM device_port_order WHERE device_id=?`,
		deviceID).Scan(&raw, &out.Revision, &changedAt, &out.ChangedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return PortOrder{}, nil
	}
	if err != nil {
		return PortOrder{}, fmt.Errorf("store: read port order: %w", err)
	}
	out.ChangedAt = &changedAt
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return out, fmt.Errorf("store: the saved port order is not a list: %w", err)
	}
	if err := validPortOrder(keys); err != nil {
		return out, fmt.Errorf("store: the saved port order is invalid: %w", err)
	}
	if len(keys) > 0 {
		out.Keys = keys
	}
	return out, nil
}

// SetPortOrder saves keys as deviceID's port order, or clears it (back to
// name order) when keys is empty, with one audit row naming the order before
// and after, in the same transaction. deviceMAC is the device the editor was
// opened on: if the ID now names another device (deleted and re-used)
// nothing is written and ErrPortOrderDeviceReplaced is returned. revision is the
// one the editor opened with; if it is no longer current nothing is written
// and ErrPortOrderChanged is returned with the current order. A clear keeps
// the row with an empty order, so revisions never repeat. The actor must be
// an enabled account when the write commits; the route decides which roles
// may call. A request that changes nothing writes nothing and reports false.
func (db *DB) SetPortOrder(ctx context.Context, actor AccountActor, deviceID int64, deviceMAC string, revision int64,
	keys []string) (PortOrder, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return PortOrder{}, false, err
	}
	if err := validPortOrder(keys); err != nil {
		return PortOrder{}, false, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return PortOrder{}, false, fmt.Errorf("store: begin port order change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountActorOn(ctx, tx, actor)
	if err != nil {
		return PortOrder{}, false, err
	}
	var mac, name string
	if err := tx.QueryRowContext(ctx, `SELECT mac,name FROM devices WHERE id=?`, deviceID).Scan(&mac, &name); errors.Is(err, sql.ErrNoRows) {
		return PortOrder{}, false, ErrNotFound
	} else if err != nil {
		return PortOrder{}, false, fmt.Errorf("store: read device for port order: %w", err)
	}
	if !strings.EqualFold(mac, deviceMAC) {
		return PortOrder{}, false, ErrPortOrderDeviceReplaced
	}
	current, readErr := portOrderOn(ctx, tx, deviceID)
	if readErr != nil && current.Revision == 0 {
		return PortOrder{}, false, readErr
	}
	if current.Revision != revision {
		return current, false, ErrPortOrderChanged
	}
	if readErr == nil && equalKeys(current.Keys, keys) {
		return current, false, nil
	}
	now := time.Now().Unix()
	orderJSON, err := json.Marshal(nonNilKeys(keys))
	if err != nil {
		return PortOrder{}, false, fmt.Errorf("store: encode port order: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "save port order", `INSERT INTO device_port_order (device_id,order_json,revision,changed_at,changed_by)
VALUES (?,?,1,?,?)
ON CONFLICT(device_id) DO UPDATE SET order_json=excluded.order_json,revision=revision+1,
changed_at=excluded.changed_at,changed_by=excluded.changed_by`,
		deviceID, string(orderJSON), now, actor.Username); err != nil {
		return PortOrder{}, false, err
	}
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username,
		"device_id": deviceID, "device_mac": mac, "device_name": name,
		"from_order": nonNilKeys(current.Keys), "order": nonNilKeys(keys),
		"router_changed": false}
	if readErr != nil {
		delete(detail, "from_order")
		detail["previous_setting_invalid"] = true
	}
	e, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "info", Event: PortOrderEvent,
		DeviceID: &deviceID, Detail: detail})
	if err != nil {
		return PortOrder{}, false, fmt.Errorf("store: build port order audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append port order audit event", appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return PortOrder{}, false, err
	}
	saved, err := portOrderOn(ctx, tx, deviceID)
	if err != nil {
		return PortOrder{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PortOrder{}, false, fmt.Errorf("store: commit port order change: %w", err)
	}
	return saved, true, nil
}

func equalKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func nonNilKeys(k []string) []string {
	if k == nil {
		return []string{}
	}
	return k
}
