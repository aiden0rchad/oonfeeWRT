package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tokenDigest(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// v26 databases gain the token table; the attestation refuses a table that
// would accept an owner ceiling.
func TestSchema27AddsAPITokensAndRejectsOwnerCeiling(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v26.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TABLE api_tokens;
UPDATE schema_version SET version=26 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v26: %v", err)
	}
	if err := verifySchemaV27(ctx, db.SQL()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TABLE api_tokens;
CREATE TABLE api_tokens (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 admin_id INTEGER NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
 name TEXT NOT NULL CHECK (length(name)>=1 AND length(name)<=64),
 secret_hash BLOB NOT NULL CHECK (length(secret_hash)=32),
 role TEXT NOT NULL DEFAULT 'viewer' CHECK (role IN ('viewer','operator','admin','owner')),
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL CHECK (expires_at>created_at),
 last_used_at INTEGER
);
CREATE UNIQUE INDEX api_tokens_secret_hash ON api_tokens(secret_hash);
CREATE INDEX api_tokens_admin ON api_tokens(admin_id)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, driver, path, keeper); err == nil {
		reopened.Close()
		t.Fatal("owner-capable token table passed attestation")
	} else if !strings.Contains(err.Error(), "schema v27 attestation") {
		t.Fatalf("wrong failure: %v", err)
	}
}

