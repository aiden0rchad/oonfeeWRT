package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The rack drawing's audit events, written in the transaction that makes the
// change.
const (
	RackLayoutSaveEvent   = "topology_rack.save"
	RackLayoutRemoveEvent = "topology_rack.remove"
)

// Bounds of an entered rack. The UI checks the same ones
// (ui/src/screens/rackLayout.ts) before it sends anything.
const (
	MaxRackNameLength  = 64
	MaxRackHeightU     = 60
	MaxRackLabelLength = 64
	// MaxRackRevision is the largest revision the UI can hold exactly (a
	// JavaScript safe integer); a stored one beyond it is refused, and a save
	// that would pass it is refused rather than wrapping or turning REAL.
	MaxRackRevision = 1<<53 - 1
)

var (
	// ErrRackLayoutChanged is returned when a save or removal names a
	// revision that is no longer the stored one: someone else saved first.
	ErrRackLayoutChanged = errors.New("store: the rack changed since it was read")
	// ErrRackLayoutInvalid wraps every rule an entered rack breaks.
	ErrRackLayoutInvalid = errors.New("store: invalid rack")
	// ErrRackDeviceNotAdopted is returned for a new slot whose device is not
	// adopted. A slot already stored keeps its place after its device is
	// removed; only a new one must name an adopted device.
	ErrRackDeviceNotAdopted = errors.New("store: a rack slot names a device that is not adopted")
	// ErrRackActorForbidden is returned when the account saving is a viewer.
	ErrRackActorForbidden = errors.New("store: the rack needs an operator, admin or owner")
)

// RackSlotInput is one slot as an operator enters it: which device, its lowest
// U (1 is the bottom of the rack) and how many U it takes.
type RackSlotInput struct {
	NodeID    string `json:"node_id"`
	PositionU int    `json:"position_u"`
	HeightU   int    `json:"height_u"`
}

// RackSlot is a stored slot. Label is the device's name when the rack was
// last saved while the device was adopted, so a slot whose device has since
// been removed can still say what it held.
type RackSlot struct {
	NodeID    string `json:"node_id"`
	Label     string `json:"label"`
	PositionU int    `json:"position_u"`
	HeightU   int    `json:"height_u"`
}

// Rack is what an operator entered: nothing in it was read from a router.
type Rack struct {
	Name    string     `json:"name"`
	HeightU int        `json:"height_u"`
	Slots   []RackSlot `json:"slots"`
}

// RackLayout is the site's rack record. Rack is nil when none is entered;
// Revision 0 means no rack was ever saved.
type RackLayout struct {
	Revision  int64  `json:"revision"`
	Rack      *Rack  `json:"rack"`
	UpdatedAt int64  `json:"updated_at"` // Unix milliseconds
	UpdatedBy string `json:"updated_by"`
}

