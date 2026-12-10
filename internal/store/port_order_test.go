package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// No row is name order. Each change, including going back to name order,
// leaves one audit row with the order before and after; a no-op leaves none;
// an editor opened before another change saves nothing; a bad list is
// refused; deleting the device takes its order with it.
func TestPortOrderIsAuditedRevisionedAndGoesWithTheDevice(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	dev := &Device{MAC: "02:00:00:00:28:01", Host: "192.0.2.28", Name: "switch"}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if o, err := db.PortOrder(ctx, dev.ID); err != nil || o.Keys != nil || o.Revision != 0 {
		t.Fatalf("default = %+v, %v", o, err)
	}
	order := []string{"wan", "lan4", "lan3", "lan2", "lan1"}
	saved, changed, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 0, order)
	if err != nil || !changed || saved.Revision != 1 || strings.Join(saved.Keys, ",") != "wan,lan4,lan3,lan2,lan1" ||
		saved.ChangedBy != "owner" {
		t.Fatalf("save = %+v, %v, %v", saved, changed, err)
	}
	if _, changed, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 1, order); err != nil || changed {
		t.Fatalf("no-op changed=%v err=%v", changed, err)
	}
	if cur, _, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 0, nil); !errors.Is(err, ErrPortOrderChanged) || cur.Revision != 1 {
		t.Fatalf("stale revision: %+v, %v", cur, err)
	}
	for name, bad := range map[string][]string{
		"duplicate":  {"lan1", "lan1"},
		"not a name": {"lan 1"},
		"too long":   {"a-very-long-interface-name"},
	} {
		if _, _, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 1, bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, _, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID+99, dev.MAC, 0, order); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown device: %v", err)
	}
	// A clear keeps the revision moving, so an editor opened at revision 1 cannot save over the
	// save that follows a clear (save, clear, save would otherwise reach revision 1 again).
	cleared, changed, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 1, nil)
	if err != nil || !changed || cleared.Revision != 2 || cleared.Keys != nil {
		t.Fatalf("clear = %+v, %v, %v", cleared, changed, err)
	}
	if _, _, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 1, order); !errors.Is(err, ErrPortOrderChanged) {
		t.Fatalf("save at the revision before the clear: %v, want refused", err)
	}
	rows, err := db.sql.Query(`SELECT detail_json FROM events WHERE event=? ORDER BY id`, PortOrderEvent)
	if err != nil {
		t.Fatal(err)
	}
	var audits []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		audits = append(audits, d)
	}
	rows.Close()
	if len(audits) != 2 || !strings.Contains(audits[0], `"from_order":[]`) ||
		!strings.Contains(audits[0], `"order":["wan","lan4","lan3","lan2","lan1"]`) ||
		!strings.Contains(audits[1], `"order":[]`) || !strings.Contains(audits[0], `"router_changed":false`) ||
		!strings.Contains(audits[0], `"actor_username":"owner"`) {
		t.Fatalf("audits = %q", audits)
	}
	if again, _, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 2, order); err != nil || again.Revision != 3 {
		t.Fatalf("save after clear = %+v, %v", again, err)
	}
	// The ID is re-used by another device after deletion: an edit validated against the old one writes nothing.
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=?`, dev.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM device_port_order`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("order rows after device deletion = %d, %v", n, err)
	}
	other := &Device{ID: dev.ID, MAC: "02:00:00:00:28:02", Host: "192.0.2.29", Name: "replacement"}
	if err := db.UpsertDevice(ctx, other); err != nil {
		t.Fatal(err)
	}
	if other.ID == dev.ID {
		if _, _, err := db.SetPortOrder(ctx, actorOf(owner), dev.ID, dev.MAC, 0, order); !errors.Is(err, ErrPortOrderDeviceReplaced) {
			t.Fatalf("edit for a replaced device: %v, want ErrPortOrderDeviceReplaced", err)
		}
	}
	if _, _, err := db.SetPortOrder(ctx, actorOf(owner), other.ID, dev.MAC, 0, order); !errors.Is(err, ErrPortOrderDeviceReplaced) {
		t.Fatalf("edit naming another device's MAC: %v, want ErrPortOrderDeviceReplaced", err)
	}
}
