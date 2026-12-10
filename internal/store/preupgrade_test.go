package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// olderDB returns a data directory holding a database rewound to schema 40
// with one admin in it, plus a keyring file beside it.
func olderDB(t *testing.T) (dir, dbPath, keyringPath string) {
	t.Helper()
	ctx := context.Background()
	dir = t.TempDir()
	dbPath = filepath.Join(dir, "oonfeewrt.db")
	db, err := Open(ctx, driver, dbPath, testProtector(t, dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateFirstAdmin(ctx, "owner", "hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx,
		`UPDATE schema_version SET version=40 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	keyringPath = filepath.Join(dir, "keyring.json")
	if err := os.WriteFile(keyringPath, []byte(`{"keyring":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, dbPath, keyringPath
}

func TestPreUpgradeCopyOfOlderDatabase(t *testing.T) {
	ctx := context.Background()
	dir, dbPath, keyringPath := olderDB(t)

	got, err := PreUpgradeCopy(ctx, driver, dbPath, keyringPath)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.From != 40 || got.To != schemaVersion {
		t.Fatalf("result = %+v, want a copy from 40 to %d", got, schemaVersion)
	}
	if filepath.Dir(got.Dir) != filepath.Join(dir, PreUpgradeDirName) {
		t.Fatalf("copy at %s, want inside %s", got.Dir, PreUpgradeDirName)
	}
	if info, err := os.Stat(got.Dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("folder %v mode %v, want 0700", err, info)
	}
	for _, name := range []string{"oonfeewrt.db", "keyring.json"} {
		info, err := os.Stat(filepath.Join(got.Dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v mode %v, want 0600", name, err, info)
		}
	}
	key, _ := os.ReadFile(filepath.Join(got.Dir, "keyring.json"))
	if string(key) != `{"keyring":"test"}` {
		t.Fatalf("keyring copy = %q", key)
	}
	// The copy is at the old schema and readable, with the admin in it.
	copyPath := filepath.Join(got.Dir, "oonfeewrt.db")
	if v, err := schemaOfFile(ctx, driver, copyPath); err != nil || v != 40 {
		t.Fatalf("copy schema = %d, %v; want 40", v, err)
	}
	ro, err := openReadOnlySQL(ctx, driver, copyPath)
	if err != nil {
		t.Fatal(err)
	}
	var admins int
	err = ro.QueryRowContext(ctx, `SELECT COUNT(*) FROM admins`).Scan(&admins)
	ro.Close()
	if err != nil || admins != 1 {
		t.Fatalf("admins in copy = %d, %v", admins, err)
	}
	// The original was not migrated by the copy, and Open then migrates it.
	if v, _ := schemaOfFile(ctx, driver, dbPath); v != 40 {
		t.Fatalf("original at v%d after copy, want 40", v)
	}
	db, err := Open(ctx, driver, dbPath, testProtector(t, dbPath))
	if err != nil {
		t.Fatalf("migrate after copy: %v", err)
	}
	db.Close()
	if v, _ := schemaOfFile(ctx, driver, dbPath); v != schemaVersion {
		t.Fatalf("original at v%d after Open, want %d", v, schemaVersion)
	}
	// A database already at the current schema makes no further copy.
	again, err := PreUpgradeCopy(ctx, driver, dbPath, keyringPath)
	if err != nil || again != nil {
		t.Fatalf("current database: %+v, %v; want no copy", again, err)
	}
}

func TestPreUpgradeCopySkipsFreshDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oonfeewrt.db")
	got, err := PreUpgradeCopy(ctx, driver, dbPath, filepath.Join(dir, "keyring.json"))
	if err != nil || got != nil {
		t.Fatalf("missing database: %+v, %v; want no copy", got, err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = PreUpgradeCopy(ctx, driver, dbPath, filepath.Join(dir, "keyring.json"))
	if err != nil || got != nil {
		t.Fatalf("empty database: %+v, %v; want no copy", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, PreUpgradeDirName)); !os.IsNotExist(err) {
		t.Fatalf("pre-upgrade folder exists after a fresh start: %v", err)
	}
}

func TestPreUpgradeCopyFailureLeavesDatabaseUnmigrated(t *testing.T) {
	ctx := context.Background()
	dir, dbPath, keyringPath := olderDB(t)
	// A file where the folder must go makes the copy impossible.
	if err := os.WriteFile(filepath.Join(dir, PreUpgradeDirName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := PreUpgradeCopy(ctx, driver, dbPath, keyringPath)
	if err == nil || got != nil {
		t.Fatalf("got %+v, %v; want an error", got, err)
	}
	for _, want := range []string{"nothing was changed", filepath.Join(dir, PreUpgradeDirName), "free space", "v40", fmt.Sprintf("v%d", schemaVersion)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if v, _ := schemaOfFile(ctx, driver, dbPath); v != 40 {
		t.Fatalf("database at v%d after a failed copy, want 40", v)
	}
}

func TestPreUpgradeCopyFailsWithoutKeyring(t *testing.T) {
	ctx := context.Background()
	dir, dbPath, keyringPath := olderDB(t)
	if err := os.Remove(keyringPath); err != nil {
		t.Fatal(err)
	}
	if got, err := PreUpgradeCopy(ctx, driver, dbPath, keyringPath); err == nil || got != nil {
		t.Fatalf("got %+v, %v; want an error", got, err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, PreUpgradeDirName))
	if len(entries) != 0 {
		t.Fatalf("failed copy left %d entries behind", len(entries))
	}
}

func TestPreUpgradeCopyKeepsNewestThree(t *testing.T) {
	ctx := context.Background()
	dir, dbPath, keyringPath := olderDB(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var made []string
	for i := 0; i < 5; i++ {
		got, err := preUpgradeCopy(ctx, driver, dbPath, keyringPath, start.Add(time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, filepath.Base(got.Dir))
	}
	entries, err := os.ReadDir(filepath.Join(dir, PreUpgradeDirName))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != strings.Join(made[2:], ",") {
		t.Fatalf("kept %v, want the newest three %v", names, made[2:])
	}
	// Two copies in the same second do not collide.
	a, err := preUpgradeCopy(ctx, driver, dbPath, keyringPath, start.Add(10*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	b, err := preUpgradeCopy(ctx, driver, dbPath, keyringPath, start.Add(10*time.Hour))
	if err != nil || a.Dir == b.Dir {
		t.Fatalf("same-second copies: %v %v %v", a.Dir, b.Dir, err)
	}
}

func TestPreUpgradeCopyCleansLeftoverTemporary(t *testing.T) {
	ctx := context.Background()
	dir, dbPath, keyringPath := olderDB(t)
	leftover := filepath.Join(dir, PreUpgradeDirName, preUpgradeTempPrefix+"crashed")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "oonfeewrt.db"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PreUpgradeCopy(ctx, driver, dbPath, keyringPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover temporary still present: %v", err)
	}
}
