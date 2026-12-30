package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// Two editors who opened the same revision save at once: exactly one wins,
// the other gets the winner's rack and writes nothing, and the audit log has
// one entry. If the audit entry cannot be written, the rack is not either.
func TestRackLayoutWritesAreSerializedAndAtomicWithTheAudit(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	adopted := int64(1)
	for _, mac := range []string{"02:00:00:00:39:01", "02:00:00:00:39:02"} {
		if err := db.UpsertDevice(ctx, &Device{MAC: mac, Host: "192.0.2.1", Name: mac, AdoptedAt: &adopted}); err != nil {
			t.Fatal(err)
		}
	}
	audits := func() int {
		var n int
		if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE event IN (?,?)`, RackLayoutSaveEvent, RackLayoutRemoveEvent).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, slot := range []RackSlotInput{{NodeID: "device:02:00:00:00:39:01", PositionU: 1, HeightU: 1}, {NodeID: "device:02:00:00:00:39:02", PositionU: 1, HeightU: 1}} {
		wg.Add(1)
		go func(i int, slot RackSlotInput) {
			defer wg.Done()
			_, _, results[i] = db.SaveRackLayout(ctx, actorOf(owner), 0, "R", 12, []RackSlotInput{slot}, int64(1000+i))
		}(i, slot)
	}
	wg.Wait()
	won, lost := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrRackLayoutChanged):
			lost++
		default:
			t.Fatalf("concurrent save: %v", err)
		}
	}
	if won != 1 || lost != 1 || audits() != 1 {
		t.Fatalf("won=%d lost=%d audits=%d, want 1, 1, 1", won, lost, audits())
	}
	stored, err := db.RackLayout(ctx)
	if err != nil || stored.Revision != 1 || len(stored.Rack.Slots) != 1 {
		t.Fatalf("stored = %+v, %v", stored, err)
	}

	// The audit insert fails: the save returns the error and the rack stays.
	if _, err := db.sql.ExecContext(ctx, `CREATE TEMP TRIGGER refuse_rack_audit BEFORE INSERT ON events
WHEN NEW.event LIKE 'topology_rack.%' BEGIN SELECT RAISE(ABORT, 'audit refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SaveRackLayout(ctx, actorOf(owner), 1, "Other", 12, nil, 2000); err == nil || !strings.Contains(err.Error(), "audit refused") {
		t.Fatalf("a save whose audit entry failed: %v", err)
	}
	if _, _, err := db.RemoveRackLayout(ctx, actorOf(owner), 1, 2000); err == nil || !strings.Contains(err.Error(), "audit refused") {
		t.Fatalf("a removal whose audit entry failed: %v", err)
	}
	after, err := db.RackLayout(ctx)
	if err != nil || after.Revision != 1 || after.Rack == nil || after.Rack.Name != "R" || audits() != 1 {
		t.Fatalf("after a refused audit = %+v, %v (audits %d)", after, err, audits())
	}
}
