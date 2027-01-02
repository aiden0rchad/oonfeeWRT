package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

var snmpTestConfig = integrations.SNMPConfig{Name: "Example switch", Host: "switch.example.test", Community: "COMMUNITY-SENTINEL"}

func onlySNMPTarget(t *testing.T, db *DB) SNMPTarget {
	t.Helper()
	targets, err := db.SNMPTargets(context.Background())
	if err != nil || len(targets) != 1 || targets[0].Config == nil {
		t.Fatalf("targets %+v err=%v", targets, err)
	}
	return targets[0]
}

func TestSNMPTargetsAreSealedRevisionBoundAndAudited(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	id, err := db.AddSNMPTarget(ctx, snmpTestConfig, true, "owner")
	if err != nil {
		t.Fatal(err)
	}
	var blob []byte
	if err := db.sql.QueryRow(`SELECT config_enc FROM snmp_targets WHERE id=?`, id).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte("COMMUNITY-SENTINEL")) || bytes.Contains(blob, []byte("example")) {
		t.Fatal("the target is stored readable")
	}
	first := onlySNMPTarget(t, db)
	if first.Config.Community != "COMMUNITY-SENTINEL" || first.Config.Port != 161 || first.Revision != 1 || !first.Enabled {
		t.Fatalf("%+v", first)
	}

	renamed := snmpTestConfig
	renamed.Name = "Renamed"
	if err := db.SaveSNMPTarget(ctx, id, 1, renamed, true, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSNMPTarget(ctx, id, 1, snmpTestConfig, true, "owner"); !errors.Is(err, ErrSNMPTargetChanged) {
		t.Fatalf("stale save: %v", err)
	}
	moved := renamed
	moved.Host = "other.example.test"
	if err := db.SaveSNMPTarget(ctx, id, 2, moved, false, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteSNMPTarget(ctx, id, 2, "owner"); !errors.Is(err, ErrSNMPTargetChanged) {
		t.Fatalf("stale removal: %v", err)
	}
	if err := db.DeleteSNMPTarget(ctx, id, 3, "owner"); err != nil {
		t.Fatal(err)
	}
	if again, err := db.AddSNMPTarget(ctx, snmpTestConfig, true, "owner"); err != nil || again == id {
		t.Fatalf("id %d reused: %d %v", id, again, err)
	}

	rows, err := db.sql.Query(`SELECT event,detail_json FROM events WHERE event LIKE 'integration.snmp.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var event, detail string
		if err := rows.Scan(&event, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "SENTINEL") || strings.Contains(detail, "example.test") {
			t.Errorf("audit detail discloses the target: %s", detail)
		}
		events = append(events, event)
	}
	if want := []string{SNMPTargetAddedEvent, SNMPTargetChangedEvent, SNMPTargetChangedEvent, SNMPTargetRemovedEvent, SNMPTargetAddedEvent}; !equalStrings(events, want) {
		t.Fatalf("audit %v, want %v", events, want)
	}
}

// A ciphertext moved to another target's row must not open there.
func TestSNMPTargetCiphertextIsBoundToItsRow(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	a, err := db.AddSNMPTarget(ctx, snmpTestConfig, true, "owner")
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.AddSNMPTarget(ctx, snmpTestConfig, true, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`UPDATE snmp_targets SET config_enc=(SELECT config_enc FROM snmp_targets WHERE id=?) WHERE id=?`, a, b); err != nil {
		t.Fatal(err)
	}
	targets, err := db.SNMPTargets(ctx)
	if err != nil || targets[0].Config == nil || targets[1].Config != nil {
		t.Fatalf("%+v %v", targets, err)
	}
	if err := db.DeleteSNMPTarget(ctx, b, 1, "owner"); err != nil {
		t.Fatalf("an unreadable target cannot be removed: %v", err)
	}
}

func TestSNMPTargetLimit(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	for range integrations.MaxSNMPTargets {
		if _, err := db.AddSNMPTarget(ctx, snmpTestConfig, false, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AddSNMPTarget(ctx, snmpTestConfig, false, "owner"); !errors.Is(err, ErrSNMPTargetLimit) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestSNMPRestorePauseAndRecoveryValidation(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	id, err := db.AddSNMPTarget(ctx, snmpTestConfig, true, "owner")
	if err != nil {
		t.Fatal(err)
	}
	validate := func() error {
		tx, err := db.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback() //nolint:errcheck
		return validateRecoverySNMP(ctx, tx, db)
	}
	if err := validate(); err != nil {
		t.Fatal(err)
	}
	if err := db.PausePortableRestoreSNMP(ctx); err != nil {
		t.Fatal(err)
	}
	if got := onlySNMPTarget(t, db); got.Enabled || got.Revision != 2 {
		t.Fatalf("after a restore: %+v", got)
	}
	if paused, err := pauseSNMPOffline(ctx, db.sql); err != nil || paused {
		t.Fatalf("nothing was on: %v %v", paused, err)
	}
	if err := db.SaveSNMPTarget(ctx, id, 2, snmpTestConfig, true, "owner"); err != nil {
		t.Fatal(err)
	}
	if paused, err := pauseSNMPOffline(ctx, db.sql); err != nil || !paused {
		t.Fatalf("one was on: %v %v", paused, err)
	}
	if got := onlySNMPTarget(t, db); got.Enabled || got.Revision != 4 {
		t.Fatalf("after the offline pause: %+v", got)
	}
	if _, err := db.sql.Exec(`UPDATE snmp_targets SET config_enc=x'00' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if validate() == nil {
		t.Fatal("a target that cannot be opened passed recovery validation")
	}
}

func TestSNMPMigrationAddsItsTableToAnOlderDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "before.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TABLE snmp_targets`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `UPDATE schema_version SET version=? WHERE version=(SELECT MAX(version) FROM schema_version)`, snmpSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = Open(ctx, driver, path, keeper); err != nil {
		t.Fatalf("migrate from v%d: %v", snmpSchemaVersion-1, err)
	}
	if _, err := db.AddSNMPTarget(ctx, snmpTestConfig, true, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER sneaky AFTER INSERT ON snmp_targets BEGIN SELECT 1; END`); err != nil {
		t.Fatal(err)
	}
	if err := verifySchemaSNMP(ctx, db.sql); err == nil {
		t.Fatal("an unexpected trigger passed attestation")
	}
	db.Close()
}
