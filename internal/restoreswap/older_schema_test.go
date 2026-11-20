package restoreswap

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// downgradeToV26 turns a current pair into what the previous release wrote.
func downgradeToV26(t *testing.T, db *store.DB) {
	t.Helper()
	for _, stmt := range []string{
		`DROP TABLE api_tokens`,
		`UPDATE schema_version SET version=26 WHERE version=(SELECT MAX(version) FROM schema_version)`,
	} {
		if _, err := db.SQL().ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
}

// A restore left pending by the previous schema (26) is not swapped in by this
// build: both pairs must be at this build's schema. It fails closed, leaves the
// canonical database and the pending restore untouched, and names the schema,
// so the operator can finish it with the binary that prepared it.
func TestPendingRestoreFromOlderSchemaFailsClosed(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	mustMkdir(t, dataDir, 0o700)
	oldDB, oldKeeper := createPair(t, dataDir, databaseName, keyringName, "old", false)
	downgradeToV26(t, oldDB)
	preparedDir := filepath.Join(dataDir, "prepared")
	mustMkdir(t, preparedDir, 0o700)
	preparedDB, preparedKeeper := createPair(t, preparedDir, "controller.db", "prepared-keyring.json", "new", true)
	downgradeToV26(t, preparedDB)
	closePair(t, preparedDB, preparedKeeper, filepath.Join(preparedDir, "controller.db"))
	if _, err := CreateIntent(context.Background(), dataDir, PreparedPair{
		DatabasePath:       filepath.Join(preparedDir, "controller.db"),
		KeyringPath:        filepath.Join(preparedDir, "prepared-keyring.json"),
		AuthorizingAdminID: 1, AuthorizingUsername: "restore-owner", PreviewID: "preview-fixture", PlanID: "plan-fixture",
	}, oldKeeper, testExport, "daemon-instance-1"); err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}
	closePair(t, oldDB, oldKeeper, filepath.Join(dataDir, databaseName))
	if _, err := MarkCleanShutdown(context.Background(), dataDir, "daemon-instance-1"); err != nil {
		t.Fatalf("MarkCleanShutdown: %v", err)
	}

	canonical := shaFile(t, filepath.Join(dataDir, databaseName))
	_, err := ApplyPending(context.Background(), dataDir, testRuntime, "v0.1.0-test")
	if err == nil || !strings.Contains(err.Error(), "schema v26") {
		t.Fatalf("v26 pending restore error=%v", err)
	}
	if got := shaFile(t, filepath.Join(dataDir, databaseName)); got != canonical {
		t.Fatal("refused restore changed the canonical database")
	}
	if pending, err := HasPending(dataDir); err != nil || !pending {
		t.Fatalf("refused restore lost its pending state: pending=%v err=%v", pending, err)
	}
}
