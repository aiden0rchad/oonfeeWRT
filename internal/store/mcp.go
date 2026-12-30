package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Audit events of assistant access over MCP (D29): the owner turning it on or
// off, and one row per call on /mcp. Call rows have their own retention
// budget (Retention.MaxMCPCallEvents), so a chatty assistant cannot push the
// setting's records, or any other audit record, out of the history.
const (
	MCPEnabledEvent  = "mcp.enabled"
	MCPDisabledEvent = "mcp.disabled"
	MCPCallEvent     = "mcp.call"
)

// MCPAccess is the owner's assistant-access setting. ChangedAt is unix
// seconds; it and ChangedBy are empty while the setting was never changed,
// which reads as off.
type MCPAccess struct {
	Enabled   bool
	ChangedAt *int64
	ChangedBy string
}

// MCPAccessSetting reads the setting. No row means off.
func (db *DB) MCPAccessSetting(ctx context.Context) (MCPAccess, error) {
	return mcpAccessOn(ctx, db.sql)
}

func mcpAccessOn(ctx context.Context, q adminQueryer) (MCPAccess, error) {
	var access MCPAccess
	var enabled int
	var at int64
	err := q.QueryRowContext(ctx, `SELECT enabled,changed_at,changed_by FROM mcp_settings WHERE id=1`).
		Scan(&enabled, &at, &access.ChangedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPAccess{}, nil
	}
	if err != nil {
		return MCPAccess{}, fmt.Errorf("store: read assistant access setting: %w", err)
	}
	access.Enabled = enabled == 1
	access.ChangedAt = &at
	return access, nil
}

// ErrMCPCredentialChanged is SetMCPAccess's refusal to turn access on when
// the password the owner confirmed is no longer the account's, or the
// confirmation ran out before the change could be made.
var ErrMCPCredentialChanged = errors.New("store: the account password changed since it was confirmed")

// SetMCPAccess turns assistant access on or off for the acting owner, with its
// audit row in the same transaction. The actor must be an enabled owner when
// the write commits. Turning access on also needs credential to still be the
// actor's password hash, as CreateAPIToken does (a password reset that
// commits first ends the confirmation the request was admitted on), and
// confirmedUntil to be still ahead once the transaction holds the database.
// Turning it off needs neither, as it only closes access. A request that
// changes nothing writes nothing and reports changed=false, so a second
// owner's identical click never claims an audit entry it did not make.
func (db *DB) SetMCPAccess(ctx context.Context, actor AccountActor, credential string, confirmedUntil time.Time,
	enabled bool) (MCPAccess, bool, error) {
	if err := validateAccountActor(actor); err != nil {
		return MCPAccess{}, false, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return MCPAccess{}, false, fmt.Errorf("store: begin assistant access change: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return MCPAccess{}, false, err
	}
	if enabled {
		if !time.Now().Before(confirmedUntil) {
			return MCPAccess{}, false, ErrMCPCredentialChanged
		}
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT pass_hash FROM admins WHERE id=?`,
			actor.AdminID).Scan(&current); err != nil {
			return MCPAccess{}, false, fmt.Errorf("store: read assistant access actor credential: %w", err)
		}
		if credential == "" || subtle.ConstantTimeCompare([]byte(current), []byte(credential)) != 1 {
			return MCPAccess{}, false, ErrMCPCredentialChanged
		}
	}
	current, err := mcpAccessOn(ctx, tx)
	if err != nil {
		return MCPAccess{}, false, err
	}
	if current.Enabled == enabled {
		return current, false, nil
	}
	now := time.Now().Unix()
	flag := 0
	if enabled {
		flag = 1
	}
	if _, err := execRows(ctx, tx, 1, "save assistant access setting", `INSERT INTO mcp_settings (id,enabled,changed_at,changed_by) VALUES (1,?,?,?)
ON CONFLICT(id) DO UPDATE SET enabled=excluded.enabled,changed_at=excluded.changed_at,changed_by=excluded.changed_by`,
		flag, now, actor.Username); err != nil {
		return MCPAccess{}, false, err
	}
	event := MCPDisabledEvent
	if enabled {
		event = MCPEnabledEvent
	}
	detail := map[string]any{
		"actor_admin_id": actor.AdminID, "actor_username": actor.Username, "enabled": enabled,
	}
	if actor.Address != "" {
		detail["addr"] = actor.Address
	}
	audit, encoded, err := normalizeEvent(Event{Category: "audit", Severity: "warning", Event: event, Detail: detail})
	if err != nil {
		return MCPAccess{}, false, fmt.Errorf("store: build assistant access audit event: %w", err)
	}
	if _, err := execRows(ctx, tx, 1, "append assistant access audit event", appendEventSQL, eventInsertArgs(audit, encoded)...); err != nil {
		return MCPAccess{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MCPAccess{}, false, fmt.Errorf("store: commit assistant access change: %w", err)
	}
	return MCPAccess{Enabled: enabled, ChangedAt: &now, ChangedBy: actor.Username}, true, nil
}

// AppendMCPCallAudit reserves the record of one call on /mcp as soon as its
// token is identified, before the body is read or anything is answered, and
// returns its id so the rest can be added afterwards.
func (db *DB) AppendMCPCallAudit(ctx context.Context, detail map[string]any) (int64, error) {
	audit, encoded, err := normalizeEvent(Event{
		Category: "audit", Severity: "info", Event: MCPCallEvent, Detail: detail,
	})
	if err != nil {
		return 0, fmt.Errorf("store: build assistant call audit: %w", err)
	}
	res, err := db.sql.ExecContext(ctx, appendEventSQL, eventInsertArgs(audit, encoded)...)
	if err != nil {
		return 0, fmt.Errorf("store: append assistant call audit: %w", err)
	}
	// An insert a trigger ignored succeeds with no row, and LastInsertId
	// would then name an earlier one: only exactly one new row counts.
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return 0, fmt.Errorf("store: assistant call audit was not written (rows %d): %v", n, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: read assistant call audit id: %w", err)
	}
	return id, nil
}

// RecordMCPCallOutcome merges what was learned after the call was reserved
// into its audit row: the method, tool and client it named, the HTTP status,
// the outcome, and the encoded response length.
func (db *DB) RecordMCPCallOutcome(ctx context.Context, id int64, detail map[string]any) error {
	encoded, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("store: encode assistant call outcome: %w", err)
	}
	res, err := db.sql.ExecContext(ctx, `UPDATE events SET detail_json=json_patch(detail_json,?)
WHERE id=? AND event=?`, string(encoded), id, MCPCallEvent)
	if err != nil {
		return fmt.Errorf("store: record assistant call outcome: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("store: assistant call %d outcome was not recorded (rows %d): %v", id, n, err)
	}
	return nil
}
