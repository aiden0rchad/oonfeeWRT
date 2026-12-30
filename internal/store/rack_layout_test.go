package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// The rack rules at their edges: a slot may end exactly at the top and start
// exactly at U1, and adjacent slots do not overlap; one U more, one U less,
// one shared U, or the same device twice is refused, naming the rule.
func TestValidateRackBoundaries(t *testing.T) {
	a, b := "device:02:00:00:00:39:01", "device:02:00:00:00:39:02"
	if err := ValidateRack("Studio rack", 12, []RackSlotInput{
		{NodeID: a, PositionU: 11, HeightU: 2}, {NodeID: b, PositionU: 1, HeightU: 10},
	}); err != nil {
		t.Fatalf("a full rack, top to bottom: %v", err)
	}
	for name, c := range map[string]struct {
		rack   string
		height int
		slots  []RackSlotInput
		want   string
	}{
		"past the top":  {"R", 12, []RackSlotInput{{NodeID: a, PositionU: 12, HeightU: 2}}, "past U12"},
		"below U1":      {"R", 12, []RackSlotInput{{NodeID: a, PositionU: 0, HeightU: 1}}, "below U1"},
		"zero height":   {"R", 12, []RackSlotInput{{NodeID: a, PositionU: 3, HeightU: 0}}, "at least 1 U"},
		"one shared U":  {"R", 12, []RackSlotInput{{NodeID: a, PositionU: 4, HeightU: 2}, {NodeID: b, PositionU: 5, HeightU: 1}}, "overlaps"},
		"inside":        {"R", 12, []RackSlotInput{{NodeID: a, PositionU: 2, HeightU: 6}, {NodeID: b, PositionU: 4, HeightU: 1}}, "overlaps"},
		"twice":         {"R", 12, []RackSlotInput{{NodeID: a, PositionU: 1, HeightU: 1}, {NodeID: a, PositionU: 5, HeightU: 1}}, "more than one slot"},
		"client":        {"R", 12, []RackSlotInput{{NodeID: "client:02:00:00:00:39:01", PositionU: 1, HeightU: 1}}, "adopted device"},
		"upper-case":    {"R", 12, []RackSlotInput{{NodeID: "device:02:00:00:00:39:AB", PositionU: 1, HeightU: 1}}, "adopted device"},
		"no name":       {"", 12, nil, "rack name"},
		"padded name":   {" R", 12, nil, "rack name"},
		"long name":     {strings.Repeat("r", MaxRackNameLength+1), 12, nil, "rack name"},
		"zero U rack":   {"R", 0, nil, "rack height"},
		"too tall rack": {"R", MaxRackHeightU + 1, nil, "rack height"},
	} {
		err := ValidateRack(c.rack, c.height, c.slots)
		if !errors.Is(err, ErrRackLayoutInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// One record per site: saves are revisioned and audited with the rack before
// and after; a stale revision writes nothing; labels come from the adopted
// device's name, never the client; a new slot must be an adopted device, but a
// slot whose device was removed keeps its place and label; removal keeps the
// row so revisions never repeat; a viewer cannot write.
func TestRackLayoutIsSharedRevisionedAndAudited(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := db.CreateAdmin(ctx, "viewer", "hash-2", RoleViewer, actorOf(owner))
	if err != nil {
		t.Fatal(err)
	}
	adopted := int64(1)
	gateway := &Device{MAC: "02:00:00:00:39:01", Host: "192.0.2.1", Name: "Studio gateway", AdoptedAt: &adopted}
	sw := &Device{MAC: "02:00:00:00:39:02", Host: "192.0.2.2", Name: "Core switch", AdoptedAt: &adopted}
	pending := &Device{MAC: "02:00:00:00:39:03", Host: "192.0.2.3", Name: "Pending"}
	for _, d := range []*Device{gateway, sw, pending} {
		if err := db.UpsertDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	gw, core := "device:02:00:00:00:39:01", "device:02:00:00:00:39:02"
	if got, err := db.RackLayout(ctx); err != nil || got.Revision != 0 || got.Rack != nil {
		t.Fatalf("empty = %+v, %v", got, err)
	}
	if _, _, err := db.SaveRackLayout(ctx, actorOf(viewer), 0, "R", 12, nil, 1000); !errors.Is(err, ErrRackActorForbidden) {
		t.Fatalf("viewer save: %v", err)
	}
	if _, _, err := db.SaveRackLayout(ctx, actorOf(owner), 0, "R", 12,
		[]RackSlotInput{{NodeID: "device:02:00:00:00:39:03", PositionU: 1, HeightU: 1}}, 1000); !errors.Is(err, ErrRackDeviceNotAdopted) {
		t.Fatalf("pending device placed: %v", err)
	}
	slots := []RackSlotInput{{NodeID: core, PositionU: 8, HeightU: 2}, {NodeID: gw, PositionU: 10, HeightU: 1}}
	saved, changed, err := db.SaveRackLayout(ctx, actorOf(owner), 0, "Studio rack", 12, slots, 2000)
	if err != nil || !changed || saved.Revision != 1 || saved.UpdatedBy != "owner" || saved.UpdatedAt != 2000 || saved.Rack == nil ||
		len(saved.Rack.Slots) != 2 || saved.Rack.Slots[0] != (RackSlot{NodeID: gw, Label: "Studio gateway", PositionU: 10, HeightU: 1}) {
		t.Fatalf("save = %+v, %v, %v", saved, changed, err)
	}
	if again, changed, err := db.SaveRackLayout(ctx, actorOf(owner), 1, "Studio rack", 12, slots, 3000); err != nil || changed || again.Revision != 1 {
		t.Fatalf("no-op = %+v, %v, %v", again, changed, err)
	}
	if cur, _, err := db.SaveRackLayout(ctx, actorOf(owner), 0, "Other", 12, nil, 3000); !errors.Is(err, ErrRackLayoutChanged) || cur.Revision != 1 {
		t.Fatalf("stale save: %+v, %v", cur, err)
	}

	// The gateway is removed from the inventory: its slot stays, with the name
	// it had, and can still be moved; a slot for a device never stored cannot
	// be added in its place.
	if _, err := db.sql.ExecContext(ctx, `DELETE FROM devices WHERE id=?`, gateway.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := db.RackLayout(ctx); err != nil || got.Rack.Slots[0].Label != "Studio gateway" {
		t.Fatalf("after removal = %+v, %v", got, err)
	}
	moved, changed, err := db.SaveRackLayout(ctx, actorOf(owner), 1, "Studio rack", 12,
		[]RackSlotInput{{NodeID: core, PositionU: 8, HeightU: 2}, {NodeID: gw, PositionU: 11, HeightU: 1}}, 4000)
	if err != nil || !changed || moved.Revision != 2 || moved.Rack.Slots[0].Label != "Studio gateway" || moved.Rack.Slots[0].PositionU != 11 {
		t.Fatalf("kept slot moved = %+v, %v, %v", moved, changed, err)
	}
	if _, _, err := db.SaveRackLayout(ctx, actorOf(owner), 2, "Studio rack", 12,
		[]RackSlotInput{{NodeID: "device:02:00:00:00:39:09", PositionU: 1, HeightU: 1}}, 5000); !errors.Is(err, ErrRackDeviceNotAdopted) {
		t.Fatalf("unknown device placed: %v", err)
	}
	// Once dropped, a removed device's slot cannot come back.
	dropped, _, err := db.SaveRackLayout(ctx, actorOf(owner), 2, "Studio rack", 12, []RackSlotInput{{NodeID: core, PositionU: 8, HeightU: 2}}, 5000)
	if err != nil || dropped.Revision != 3 {
		t.Fatalf("drop = %+v, %v", dropped, err)
	}
	if _, _, err := db.SaveRackLayout(ctx, actorOf(owner), 3, "Studio rack", 12,
		[]RackSlotInput{{NodeID: core, PositionU: 8, HeightU: 2}, {NodeID: gw, PositionU: 11, HeightU: 1}}, 6000); !errors.Is(err, ErrRackDeviceNotAdopted) {
		t.Fatalf("dropped slot restored: %v", err)
	}

	removed, changed, err := db.RemoveRackLayout(ctx, actorOf(owner), 3, 7000)
	if err != nil || !changed || removed.Revision != 4 || removed.Rack != nil {
		t.Fatalf("remove = %+v, %v, %v", removed, changed, err)
	}
	if _, changed, err := db.RemoveRackLayout(ctx, actorOf(owner), 4, 8000); err != nil || changed {
		t.Fatalf("second remove changed=%v err=%v", changed, err)
	}
	if _, _, err := db.SaveRackLayout(ctx, actorOf(owner), 0, "Studio rack", 12, nil, 9000); !errors.Is(err, ErrRackLayoutChanged) {
		t.Fatalf("an editor opened before the first save saved after the removal: %v", err)
	}

	rows, err := db.sql.Query(`SELECT event,detail_json FROM events WHERE event IN (?,?) ORDER BY id`, RackLayoutSaveEvent, RackLayoutRemoveEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	var details []map[string]any
	for rows.Next() {
		var event, raw string
		if err := rows.Scan(&event, &raw); err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatal(err)
		}
		events, details = append(events, event), append(details, d)
	}
	if strings.Join(events, ",") != "topology_rack.save,topology_rack.save,topology_rack.save,topology_rack.remove" {
		t.Fatalf("audit events = %v", events)
	}
	first, last := details[0], details[3]
	if first["from"] != nil || first["to"].(map[string]any)["name"] != "Studio rack" || first["actor_username"] != "owner" ||
		first["router_changed"] != false || last["to"] != nil || last["from"].(map[string]any)["height_u"] != float64(12) {
		t.Fatalf("audit details = %v", details)
	}
}
