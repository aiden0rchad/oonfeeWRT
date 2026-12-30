package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// openTopologyEditDB opens a fresh store and returns a function that opens
// the same file again.
func openTopologyEditDB(t *testing.T) (*DB, func() (*DB, error)) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	return db, func() (*DB, error) { return Open(ctx, driver, path, keeper) }
}

// A v32 database gains an empty shared layout and no pins; the attestation
// refuses a pin table whose self-pin rule was dropped.
func TestSchema33AddsLayoutAndPins(t *testing.T) {
	ctx := context.Background()
	db, reopen := openTopologyEditDB(t)
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE topology_pins;
DROP TABLE topology_layouts;
UPDATE schema_version SET version=32 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := reopen()
	if err != nil {
		t.Fatalf("migrate v32: %v", err)
	}
	layout, err := db.TopologyLayout(ctx, "current")
	if err != nil || layout.Revision != 0 || len(layout.Positions) != 0 {
		t.Fatalf("migrated layout=%+v err=%v", layout, err)
	}
	if pins, err := db.TopologyPins(ctx); err != nil || len(pins) != 0 {
		t.Fatalf("migrated pins=%+v err=%v", pins, err)
	}
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE topology_pins;
CREATE TABLE topology_pins (
  id INTEGER PRIMARY KEY,
  child_node TEXT NOT NULL,
  parent_node TEXT NOT NULL,
  parent_port TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL
);
CREATE UNIQUE INDEX topology_pins_child ON topology_pins(child_node);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := reopen(); err == nil || !strings.Contains(err.Error(), "schema v33 attestation") {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("loosened pin table accepted: %v", err)
	}
}

