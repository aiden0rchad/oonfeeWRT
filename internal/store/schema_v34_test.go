package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A v33 database keeps its API tokens as ordinary script tokens and gains
// assistant access turned off. A trigger on the assistant-access tables is
// refused at open.
func TestSchema34StartsAssistantAccessOffAndKeepsScriptTokens(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v33.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	script, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "script", RoleViewer, false,
		tokenDigest(1), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE mcp_tokens;
DROP TABLE mcp_settings;
UPDATE schema_version SET version=33 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v33: %v", err)
	}
	tokens, err := db.APITokens(ctx)
	if err != nil || len(tokens) != 1 || tokens[0].ID != script.ID || tokens[0].Assistant {
		t.Fatalf("migrated tokens=%+v err=%v", tokens, err)
	}
	if access, err := db.MCPAccessSetting(ctx); err != nil || access.Enabled || access.ChangedAt != nil {
		t.Fatalf("migrated access=%+v err=%v", access, err)
	}

	// A revoked token's assistant mark kept behind the owner's back.
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER keep_assistant BEFORE DELETE ON mcp_tokens
BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, driver, path, keeper); err == nil || !strings.Contains(err.Error(), "schema v34 attestation") {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("assistant-marking trigger accepted: %v", err)
	}
}