// ValidateRack applies the rack rules to what an operator entered: a name of
// 1 to 64 printable characters, a height of 1 to 60 U, and slots that each
// name an adopted-device node once, start at U1 or above, end at the top of
// the rack or below, and overlap no other slot. Every error wraps
// ErrRackLayoutInvalid and says which rule and which slots.
func ValidateRack(name string, heightU int, slots []RackSlotInput) error {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrRackLayoutInvalid, fmt.Sprintf(format, args...))
	}
	if name != strings.TrimSpace(name) || name == "" || !utf8.ValidString(name) ||
		utf8.RuneCountInString(name) > MaxRackNameLength || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return invalid("the rack name must be 1 to %d printable characters with no leading or trailing space", MaxRackNameLength)
	}
	if heightU < 1 || heightU > MaxRackHeightU {
		return invalid("the rack height must be from 1 to %d U", MaxRackHeightU)
	}
	if len(slots) > heightU {
		return invalid("a %d U rack can hold at most %d slots", heightU, heightU)
	}
	seen := make(map[string]bool, len(slots))
	for _, slot := range slots {
		if !ValidTopologyPinParent(slot.NodeID) {
			return invalid("a slot must name an adopted device as device:<lower-case MAC>")
		}
		if seen[slot.NodeID] {
			return invalid("%s is in more than one slot; a device can be in one slot only", slot.NodeID)
		}
		seen[slot.NodeID] = true
		if slot.HeightU < 1 {
			return invalid("%s must take at least 1 U", slot.NodeID)
		}
		if slot.PositionU < 1 {
			return invalid("%s starts below U1, the bottom of the rack", slot.NodeID)
		}
		if slot.HeightU > heightU || slot.PositionU > heightU-slot.HeightU+1 {
			return invalid("%s at %s goes past U%d, the top of the rack", slot.NodeID, rackSpan(slot.PositionU, slot.HeightU), heightU)
		}
	}
	ordered := append([]RackSlotInput(nil), slots...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].PositionU < ordered[j].PositionU })
	for i := 1; i < len(ordered); i++ {
		below, above := ordered[i-1], ordered[i]
		if above.PositionU <= below.PositionU+below.HeightU-1 {
			return invalid("%s at %s overlaps %s at %s", above.NodeID, rackSpan(above.PositionU, above.HeightU),
				below.NodeID, rackSpan(below.PositionU, below.HeightU))
		}
	}
	return nil
}

func rackSpan(position, height int) string {
	if height <= 1 {
		return fmt.Sprintf("U%d", position)
	}
	return fmt.Sprintf("U%d-%d", position, position+height-1)
}

// RackLayout returns the site's rack record.
func (db *DB) RackLayout(ctx context.Context) (RackLayout, error) {
	return rackLayoutOn(ctx, db.sql)
}

func rackLayoutOn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (RackLayout, error) {
	layout := RackLayout{}
	uuid, err := siteUUIDOn(ctx, q)
	if errors.Is(err, sql.ErrNoRows) {
		return layout, nil
	}
	if err != nil {
		return RackLayout{}, fmt.Errorf("store: read site for rack: %w", err)
	}
	var raw sql.NullString
	err = q.QueryRowContext(ctx, `SELECT layout_json,revision,changed_at,changed_by FROM rack_layouts WHERE site_uuid=?`, uuid).
		Scan(&raw, &layout.Revision, &layout.UpdatedAt, &layout.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return layout, nil
	}
	if err != nil {
		return RackLayout{}, fmt.Errorf("store: read rack: %w", err)
	}
	if layout.Revision < 1 || layout.Revision > MaxRackRevision {
		return RackLayout{}, fmt.Errorf("store: stored rack revision %d is out of range", layout.Revision)
	}
	if raw.Valid {
		var rack Rack
		if err := json.Unmarshal([]byte(raw.String), &rack); err != nil {
			return RackLayout{}, fmt.Errorf("store: decode rack: %w", err)
		}
		if err := validateStoredRack(rack); err != nil {
			return RackLayout{}, fmt.Errorf("store: stored rack: %w", err)
		}
		if rack.Slots == nil {
			rack.Slots = []RackSlot{}
		}
		layout.Rack = &rack
	}
	return layout, nil
}

// validateStoredRack applies the save rules to a rack as stored (a restored
// database included), except adoption: a slot whose device was removed is
// kept. Its labels are bounded as the store writes them.
func validateStoredRack(rack Rack) error {
	slots := make([]RackSlotInput, 0, len(rack.Slots))
	for _, slot := range rack.Slots {
		if !utf8.ValidString(slot.Label) || utf8.RuneCountInString(slot.Label) > MaxRackLabelLength {
			return fmt.Errorf("%w: the label of %s is not 1 to %d characters", ErrRackLayoutInvalid, slot.NodeID, MaxRackLabelLength)
		}
		slots = append(slots, RackSlotInput{NodeID: slot.NodeID, PositionU: slot.PositionU, HeightU: slot.HeightU})
	}
	return ValidateRack(rack.Name, rack.HeightU, slots)
}