// The attestation reads SQLite's own word on the layout table's kind and the
// pin id's AUTOINCREMENT: dropping either keeps every column and check.
func TestSchema33RefusesDroppedTableProperties(t *testing.T) {
	ctx := context.Background()
	for name, alteration := range map[string]string{
		"layouts with a rowid": `DROP TABLE topology_layouts;
CREATE TABLE topology_layouts (
  site_uuid TEXT NOT NULL,
  mode TEXT NOT NULL CHECK (mode IN ('current','history')),
  revision INTEGER NOT NULL CHECK (revision > 0),
  positions_json TEXT NOT NULL CHECK (json_valid(positions_json) AND length(positions_json) <= 1000000),
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL,
  PRIMARY KEY (site_uuid, mode)
);`,
		"pins reusing ids": `DROP TABLE topology_pins;
CREATE TABLE topology_pins (
  id INTEGER PRIMARY KEY,
  child_node TEXT NOT NULL,
  parent_node TEXT NOT NULL,
  parent_port TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL,
  CHECK (child_node <> parent_node)
);
CREATE UNIQUE INDEX topology_pins_child ON topology_pins(child_node);`,
	} {
		db, reopen := openTopologyEditDB(t)
		if _, err := db.SQL().ExecContext(ctx, "BEGIN;\n"+alteration+"\nCOMMIT"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if reopened, err := reopen(); err == nil || !strings.Contains(err.Error(), "schema v33 attestation") {
			if reopened != nil {
				reopened.Close()
			}
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
}

// Two people arranging at once: the second save, made from the revision both
// read, writes nothing and returns the first person's layout.
func TestTopologyLayoutRefusesASaveOverAnUnseenRevision(t *testing.T) {
	ctx := context.Background()
	db, _ := openTopologyEditDB(t)
	defer db.Close()
	first, err := db.SaveTopologyLayout(ctx, "current", 0, map[string]TopologyPosition{"device:1": {X: 300, Y: 100}}, "alice", 10)
	if err != nil || first.Revision != 1 || first.UpdatedBy != "alice" {
		t.Fatalf("first save=%+v err=%v", first, err)
	}
	stale, err := db.SaveTopologyLayout(ctx, "current", 0, map[string]TopologyPosition{"device:1": {X: 900, Y: 900}}, "bob", 11)
	if !errors.Is(err, ErrTopologyLayoutChanged) || stale.Revision != 1 || stale.Positions["device:1"] != (TopologyPosition{X: 300, Y: 100}) {
		t.Fatalf("stale save=%+v err=%v, want alice's layout and a conflict", stale, err)
	}
	second, err := db.SaveTopologyLayout(ctx, "current", 1, map[string]TopologyPosition{}, "bob", 12)
	if err != nil || second.Revision != 2 || len(second.Positions) != 0 {
		t.Fatalf("reset save=%+v err=%v", second, err)
	}
	// Modes are separate arrangements.
	if history, err := db.TopologyLayout(ctx, "history"); err != nil || history.Revision != 0 {
		t.Fatalf("history layout=%+v err=%v", history, err)
	}
}

func TestTopologyLayoutKeepsTheBrowserBounds(t *testing.T) {
	ctx := context.Background()
	db, _ := openTopologyEditDB(t)
	defer db.Close()
	tooMany := map[string]TopologyPosition{}
	for i := 0; i <= MaxTopologyLayoutNodes; i++ {
		tooMany["node:"+strconv.Itoa(i)] = TopologyPosition{X: 1, Y: 1}
	}
	for name, positions := range map[string]map[string]TopologyPosition{
		"negative": {"a": {X: -1, Y: 5}},
		"too far":  {"a": {X: MaxTopologyLayoutCoordinate + 1, Y: 5}},
		"empty id": {"": {X: 1, Y: 1}},
		"long id":  {strings.Repeat("a", MaxTopologyLayoutIDLength+1): {X: 1, Y: 1}},
		"too many": tooMany,
		"control":  {"a\nb": {X: 1, Y: 1}},
	} {
		if _, err := db.SaveTopologyLayout(ctx, "current", 0, positions, "alice", 1); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	edge := map[string]TopologyPosition{strings.Repeat("a", MaxTopologyLayoutIDLength): {X: MaxTopologyLayoutCoordinate, Y: 0}}
	if _, err := db.SaveTopologyLayout(ctx, "current", 0, edge, "alice", 1); err != nil {
		t.Fatalf("boundary layout refused: %v", err)
	}
}

type pinAudit struct {
	Event  string
	Detail map[string]any
}

func pinAudits(t *testing.T, db *DB) []pinAudit {
	t.Helper()
	events, err := db.QueryEvents(context.Background(), "audit", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []pinAudit
	for _, event := range events {
		if !strings.HasPrefix(event.Event, "topology_pin.") {
			continue
		}
		raw, err := json.Marshal(event.Detail)
		if err != nil {
			t.Fatal(err)
		}
		audit := pinAudit{Event: event.Event}
		if err := json.Unmarshal(raw, &audit.Detail); err != nil {
			t.Fatalf("detail %s: %v", raw, err)
		}
		out = append(out, audit)
	}
	return out
}

const (
	pinSwitch = "device:02:00:00:00:00:03"
	pinAP     = "device:02:00:00:00:00:02"
	pinGW     = "device:02:00:00:00:00:01"
)

// Every pin and unpin is audited with who did it; a repeated identical pin
// writes nothing; pins alone may not form a loop.
func TestTopologyPinsAreAuditedAndRefuseLoops(t *testing.T) {
	ctx := context.Background()
	db, _ := openTopologyEditDB(t)
	defer db.Close()
	pin, changed, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinSwitch, ParentNode: pinAP, ParentPort: "lan2", CreatedAt: 1000, CreatedBy: "alice"}, 7)
	if err != nil || !changed || pin.ID <= 0 {
		t.Fatalf("pin=%+v changed=%v err=%v", pin, changed, err)
	}
	if _, changed, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinSwitch, ParentNode: pinAP, ParentPort: "lan2", CreatedAt: 2000, CreatedBy: "bob"}, 8); err != nil || changed {
		t.Fatalf("identical pin changed=%v err=%v", changed, err)
	}
	moved, _, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinSwitch, ParentNode: pinGW, CreatedAt: 3000, CreatedBy: "bob"}, 8)
	if err != nil || moved.ID != pin.ID || moved.CreatedBy != "bob" {
		t.Fatalf("moved pin=%+v err=%v", moved, err)
	}
	// gateway -> switch would close switch -> gateway.
	if _, _, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinGW, ParentNode: pinSwitch, CreatedAt: 4000, CreatedBy: "bob"}, 8); !errors.Is(err, ErrTopologyPinCycle) {
		t.Fatalf("loop err=%v", err)
	}
	for _, bad := range []model.TopologyPin{
		{ChildNode: pinGW, ParentNode: pinGW},
		{ChildNode: "client:02:00:00:00:00:09", ParentNode: "client:02:00:00:00:00:08"},
		{ChildNode: "device:02:00:00:00:00:0A", ParentNode: pinGW},
		{ChildNode: pinAP, ParentNode: pinGW, ParentPort: "lan 1"},
	} {
		bad.CreatedAt, bad.CreatedBy = 1, "alice"
		if _, _, err := db.SetTopologyPin(ctx, bad, 7); err == nil {
			t.Errorf("invalid pin %+v accepted", bad)
		}
	}
	// A removal made from the pin as first read (alice's, at 1000) is refused:
	// bob re-pinned the switch since, keeping the id.
	if _, err := db.RemoveTopologyPin(ctx, pin.ID, pin.CreatedAt, 9, "carol", 5000); !errors.Is(err, ErrTopologyPinChanged) {
		t.Fatalf("stale removal err=%v", err)
	}
	removed, err := db.RemoveTopologyPin(ctx, pin.ID, moved.CreatedAt, 9, "carol", 5000)
	if err != nil || removed.ParentNode != pinGW {
		t.Fatalf("removed=%+v err=%v", removed, err)
	}
	if _, err := db.RemoveTopologyPin(ctx, pin.ID, moved.CreatedAt, 9, "carol", 5001); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second removal err=%v", err)
	}
	// A removed pin's id is never given to the next pin.
	next, _, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinSwitch, ParentNode: pinAP, CreatedAt: 6000, CreatedBy: "alice"}, 7)
	if err != nil || next.ID == pin.ID {
		t.Fatalf("next pin=%+v err=%v, want a new id after %d", next, err, pin.ID)
	}
	audits := pinAudits(t, db)
	if len(audits) != 4 {
		t.Fatalf("audits=%+v, want set, move, remove, set", audits)
	}
	// Newest first.
	if audits[1].Event != "topology_pin.remove" || audits[1].Detail["username"] != "carol" || audits[1].Detail["pinned_by"] != "bob" {
		t.Fatalf("remove audit=%+v", audits[1])
	}
	if audits[2].Event != "topology_pin.set" || audits[2].Detail["username"] != "bob" || audits[2].Detail["previous_parent_id"] != pinAP {
		t.Fatalf("move audit=%+v", audits[2])
	}
	if audits[3].Detail["username"] != "alice" || audits[3].Detail["parent_port"] != "lan2" {
		t.Fatalf("first audit=%+v", audits[3])
	}
}

