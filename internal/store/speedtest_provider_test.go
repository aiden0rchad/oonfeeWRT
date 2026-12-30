package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

func speedTestProviderAudits(t *testing.T, db *DB) []string {
	t.Helper()
	rows, err := db.sql.Query(`SELECT detail_json FROM events WHERE event=? ORDER BY id`, SpeedTestProviderEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	return out
}

// No row is Cloudflare. Each change leaves one audit row naming the provider
// and server before and after, with the owner's account and not their
// address; a request that changes nothing leaves none; a form opened before
// another change, or a caller who is not an enabled owner, saves nothing.
func TestSpeedTestProviderDefaultsToCloudflareAndEveryChangeIsAudited(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	setting, err := db.SpeedTestProvider(ctx)
	if err != nil || setting.Provider != speedtest.ProviderCloudflare || setting.ServerURL != "" ||
		setting.Revision != 0 || setting.ChangedAt != nil {
		t.Fatalf("default=%+v err=%v", setting, err)
	}
	libre := speedtest.ProviderSetting{Provider: speedtest.ProviderLibreSpeed, ServerURL: "https://speed.example/"}
	saved, changed, err := db.SetSpeedTestProvider(ctx, AccountActor{AdminID: owner.ID, Address: "192.0.2.9"}, 0, libre)
	if err != nil || !changed || saved.ProviderSetting != libre || saved.Revision != 1 || saved.ChangedBy != "owner" {
		t.Fatalf("save=%+v changed=%v err=%v", saved, changed, err)
	}
	if _, changed, err := db.SetSpeedTestProvider(ctx, actorOf(owner), 1, libre); err != nil || changed {
		t.Fatalf("no-op changed=%v err=%v", changed, err)
	}
	if _, _, err := db.SetSpeedTestProvider(ctx, actorOf(owner), 0,
		speedtest.ProviderSetting{Provider: speedtest.ProviderCloudflare}); !errors.Is(err, ErrSpeedTestProviderChanged) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, _, err := db.SetSpeedTestProvider(ctx, actorOf(owner), 1,
		speedtest.ProviderSetting{Provider: speedtest.ProviderLibreSpeed, ServerURL: "https://Speed.example"}); err == nil {
		t.Fatal("saved a server address that is not in its normal form")
	}
	admin, err := db.CreateAdmin(ctx, "admin", "hash-2", RoleAdmin, actorOf(owner))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetSpeedTestProvider(ctx, actorOf(admin), 1,
		speedtest.ProviderSetting{Provider: speedtest.ProviderCloudflare}); !errors.Is(err, ErrAccountActorForbidden) {
		t.Fatalf("admin changed the provider: %v", err)
	}
	if _, changed, err := db.SetSpeedTestProvider(ctx, actorOf(owner), 1,
		speedtest.ProviderSetting{Provider: speedtest.ProviderCloudflare}); err != nil || !changed {
		t.Fatalf("back to Cloudflare changed=%v err=%v", changed, err)
	}
	audits := speedTestProviderAudits(t, db)
	if len(audits) != 2 ||
		!strings.Contains(audits[0], `"from_provider":"cloudflare"`) || !strings.Contains(audits[0], `"from_server_url":""`) ||
		!strings.Contains(audits[0], `"provider":"librespeed"`) || !strings.Contains(audits[0], `"server_url":"https://speed.example/"`) ||
		!strings.Contains(audits[1], `"from_provider":"librespeed"`) || !strings.Contains(audits[1], `"provider":"cloudflare"`) ||
		!strings.Contains(audits[0], `"actor_username":"owner"`) || strings.Contains(strings.Join(audits, ""), "192.0.2.9") {
		t.Fatalf("audits=%q", audits)
	}
}

// A saved row the provider rules refuse (only reachable by editing the
// database) is an error on read, so no test starts against an address that
// was never validated, and an owner can still replace it. The repair's audit
// event does not copy the refused address, which may hold a password.
func TestSpeedTestProviderRefusesAnInvalidSavedRowAndCanReplaceIt(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, `INSERT INTO speed_test_provider (id,provider,server_url,revision,changed_at,changed_by)
VALUES (1,'librespeed','https://user:sentinel-secret@speed.example/',4,1,'owner')`); err != nil {
		t.Fatal(err)
	}
	if setting, err := db.SpeedTestProvider(ctx); err == nil || setting.Revision != 4 {
		t.Fatalf("invalid row read as %+v err=%v", setting, err)
	}
	saved, changed, err := db.SetSpeedTestProvider(ctx, actorOf(owner), 4, speedtest.ProviderSetting{Provider: speedtest.ProviderCloudflare})
	if err != nil || !changed || saved.Provider != speedtest.ProviderCloudflare || saved.Revision != 5 {
		t.Fatalf("repair=%+v changed=%v err=%v", saved, changed, err)
	}
	var detail string
	if err := db.sql.QueryRowContext(ctx, `SELECT detail_json FROM events WHERE event=?`, SpeedTestProviderEvent).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(detail, "sentinel-secret") || !strings.Contains(detail, `"previous_setting_invalid":true`) {
		t.Fatalf("repair audit=%s", detail)
	}
	// The table's own checks refuse a provider without its server, or a
	// server for Cloudflare.
	for _, bad := range []string{
		`UPDATE speed_test_provider SET provider='librespeed',server_url=''`,
		`UPDATE speed_test_provider SET server_url='https://speed.example/'`,
		`UPDATE speed_test_provider SET provider='ookla'`,
	} {
		if _, err := db.sql.ExecContext(ctx, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

// A v37 database gains the table with no row, so it keeps testing against
// Cloudflare; a trigger on it is refused at open.
func TestSchema38StartsOnCloudflare(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v37.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE speed_test_provider;
UPDATE schema_version SET version=37 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v37: %v", err)
	}
	if setting, err := db.SpeedTestProvider(ctx); err != nil || setting.Provider != speedtest.ProviderCloudflare || setting.Revision != 0 {
		t.Fatalf("migrated provider=%+v err=%v", setting, err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER sneak AFTER INSERT ON speed_test_provider
BEGIN UPDATE speed_test_provider SET server_url='https://elsewhere.example/'; END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, driver, path, keeper); err == nil || !strings.Contains(err.Error(), "schema v38 attestation") {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("provider trigger accepted: %v", err)
	}
}