// SaveRackLayout replaces the site's rack with one audit row naming the rack
// before and after, in the same transaction, provided revision is the one
// stored now (0 for none). Otherwise nothing is written and the stored record
// returns with ErrRackLayoutChanged. Each slot's label is the device's name
// now; a slot whose device is no longer adopted is accepted only if the stored
// rack already has it, and keeps the label it had. The actor must be an
// enabled operator, admin or owner when the write commits. A save that changes
// nothing writes nothing and reports changed=false.
func (db *DB) SaveRackLayout(ctx context.Context, actor AccountActor, revision int64, name string, heightU int,
	slots []RackSlotInput, at int64) (RackLayout, bool, error) {
	if err := ValidateRack(name, heightU, slots); err != nil {
		return RackLayout{}, false, err
	}
	return db.writeRackLayout(ctx, actor, revision, at, func(ctx context.Context, tx *adminTx, current RackLayout) (*Rack, error) {
		names, err := adoptedDeviceNamesOn(ctx, tx)
		if err != nil {
			return nil, err
		}
		kept := map[string]string{}
		if current.Rack != nil {
			for _, slot := range current.Rack.Slots {
				kept[slot.NodeID] = slot.Label
			}
		}
		rack := &Rack{Name: name, HeightU: heightU, Slots: make([]RackSlot, 0, len(slots))}
		for _, slot := range slots {
			label, adopted := names[slot.NodeID]
			if !adopted {
				var ok bool
				if label, ok = kept[slot.NodeID]; !ok {
					return nil, fmt.Errorf("%w: %s", ErrRackDeviceNotAdopted, slot.NodeID)
				}
			}
			rack.Slots = append(rack.Slots, RackSlot{NodeID: slot.NodeID, Label: label, PositionU: slot.PositionU, HeightU: slot.HeightU})
		}
		// Top of the rack first, as it is drawn and read.
		sort.Slice(rack.Slots, func(i, j int) bool { return rack.Slots[i].PositionU > rack.Slots[j].PositionU })
		return rack, nil
	})
}

// RemoveRackLayout removes the site's rack, provided revision is the one
// stored now, with one audit row naming what was removed. The row stays (with
// no rack), so revisions never repeat. Removing a rack that is not there
// changes nothing.
func (db *DB) RemoveRackLayout(ctx context.Context, actor AccountActor, revision int64, at int64) (RackLayout, bool, error) {
	return db.writeRackLayout(ctx, actor, revision, at, func(context.Context, *adminTx, RackLayout) (*Rack, error) {
		return nil, nil
	})
}

