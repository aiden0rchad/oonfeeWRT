package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// The shared topology layout keeps the bounds the browser applied to the
// arrangement it saved for itself (ui/src/screens/Topology.layout.ts): at most
// 2,000 nodes, ids of 1 to 512 UTF-16 code units (a JavaScript string's
// length) with no control character, coordinates from 0 to 20,000 map
// pixels, and at most 1,000,000 bytes of UTF-8 JSON, encoded as JavaScript's
// JSON.stringify does (no HTML escaping). Both sides check the same cases:
// testdata/topology_layout_bounds.json.
const (
	MaxTopologyLayoutNodes      = 2_000
	MaxTopologyLayoutIDLength   = 512
	MaxTopologyLayoutCoordinate = 20_000
	MaxTopologyLayoutJSON       = 1_000_000
	// MaxTopologyPins bounds the pin table; a site with more statements than
	// this has stopped describing its network and started replacing it.
	MaxTopologyPins = 1_000
	// MaxTopologyPinPort is the longest parent port a pin can name.
	MaxTopologyPinPort = 32
)

var (
	// ErrTopologyLayoutChanged is returned when a save names a revision
	// that is no longer the stored one: someone else saved first.
	ErrTopologyLayoutChanged = errors.New("store: the shared topology layout changed since it was read")
	// ErrTopologyLayoutInvalid wraps every bound a layout breaks.
	ErrTopologyLayoutInvalid = errors.New("store: invalid topology layout")
	// ErrTopologyPinCycle is returned when pins alone would make a node its
	// own ancestor.
	ErrTopologyPinCycle = errors.New("store: the pin would make a node its own ancestor through other pins")
	// ErrTopologyPinLimit is returned when the pin table is full.
	ErrTopologyPinLimit = fmt.Errorf("store: at most %d pins can be kept", MaxTopologyPins)
	// ErrTopologyPinChanged is returned when a removal names a pin version
	// that is no longer stored: someone re-pinned the child since.
	ErrTopologyPinChanged = errors.New("store: the pin changed since it was read")
)

// TopologyPosition is the centre of one node on the shared map, in map pixels.
type TopologyPosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// TopologyLayout is the shared arrangement of one mode. Revision 0 means it
// was never saved, and the map draws its automatic placement.
type TopologyLayout struct {
	Mode      string                      `json:"mode"`
	Revision  int64                       `json:"revision"`
	Positions map[string]TopologyPosition `json:"positions"`
	UpdatedAt int64                       `json:"updated_at"`
	UpdatedBy string                      `json:"updated_by"`
}

// ValidTopologyLayoutMode reports whether mode names a stored arrangement.
func ValidTopologyLayoutMode(mode string) bool { return mode == "current" || mode == "history" }

// ValidateTopologyLayout applies the browser's bounds to a whole layout. Every
// error wraps ErrTopologyLayoutInvalid.
func ValidateTopologyLayout(positions map[string]TopologyPosition) error {
	_, err := encodeTopologyLayout(positions)
	return err
}

func encodeTopologyLayout(positions map[string]TopologyPosition) (string, error) {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrTopologyLayoutInvalid, fmt.Sprintf(format, args...))
	}
	if positions == nil {
		return "", invalid("positions must be an object; {} restores the automatic layout")
	}
	if len(positions) > MaxTopologyLayoutNodes {
		return "", invalid("a layout can hold at most %d nodes", MaxTopologyLayoutNodes)
	}
	for id, position := range positions {
		if id == "" || !utf8.ValidString(id) || utf16Length(id) > MaxTopologyLayoutIDLength ||
			strings.IndexFunc(id, unicode.IsControl) >= 0 {
			return "", invalid("a layout node id must be 1 to %d printable characters", MaxTopologyLayoutIDLength)
		}
		for _, value := range []float64{position.X, position.Y} {
			if math.IsNaN(value) || value < 0 || value > MaxTopologyLayoutCoordinate {
				return "", invalid("layout coordinates must be from 0 to %d", MaxTopologyLayoutCoordinate)
			}
		}
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	// JSON.stringify does not escape <, > and &; counting Go's \u0026 would
	// refuse a layout the browser measured as within the bound.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(positions); err != nil {
		return "", invalid("%v", err)
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(raw) > MaxTopologyLayoutJSON {
		return "", invalid("a layout can be at most %d bytes of JSON", MaxTopologyLayoutJSON)
	}
	return string(raw), nil
}