// A re-pin within the same millisecond still takes a new version, so a
// removal made from the earlier reading cannot remove it.
func TestTopologyRepinAlwaysTakesANewVersion(t *testing.T) {
	ctx := context.Background()
	db, _ := openTopologyEditDB(t)
	defer db.Close()
	first, _, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinSwitch, ParentNode: pinAP, CreatedAt: 1000, CreatedBy: "alice"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	second, changed, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: pinSwitch, ParentNode: pinGW, CreatedAt: 1000, CreatedBy: "bob"}, 8)
	if err != nil || !changed || second.CreatedAt <= first.CreatedAt {
		t.Fatalf("second=%+v changed=%v err=%v, want a later version than %d", second, changed, err, first.CreatedAt)
	}
}

// The table holds 1,000 pins: a 1,001st child is refused, a re-pin of one of
// the 1,000 is not.
func TestTopologyPinLimit(t *testing.T) {
	ctx := context.Background()
	db, _ := openTopologyEditDB(t)
	defer db.Close()
	child := func(i int) string {
		return fmt.Sprintf("client:02:00:00:%02x:%02x:%02x", i>>16&0xff, i>>8&0xff, i&0xff)
	}
	for i := 0; i < MaxTopologyPins; i++ {
		if _, _, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: child(i), ParentNode: pinAP, CreatedAt: 1, CreatedBy: "alice"}, 7); err != nil {
			t.Fatalf("pin %d: %v", i, err)
		}
	}
	if _, _, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: child(MaxTopologyPins), ParentNode: pinAP, CreatedAt: 2, CreatedBy: "alice"}, 7); !errors.Is(err, ErrTopologyPinLimit) {
		t.Fatalf("pin 1001 err=%v", err)
	}
	if _, changed, err := db.SetTopologyPin(ctx, model.TopologyPin{ChildNode: child(0), ParentNode: pinGW, CreatedAt: 2, CreatedBy: "alice"}, 7); err != nil || !changed {
		t.Fatalf("re-pin at capacity changed=%v err=%v", changed, err)
	}
}