// Every account change that ends the account's sessions also revokes its
// tokens, in the same transaction and with one audit row per token. A login
// rehash is not such a change.
func TestAccountChangesRevokeAPITokens(t *testing.T) {
	for name, change := range map[string]func(context.Context, *DB, *Admin, *Admin) error{
		"role": func(ctx context.Context, db *DB, actor, target *Admin) error {
			_, err := db.SetAdminRole(ctx, target.ID, RoleAdmin, actorOf(actor))
			return err
		},
		"disable": func(ctx context.Context, db *DB, actor, target *Admin) error {
			_, err := db.SetAdminEnabled(ctx, target.ID, false, actorOf(actor))
			return err
		},
		"delete": func(ctx context.Context, db *DB, actor, target *Admin) error {
			return db.DeleteAdmin(ctx, target.ID, actorOf(actor))
		},
		"reset password": func(ctx context.Context, db *DB, actor, target *Admin) error {
			return db.ResetAdminPassword(ctx, target.ID, "changed-hash", actorOf(actor))
		},
		"own password": func(ctx context.Context, db *DB, _, target *Admin) error {
			return db.SetAdminPassword(ctx, target.ID, "changed-hash")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db := open(t)
			first, err := db.CreateFirstAdmin(ctx, "first", "hash-1")
			if err != nil {
				t.Fatal(err)
			}
			second, err := db.CreateAdmin(ctx, "second", "hash-2", RoleOwner, actorOf(first))
			if err != nil {
				t.Fatal(err)
			}
			expires := time.Now().Add(time.Hour)
			if _, err := db.CreateAPIToken(ctx, actorOf(second), "hash-2", "t", RoleOperator, false, tokenDigest(1), expires); err != nil {
				t.Fatal(err)
			}
			if err := db.RehashAdminPassword(ctx, second.ID, "hash-2", "rehashed"); err != nil {
				t.Fatal(err)
			}
			// A login that verified the old hash must not overwrite a newer one.
			if err := db.RehashAdminPassword(ctx, second.ID, "hash-2", "stale-rehash"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("stale rehash err=%v", err)
			}
			if got, err := db.AdminByID(ctx, second.ID); err != nil || got.PassHash != "rehashed" {
				t.Fatalf("stale rehash replaced the hash: %+v %v", got, err)
			}
			if _, err := db.AuthenticateAPIToken(ctx, tokenDigest(1), time.Now()); err != nil {
				t.Fatalf("rehash revoked the token: %v", err)
			}
			if err := change(ctx, db, first, second); err != nil {
				t.Fatal(err)
			}
			if _, err := db.AuthenticateAPIToken(ctx, tokenDigest(1), time.Now()); err != ErrAPITokenInvalid {
				t.Fatalf("token survived %s: %v", name, err)
			}
			var rows int
			if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens`).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("token rows=%d err=%v", rows, err)
			}
			var audits int
			if err := db.SQL().QueryRowContext(ctx,
				`SELECT COUNT(*) FROM events WHERE event='auth.api_token_revoked'`).Scan(&audits); err != nil || audits != 1 {
				t.Fatalf("revocation audits=%d err=%v", audits, err)
			}
		})
	}
}

func TestAPITokenCreationIsOwnerOnlyAndBounded(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := db.CreateAdmin(ctx, "admin", "hash-2", RoleAdmin, actorOf(owner))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if _, err := db.CreateAPIToken(ctx, actorOf(admin), "hash-2", "t", RoleViewer, false, tokenDigest(1), expires); err != ErrAccountActorForbidden {
		t.Fatalf("admin created a token: %v", err)
	}
	if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleOwner, false, tokenDigest(1), expires); err != ErrInvalidAPIToken {
		t.Fatalf("owner ceiling accepted: %v", err)
	}
	if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleViewer, false, tokenDigest(1),
		time.Now().Add(MaxAPITokenLifetime+time.Hour)); err != ErrInvalidAPIToken {
		t.Fatalf("over-long lifetime accepted: %v", err)
	}
	for i := range MaxAPITokensPerAccount {
		if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleViewer, false, tokenDigest(byte(i+1)), expires); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleViewer, false, tokenDigest(200), expires); err != ErrAPITokenLimit {
		t.Fatalf("token beyond the limit: %v", err)
	}

	// The controller-wide bound is the recovery bound: a database the API can
	// produce must always pass backup and restore validation.
	if _, err := db.SQL().ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO api_tokens (admin_id,name,secret_hash,role,created_at,expires_at)
SELECT ?, 'bulk', randomblob(32), 'viewer', 1, 2 FROM n`, MaxAPITokens-MaxAPITokensPerAccount+1, admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RevokeAPIToken(ctx, 1, actorOf(owner)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleViewer, false, tokenDigest(201), expires); err != ErrAPITokenControllerLimit {
		t.Fatalf("token beyond the controller limit: %v", err)
	}
}

// A confirmation taken before a password change does not survive it, even
// while the session that took it is still alive: the store compares the hash
// the confirmation was checked against inside the creating transaction.
func TestAPITokenCreationRefusesConfirmationOlderThanPasswordChange(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	first, err := db.CreateFirstAdmin(ctx, "first", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.CreateAdmin(ctx, "second", "hash-2", RoleOwner, actorOf(first))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ResetAdminPassword(ctx, second.ID, "hash-reset", actorOf(first)); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	for _, credential := range []string{"hash-2", ""} {
		if _, err := db.CreateAPIToken(ctx, actorOf(second), credential, "t", RoleViewer, false, tokenDigest(1), expires); err != ErrAPITokenCredentialChanged {
			t.Fatalf("credential %q: %v", credential, err)
		}
	}
	if _, err := db.CreateAPIToken(ctx, actorOf(second), "hash-reset", "t", RoleViewer, false, tokenDigest(1), expires); err != nil {
		t.Fatalf("current credential refused: %v", err)
	}
}

// A restored database must come out with no tokens, including one whose
// author added a trigger to swallow the purge or to write a token back later
// from another table; a trigger on api_tokens also fails the schema
// attestation of a live database.
func TestRestorePurgeRemovesTokensAndRefusesTriggers(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	for i := range 3 {
		if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleAdmin, false, tokenDigest(byte(i+1)), expires); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.RevokePortableRestoreAPITokens(ctx); err != nil || n != 3 {
		t.Fatalf("purged=%d err=%v", n, err)
	}
	var rows int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows after purge=%d err=%v", rows, err)
	}

	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER revive_token AFTER INSERT ON events
BEGIN INSERT INTO api_tokens(admin_id,name,role,secret_hash,created_at,expires_at)
SELECT id,'revived','admin',zeroblob(32),0,4102444800 FROM admins LIMIT 1; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RevokePortableRestoreAPITokens(ctx); err == nil {
		t.Fatal("purge accepted a database with a trigger on events")
	}
	if err := inspectRecoveryFixture(db); err == nil || !strings.Contains(err.Error(), "trigger") {
		t.Fatalf("recovery validation accepted a trigger on events: %v", err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TRIGGER revive_token`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.CreateAPIToken(ctx, actorOf(owner), "hash-1", "t", RoleAdmin, false, tokenDigest(9), expires); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER keep_tokens BEFORE DELETE ON api_tokens
BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RevokePortableRestoreAPITokens(ctx); err == nil {
		t.Fatal("purge accepted a database with a trigger on api_tokens")
	}
	if err := verifySchemaV27(ctx, db.SQL()); err == nil || !strings.Contains(err.Error(), "trigger") {
		t.Fatalf("attestation accepted a trigger on api_tokens: %v", err)
	}
}