// utf16Length is the length JavaScript reports for s.
func utf16Length(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func siteUUIDOn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	var uuid string
	if err := q.QueryRowContext(ctx, `SELECT uuid FROM site WHERE id=1`).Scan(&uuid); err != nil {
		return "", err
	}
	return uuid, nil
}

func topologyLayoutOn(ctx context.Context, tx *sql.Tx, mode string) (TopologyLayout, error) {
	layout := TopologyLayout{Mode: mode, Positions: map[string]TopologyPosition{}}
	uuid, err := siteUUIDOn(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		// No site row yet: nothing could have been saved for it.
		return layout, nil
	}
	if err != nil {
		return TopologyLayout{}, fmt.Errorf("store: read site for topology layout: %w", err)
	}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT revision,positions_json,updated_at,updated_by FROM topology_layouts
WHERE site_uuid=? AND mode=?`, uuid, mode).Scan(&layout.Revision, &raw, &layout.UpdatedAt, &layout.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return layout, nil
	}
	if err != nil {
		return TopologyLayout{}, fmt.Errorf("store: read topology layout: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &layout.Positions); err != nil {
		return TopologyLayout{}, fmt.Errorf("store: decode topology layout: %w", err)
	}
	if layout.Positions == nil {
		layout.Positions = map[string]TopologyPosition{}
	}
	return layout, nil
}

// TopologyLayout returns the shared arrangement of one mode for this site.
func (db *DB) TopologyLayout(ctx context.Context, mode string) (TopologyLayout, error) {
	if !ValidTopologyLayoutMode(mode) {
		return TopologyLayout{}, fmt.Errorf("store: unknown topology layout mode %q", mode)
	}
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TopologyLayout{}, fmt.Errorf("store: begin topology layout read: %w", err)
	}
	defer tx.Rollback()
	return topologyLayoutOn(ctx, tx, mode)
}

// SaveTopologyLayout replaces the shared arrangement of one mode, provided
// revision is the one stored now (0 for a layout never saved). Otherwise it
// returns the stored layout with ErrTopologyLayoutChanged and writes nothing:
// whoever saves second over a layout they have not seen is told so, rather
// than silently replacing the first person's arrangement. An empty positions
// map is a saved reset to the automatic placement.
func (db *DB) SaveTopologyLayout(ctx context.Context, mode string, revision int64,
	positions map[string]TopologyPosition, username string, at int64) (TopologyLayout, error) {
	if !ValidTopologyLayoutMode(mode) {
		return TopologyLayout{}, fmt.Errorf("store: unknown topology layout mode %q", mode)
	}
	raw, err := encodeTopologyLayout(positions)
	if err != nil {
		return TopologyLayout{}, err
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return TopologyLayout{}, fmt.Errorf("store: begin topology layout save: %w", err)
	}
	defer tx.Rollback()
	// The layout is keyed by the site UUID. The row is created on first use
	// inside this transaction, idempotently, so two first saves race on the
	// revision (one gets ErrTopologyLayoutChanged), never on the site row.
	uuid, err := newSiteUUID()
	if err != nil {
		return TopologyLayout{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO site (id, uuid, name) VALUES (1, ?, 'Site')`, uuid); err != nil {
		return TopologyLayout{}, fmt.Errorf("store: create site for topology layout: %w", err)
	}
	uuid, err = siteUUIDOn(ctx, tx)
	if err != nil {
		return TopologyLayout{}, fmt.Errorf("store: read site for topology layout: %w", err)
	}
	stored, err := topologyLayoutOn(ctx, tx, mode)
	if err != nil {
		return TopologyLayout{}, err
	}
	if stored.Revision != revision {
		return stored, ErrTopologyLayoutChanged
	}
	next := TopologyLayout{Mode: mode, Revision: revision + 1, UpdatedAt: at, UpdatedBy: username}
	if _, err := tx.ExecContext(ctx, `INSERT INTO topology_layouts
(site_uuid,mode,revision,positions_json,updated_at,updated_by) VALUES (?,?,?,?,?,?)
ON CONFLICT(site_uuid,mode) DO UPDATE SET revision=excluded.revision,positions_json=excluded.positions_json,
 updated_at=excluded.updated_at,updated_by=excluded.updated_by`,
		uuid, mode, next.Revision, raw, at, username); err != nil {
		return TopologyLayout{}, fmt.Errorf("store: write topology layout: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return TopologyLayout{}, fmt.Errorf("store: commit topology layout: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &next.Positions); err != nil {
		return TopologyLayout{}, err
	}
	return next, nil
}

