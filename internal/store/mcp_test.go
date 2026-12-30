package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A confirmation that ran out while the change waited for the database does
// not turn assistant access on; turning it off needs none.
func TestSetMCPAccessRefusesAnExpiredConfirmation(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetMCPAccess(ctx, actorOf(owner), "hash-1", time.Now().Add(-time.Second), true); !errors.Is(err, ErrMCPCredentialChanged) {
		t.Fatalf("expired confirmation: %v", err)
	}
	if access, _ := db.MCPAccessSetting(ctx); access.Enabled {
		t.Fatal("access turned on")
	}
	if _, changed, err := db.SetMCPAccess(ctx, actorOf(owner), "hash-1", time.Now().Add(time.Minute), true); err != nil || !changed {
		t.Fatalf("live confirmation: changed=%v %v", changed, err)
	}
	if _, changed, err := db.SetMCPAccess(ctx, actorOf(owner), "", time.Time{}, false); err != nil || !changed {
		t.Fatalf("turning off: changed=%v %v", changed, err)
	}
}

// A revocation whose token delete was ignored does not commit: the token
// keeps its assistant marker, so it cannot become a live script token, and no
// revocation is recorded.
func TestRevokingAnAssistantTokenNeedsItsRowGone(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "assistant", RoleViewer, true, tokenDigest(1), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER keep_token BEFORE DELETE ON api_tokens
BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RevokeAPIToken(ctx, token.ID, actorOf(owner)); err == nil {
		t.Fatal("an ignored delete was taken for a revocation")
	}
	var markers, revoked int
	if err := db.SQL().QueryRowContext(ctx, `SELECT
(SELECT COUNT(*) FROM mcp_tokens WHERE token_id=?),
(SELECT COUNT(*) FROM events WHERE event='auth.api_token_revoked')`, token.ID).Scan(&markers, &revoked); err != nil {
		t.Fatal(err)
	}
	if markers != 1 || revoked != 0 {
		t.Fatalf("assistant marker rows=%d revocation records=%d", markers, revoked)
	}
}
