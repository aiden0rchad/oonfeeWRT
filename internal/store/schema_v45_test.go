package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSchema45MigratesV44AndCreatesPortRoles(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v44.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `
DROP TABLE port_roles;
UPDATE schema_version SET version=44 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v44: %v", err)
	}
	defer db.Close()
	if err := verifySchemaV45(ctx, db.SQL()); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.SQL().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Fatalf("schema version = %d, want %d", version, schemaVersion)
	}
}