type layoutBoundsCase struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	Char  string   `json:"char"`
	Times int      `json:"times"`
	Pad   int      `json:"pad"`
	X     *float64 `json:"x"`
	Y     *float64 `json:"y"`
	Bytes int      `json:"bytes"`
	Valid bool     `json:"valid"`
}

// The cases ui/src/screens/Topology.layout.ts checks too: the browser and the
// controller agree on every bound, measured the same way.
func TestTopologyLayoutBoundsMatchTheBrowser(t *testing.T) {
	raw, err := os.ReadFile("testdata/topology_layout_bounds.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []layoutBoundsCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		positions := map[string]TopologyPosition{}
		x, y := 20_000.0, 20_000.0
		if c.X != nil {
			x = *c.X
		}
		if c.Y != nil {
			y = *c.Y
		}
		for i := 0; i < c.Count; i++ {
			id := strings.Repeat(c.Char, c.Times) + fmt.Sprintf("%04d", i)
			if i == 0 {
				id += strings.Repeat("a", c.Pad)
			}
			positions[id] = TopologyPosition{X: x, Y: y}
		}
		err := ValidateTopologyLayout(positions)
		if (err == nil) != c.Valid {
			t.Errorf("%s: err=%v, want valid=%v", c.Name, err, c.Valid)
		}
		if err != nil && !errors.Is(err, ErrTopologyLayoutInvalid) {
			t.Errorf("%s: err=%v does not wrap ErrTopologyLayoutInvalid", c.Name, err)
		}
		if encoded, err := encodeTopologyLayout(positions); err == nil && len(encoded) != c.Bytes {
			t.Errorf("%s: %d bytes, want %d", c.Name, len(encoded), c.Bytes)
		}
	}
	if err := ValidateTopologyLayout(nil); !errors.Is(err, ErrTopologyLayoutInvalid) {
		t.Errorf("nil positions err=%v, want refused: only {} resets", err)
	}
}

// Two first saves on a database without a site row: one wins revision 1, the
// other is told the layout changed. Neither fails on the site row.
func TestTopologyLayoutFirstSavesRaceOnTheRevision(t *testing.T) {
	ctx := context.Background()
	db, _ := openTopologyEditDB(t)
	defer db.Close()
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM site`); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, who := range []string{"alice", "bob"} {
		go func(who string) {
			_, err := db.SaveTopologyLayout(ctx, "current", 0, map[string]TopologyPosition{"device:1": {X: 300, Y: 100}}, who, 10)
			errs <- err
		}(who)
	}
	var won, refused int
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			won++
		case errors.Is(err, ErrTopologyLayoutChanged):
			refused++
		default:
			t.Fatalf("first save err=%v", err)
		}
	}
	if won != 1 || refused != 1 {
		t.Fatalf("won=%d refused=%d", won, refused)
	}
}