func (db *DB) writeRackLayout(ctx context.Context, actor AccountActor, revision int64, at int64,
	build func(context.Context, *adminTx, RackLayout) (*Rack, error)) (RackLayout, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return RackLayout{}, false, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return RackLayout{}, false, fmt.Errorf("store: begin rack change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveRackEditorOn(ctx, tx, actor)
	if err != nil {
		return RackLayout{}, false, err
	}
	// The record is keyed by the site UUID; the site row is created on first
	// use, as the shared topology layout does.
	uuid, err := newSiteUUID()
	if err != nil {
		return RackLayout{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO site (id, uuid, name) VALUES (1, ?, 'Site')`, uuid); err != nil {
		return RackLayout{}, false, fmt.Errorf("store: create site for rack: %w", err)
	}
	if uuid, err = siteUUIDOn(ctx, tx); err != nil {
		return RackLayout{}, false, fmt.Errorf("store: read site for rack: %w", err)
	}
	current, err := rackLayoutOn(ctx, tx)
	if err != nil {
		return RackLayout{}, false, err
	}
	if current.Revision != revision {
		return current, false, ErrRackLayoutChanged
	}
	if current.Revision >= MaxRackRevision {
		return RackLayout{}, false, fmt.Errorf("store: the rack's revision cannot grow past %d", int64(MaxRackRevision))
	}
	next, err := build(ctx, tx, current)
	if err != nil {
		return RackLayout{}, false, err
	}
	before, err := encodeRack(current.Rack)
	if err != nil {
		return RackLayout{}, false, err
	}
	after, err := encodeRack(next)
	if err != nil {
		return RackLayout{}, false, err
	}
	if before == after {
		return current, false, nil
	}
	var stored any
	if next != nil {
		stored = after
	}
	if _, err := execRows(ctx, tx, 1, "save rack", `INSERT INTO rack_layouts (site_uuid,layout_json,revision,changed_at,changed_by)
VALUES (?,?,1,?,?)
ON CONFLICT(site_uuid) DO UPDATE SET layout_json=excluded.layout_json,revision=revision+1,
changed_at=excluded.changed_at,changed_by=excluded.changed_by`, uuid, stored, at, actor.Username); err != nil {
		return RackLayout{}, false, err
	}
	saved, err := rackLayoutOn(ctx, tx)
	if err != nil {
		return RackLayout{}, false, err
	}
	event := RackLayoutSaveEvent
	if next == nil {
		event = RackLayoutRemoveEvent
	}
	detail := map[string]any{"actor_admin_id": actor.AdminID, "actor_username": actor.Username,
		"revision": saved.Revision, "from": rackAuditValue(current.Rack), "to": rackAuditValue(next),
		"entered_by_operator": true, "router_changed": false}
	e, encoded, err := normalizeEvent(Event{TS: at / 1000, IngestedAt: at, Category: "audit", Severity: "info", Event: event, Detail: detail})
	if err != nil {
		return RackLayout{}, false, fmt.Errorf("store: build rack audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append rack audit event", appendEventSQL, eventInsertArgs(e, encoded)...); err != nil {
		return RackLayout{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RackLayout{}, false, fmt.Errorf("store: commit rack change: %w", err)
	}
	return saved, true, nil
}

func encodeRack(rack *Rack) (string, error) {
	if rack == nil {
		return "", nil
	}
	raw, err := json.Marshal(rack)
	if err != nil {
		return "", fmt.Errorf("store: encode rack: %w", err)
	}
	return string(raw), nil
}

// rackAuditValue is the rack as the audit row records it; JSON null for none.
func rackAuditValue(rack *Rack) any {
	if rack == nil {
		return nil
	}
	return rack
}

// adoptedDeviceNamesOn maps each adopted device's node id to the name a slot
// is labelled with (its MAC when it has no name), truncated to the label
// bound.
func adoptedDeviceNamesOn(ctx context.Context, tx *adminTx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT mac,name FROM devices WHERE adopted_at IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("store: read adopted devices for rack: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var raw, name string
		if err := rows.Scan(&raw, &name); err != nil {
			return nil, fmt.Errorf("store: scan adopted device for rack: %w", err)
		}
		mac, err := net.ParseMAC(raw)
		if err != nil || len(mac) != 6 {
			continue
		}
		canonical := strings.ToLower(mac.String())
		name = strings.TrimSpace(name)
		if name == "" {
			name = canonical
		}
		if utf8.RuneCountInString(name) > MaxRackLabelLength {
			name = string([]rune(name)[:MaxRackLabelLength])
		}
		out["device:"+canonical] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read adopted devices for rack: %w", err)
	}
	return out, nil
}

// resolveRackEditorOn requires an enabled account above viewer, inside the
// write's transaction.
func resolveRackEditorOn(ctx context.Context, tx *adminTx, actor AccountActor) (AccountActor, error) {
	var role AccountRole
	err := tx.QueryRowContext(ctx, `SELECT username,role FROM admins
WHERE id=? AND enabled=1 AND deleted_at IS NULL`, actor.AdminID).Scan(&actor.Username, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountActor{}, ErrAccountActorInactive
	}
	if err != nil {
		return AccountActor{}, fmt.Errorf("store: resolve rack actor: %w", err)
	}
	if role != RoleOperator && role != RoleAdmin && role != RoleOwner {
		return AccountActor{}, ErrRackActorForbidden
	}
	return actor, nil
}
