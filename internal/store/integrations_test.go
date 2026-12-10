package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

func TestAdGuardConfigIsEncryptedAndRecoveryAuthenticatesIt(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	config := integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "integration-reader", Password: "PASSWORD-SENTINEL"}
	if err := db.SaveAdGuardConfig(ctx, config, "owner", 0); err != nil {
		t.Fatal(err)
	}
	var blob []byte
	if err := db.sql.QueryRowContext(ctx, `SELECT config_enc FROM controller_adguard_config WHERE id=1`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte(config.Password)) || bytes.Contains(blob, []byte(config.URL)) || bytes.Contains(blob, []byte(config.Username)) {
		t.Fatal("plaintext configuration persisted")
	}
	got, err := db.LoadAdGuardConfig(ctx)
	if err != nil || got == nil || got.SourceID == "" {
		t.Fatalf("roundtrip failed: %+v %v", got, err)
	}
	withoutSource := *got
	withoutSource.SourceID = ""
	if withoutSource != config {
		t.Fatalf("roundtrip changed the connection: %+v", got)
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.validateRecoveryIntegrations(ctx, tx); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	blob[len(blob)-1] ^= 0xff
	if _, err := db.sql.ExecContext(ctx, `UPDATE controller_adguard_config SET config_enc=? WHERE id=1`, blob); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LoadAdGuardConfig(ctx); err == nil {
		t.Fatal("corrupt ciphertext accepted")
	}
	tx, err = db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.validateRecoveryIntegrations(ctx, tx); err == nil {
		t.Fatal("recovery accepted corrupt integration")
	}
	tx.Rollback()
	if err := db.DeleteAdGuardConfig(ctx, "owner", 1); err != nil {
		t.Fatal(err)
	}
	if config, err := db.LoadAdGuardConfig(ctx); err != nil || config != nil {
		t.Fatal("configuration not removed")
	}
}

func TestAdGuardChangeAndAuditAreAtomic(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	config := integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader", Password: "PASSWORD-SENTINEL"}
	if _, err := db.sql.ExecContext(ctx, `CREATE TRIGGER reject_integration_audit BEFORE INSERT ON events WHEN NEW.event='integration.adguard.configured' BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAdGuardConfig(ctx, config, "owner", 0); err == nil {
		t.Fatal("save ignored audit failure")
	}
	if got, err := db.LoadAdGuardConfig(ctx); err != nil || got != nil {
		t.Fatal("config committed without audit")
	}
}

// Recovery refuses AdGuard Home history, or a schedule left on, that does not
// belong to the saved connection: hours with no source, or a source that is
// not the connection's SourceID, could be mixed with another server's.
func TestAdGuardRecoveryRefusesHistoryOfAnotherConnection(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if err := db.SaveAdGuardConfig(ctx, integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader"}, "owner", 0); err != nil {
		t.Fatal(err)
	}
	validate := func() error {
		t.Helper()
		tx, err := db.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return db.validateRecoveryIntegrations(ctx, tx)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := db.sql.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO adguard_history (hour,queries,blocked,observed_at) VALUES (3600,5,1,7200)`)
	if err := validate(); err != nil {
		t.Fatalf("hours of the saved connection: %v", err)
	}
	exec(`UPDATE adguard_history_setting SET source_id='00000000000000000000000000000000'`)
	if err := validate(); err == nil {
		t.Fatal("recovery accepted another connection's hours")
	}
	exec(`UPDATE adguard_history_setting SET source_id=NULL`)
	if err := validate(); err == nil {
		t.Fatal("recovery accepted hours that belong to no connection")
	}
	exec(`DELETE FROM adguard_history`)
	exec(`UPDATE adguard_history_setting SET enabled=1`)
	if err := validate(); err == nil {
		t.Fatal("recovery accepted a schedule left on for no connection")
	}
	// Pausing at restore validates first, so it cannot hide that schedule.
	if err := db.PausePortableRestoreAdGuardHistory(ctx); err == nil {
		t.Fatal("restore paused, and so hid, a schedule left on for no connection")
	}
}

// Recovered hours must be what a poll writes: integers, and an hour that had
// ended when it was read and by now.
func TestAdGuardRecoveryRefusesHoursNoPollWrites(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if err := db.SaveAdGuardConfig(ctx, integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader"}, "owner", 0); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	hour := now - now%3600 - 3600
	for name, row := range map[string]string{
		"text observed_at":      fmt.Sprintf(`(%d,5,1,'yesterday')`, hour),
		"read before it ended":  fmt.Sprintf(`(%d,5,1,%d)`, hour, hour+600),
		"an hour still to come": fmt.Sprintf(`(%d,5,1,%d)`, hour+7200, hour+3*3600+60),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := db.sql.ExecContext(ctx, `DELETE FROM adguard_history`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.sql.ExecContext(ctx, `INSERT INTO adguard_history (hour,queries,blocked,observed_at) VALUES `+row); err != nil {
				t.Fatal(err)
			}
			tx, err := db.sql.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := db.validateRecoveryIntegrations(ctx, tx); !errors.Is(err, errAdGuardHistoryRows) {
				t.Fatalf("recovery accepted %s: %v", name, err)
			}
		})
	}
}
