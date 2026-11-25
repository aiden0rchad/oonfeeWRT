package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func copyControllerFiles(t *testing.T, from, to string) {
	t.Helper()
	for _, name := range []string{DBFileName + "-wal", DBFileName + "-shm"} {
		if err := os.Remove(filepath.Join(to, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	for _, name := range []string{DBFileName, secrets.FileName} {
		blob, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, name), blob, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A filesystem copy taken before a token was revoked brings the token back;
// the offline command removes it, and refuses while the controller runs.
func TestRevokeAllAPITokensClearsARestoredFilesystemCopy(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "offline token recovery")
	digest := bytes.Repeat([]byte{7}, 32)

	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := d.Store.CreateFirstAdmin(ctx, "owner", "owner-hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := store.AccountActor{AdminID: owner.ID, Username: owner.Username}
	token, err := d.Store.CreateAPIToken(ctx, actor, "owner-hash", "script", store.RoleAdmin, false,
		digest, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	copyControllerFiles(t, cfg.DataDir, backup)

	d, err = Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.RevokeAPIToken(ctx, token.ID, actor); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	copyControllerFiles(t, backup, cfg.DataDir)
	d, err = Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.AuthenticateAPIToken(ctx, digest, time.Now()); err != nil {
		t.Fatalf("the copy should carry the revoked token: %v", err)
	}
	if _, err := RevokeAllAPITokens(ctx, cfg); err == nil {
		t.Fatal("purge ran while the controller held the data directory")
	}
	// The copy was publishing to the owner's broker and polling AdGuard Home.
	if _, err := d.Store.SQL().ExecContext(ctx, `INSERT INTO controller_mqtt_config (id,config_enc,enabled,changed_at,changed_by)
VALUES (1,x'00',1,1,'owner')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx, `INSERT INTO adguard_history_setting (id,enabled,interval_s,revision,changed_at,changed_by)
VALUES (1,1,3600,4,1,'owner')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	if done, err := RevokeAllAPITokens(ctx, cfg); err != nil || done.TokensRemoved != 1 || !done.MQTTPaused || !done.AdGuardHistoryPaused {
		t.Fatalf("first run %+v err=%v", done, err)
	}
	if done, err := RevokeAllAPITokens(ctx, cfg); err != nil || done.MQTTPaused || done.AdGuardHistoryPaused {
		t.Fatalf("second run %+v err=%v", done, err)
	}
	d, err = Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Store.AuthenticateAPIToken(ctx, digest, time.Now()); !errors.Is(err, store.ErrAPITokenInvalid) {
		t.Fatalf("token survived the offline purge: %v", err)
	}
	var reason string
	if err := d.Store.SQL().QueryRowContext(ctx, `SELECT json_extract(detail_json,'$.reason') FROM events
WHERE event='auth.api_token_revoked' ORDER BY id DESC LIMIT 1`).Scan(&reason); err != nil || reason != "offline_recovery" {
		t.Fatalf("purge audit reason=%q err=%v", reason, err)
	}
	var enabled int
	if err := d.Store.SQL().QueryRowContext(ctx, `SELECT enabled FROM controller_mqtt_config WHERE id=1`).Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("MQTT publishing after the offline purge: enabled=%d err=%v", enabled, err)
	}
	if err := d.Store.SQL().QueryRowContext(ctx, `SELECT json_extract(detail_json,'$.reason') FROM events
WHERE event=? ORDER BY id DESC LIMIT 1`, store.MQTTDisabledEvent).Scan(&reason); err != nil || reason != "offline_recovery" {
		t.Fatalf("MQTT pause audit reason=%q err=%v", reason, err)
	}
	setting, err := d.Store.AdGuardHistorySetting(ctx)
	if err != nil || setting.Enabled || setting.Revision <= 4 {
		t.Fatalf("AdGuard history after the offline purge: %+v err=%v", setting, err)
	}
	if err := d.Store.SQL().QueryRowContext(ctx, `SELECT json_extract(detail_json,'$.reason') FROM events
WHERE event=? ORDER BY id DESC LIMIT 1`, store.AdGuardHistoryDisabledEvent).Scan(&reason); err != nil || reason != "offline_recovery" {
		t.Fatalf("AdGuard history pause audit reason=%q err=%v", reason, err)
	}
}