// ValidTopologyPinChild reports whether ref names a node a pin can place: a
// managed device or a client, by canonical lower-case MAC.
func ValidTopologyPinChild(ref string) bool {
	kind, mac, ok := strings.Cut(ref, ":")
	return ok && (kind == "device" || kind == "client") && canonicalPinMAC(mac)
}

// ValidTopologyPinParent reports whether ref names a node a pin can hang a
// child from: a managed device only.
func ValidTopologyPinParent(ref string) bool {
	mac, ok := strings.CutPrefix(ref, "device:")
	return ok && canonicalPinMAC(mac)
}

// ValidTopologyPinPort reports whether port is empty or a plausible interface
// or switch-port name.
func ValidTopologyPinPort(port string) bool {
	if len(port) > MaxTopologyPinPort {
		return false
	}
	for _, r := range port {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:@+-", r)) {
			return false
		}
	}
	return true
}

func canonicalPinMAC(mac string) bool {
	if len(mac) != 17 {
		return false
	}
	for i := 0; i < len(mac); i++ {
		c := mac[i]
		if i%3 == 2 {
			if c != ':' {
				return false
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func topologyPinsOn(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]model.TopologyPin, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,child_node,parent_node,parent_port,created_at,created_by
FROM topology_pins ORDER BY child_node`)
	if err != nil {
		return nil, fmt.Errorf("store: read topology pins: %w", err)
	}
	defer rows.Close()
	pins := []model.TopologyPin{}
	for rows.Next() {
		var pin model.TopologyPin
		if err := rows.Scan(&pin.ID, &pin.ChildNode, &pin.ParentNode, &pin.ParentPort, &pin.CreatedAt, &pin.CreatedBy); err != nil {
			return nil, fmt.Errorf("store: scan topology pin: %w", err)
		}
		pins = append(pins, pin)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read topology pins: %w", err)
	}
	return pins, nil
}

// TopologyPins returns every pin, by child node.
func (db *DB) TopologyPins(ctx context.Context) ([]model.TopologyPin, error) {
	return topologyPinsOn(ctx, db.sql)
}

// SetTopologyPin places pin.ChildNode under pin.ParentNode (and port),
// replacing that child's earlier pin, and writes the audit event in the same
// transaction: no pin exists without a record of who stated it. A save that
// changes nothing writes nothing and returns false.
func (db *DB) SetTopologyPin(ctx context.Context, pin model.TopologyPin, actorID int64) (model.TopologyPin, bool, error) {
	if !ValidTopologyPinChild(pin.ChildNode) || !ValidTopologyPinParent(pin.ParentNode) ||
		!ValidTopologyPinPort(pin.ParentPort) || pin.ChildNode == pin.ParentNode {
		return model.TopologyPin{}, false, errors.New("store: invalid topology pin")
	}
	if pin.CreatedBy == "" || pin.CreatedAt <= 0 {
		return model.TopologyPin{}, false, errors.New("store: a topology pin needs its author and time")
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return model.TopologyPin{}, false, fmt.Errorf("store: begin topology pin: %w", err)
	}
	defer tx.Rollback()
	pins, err := topologyPinsOn(ctx, tx)
	if err != nil {
		return model.TopologyPin{}, false, err
	}
	parentOf := make(map[string]string, len(pins)+1)
	var previous *model.TopologyPin
	for i := range pins {
		parentOf[pins[i].ChildNode] = pins[i].ParentNode
		if pins[i].ChildNode == pin.ChildNode {
			previous = &pins[i]
		}
	}
	if previous != nil && previous.ParentNode == pin.ParentNode && previous.ParentPort == pin.ParentPort {
		return *previous, false, nil
	}
	if previous == nil && len(pins) >= MaxTopologyPins {
		return model.TopologyPin{}, false, ErrTopologyPinLimit
	}
	// created_at is the pin's version (RemoveTopologyPin): a changed re-pin
	// always takes a later one, even within the same millisecond.
	if previous != nil && pin.CreatedAt <= previous.CreatedAt {
		pin.CreatedAt = previous.CreatedAt + 1
	}
	parentOf[pin.ChildNode] = pin.ParentNode
	for at, steps := pin.ParentNode, 0; at != ""; at, steps = parentOf[at], steps+1 {
		if at == pin.ChildNode || steps > len(parentOf) {
			return model.TopologyPin{}, false, ErrTopologyPinCycle
		}
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO topology_pins (child_node,parent_node,parent_port,created_at,created_by)
VALUES (?,?,?,?,?)
ON CONFLICT(child_node) DO UPDATE SET parent_node=excluded.parent_node,parent_port=excluded.parent_port,
 created_at=excluded.created_at,created_by=excluded.created_by
RETURNING id`, pin.ChildNode, pin.ParentNode, pin.ParentPort, pin.CreatedAt, pin.CreatedBy).Scan(&pin.ID); err != nil {
		return model.TopologyPin{}, false, fmt.Errorf("store: write topology pin: %w", err)
	}
	detail := map[string]any{
		"username": pin.CreatedBy, "admin_id": actorID, "pin_id": pin.ID,
		"child_id": pin.ChildNode, "parent_id": pin.ParentNode, "parent_port": pin.ParentPort,
	}
	if previous != nil {
		detail["previous_parent_id"], detail["previous_parent_port"] = previous.ParentNode, previous.ParentPort
		detail["previous_created_by"] = previous.CreatedBy
	}
	if err := auditTopologyPinOn(ctx, tx, "topology_pin.set", pin.CreatedAt, detail); err != nil {
		return model.TopologyPin{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return model.TopologyPin{}, false, fmt.Errorf("store: commit topology pin: %w", err)
	}
	return pin, true, nil
}

// RemoveTopologyPin deletes one pin and audits who removed it, in one
// transaction, provided its created_at is still pinnedAt: a re-pin keeps the
// id but takes a new time, so a removal made from an older reading of the pin
// returns ErrTopologyPinChanged and removes nothing. The current map draws the
// routers' placement again at once: a pin never replaced any stored observation.
func (db *DB) RemoveTopologyPin(ctx context.Context, id, pinnedAt, actorID int64, username string, at int64) (model.TopologyPin, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return model.TopologyPin{}, fmt.Errorf("store: begin topology pin removal: %w", err)
	}
	defer tx.Rollback()
	var pin model.TopologyPin
	err = tx.QueryRowContext(ctx, `DELETE FROM topology_pins WHERE id=? AND created_at=?
RETURNING id,child_node,parent_node,parent_port,created_at,created_by`, id, pinnedAt).
		Scan(&pin.ID, &pin.ChildNode, &pin.ParentNode, &pin.ParentPort, &pin.CreatedAt, &pin.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		var exists int
		switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM topology_pins WHERE id=?`, id).Scan(&exists); {
		case err == nil:
			return model.TopologyPin{}, ErrTopologyPinChanged
		case errors.Is(err, sql.ErrNoRows):
			return model.TopologyPin{}, ErrNotFound
		default:
			return model.TopologyPin{}, fmt.Errorf("store: read topology pin: %w", err)
		}
	}
	if err != nil {
		return model.TopologyPin{}, fmt.Errorf("store: delete topology pin: %w", err)
	}
	if err := auditTopologyPinOn(ctx, tx, "topology_pin.remove", at, map[string]any{
		"username": username, "admin_id": actorID, "pin_id": pin.ID,
		"child_id": pin.ChildNode, "parent_id": pin.ParentNode, "parent_port": pin.ParentPort,
		"pinned_by": pin.CreatedBy, "pinned_at": pin.CreatedAt,
	}); err != nil {
		return model.TopologyPin{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.TopologyPin{}, fmt.Errorf("store: commit topology pin removal: %w", err)
	}
	return pin, nil
}

func auditTopologyPinOn(ctx context.Context, tx *sql.Tx, name string, at int64, detail map[string]any) error {
	event, encoded, err := normalizeEvent(Event{TS: at / 1000, IngestedAt: at,
		Category: "audit", Severity: "info", Event: name, Detail: detail})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(event, encoded)...); err != nil {
		return fmt.Errorf("store: audit %s: %w", name, err)
	}
	return nil
}
