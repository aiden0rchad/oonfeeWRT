package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/processlock"
	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func TestShutdownKeepsStoreAndControllerLogOpenUntilDiagnosticsStop(t *testing.T) {
	d, err := Open(context.Background(), testConfig(t, "diagnostic-shutdown"), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	d.api.ControllerLogTail = func(int) ([]byte, []string, error) {
		once.Do(func() { close(entered) })
		<-released
		return nil, nil, nil
	}

	request := func(method, path string, body []byte, cookies []*http.Cookie, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Host = "127.0.0.1:8080"
		req.RemoteAddr = "127.0.0.1:1234"
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		if csrf != "" {
			req.Header.Set("X-Oonfee-CSRF", csrf)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		d.http.Handler.ServeHTTP(w, req)
		return w
	}
	setup := request(http.MethodPost, "/api/v1/setup",
		[]byte(`{"username":"owner","password":"a-sufficiently-long-password"}`), nil, "")
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup=%d %s", setup.Code, setup.Body.String())
	}
	var setupBody struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal(setup.Body.Bytes(), &setupBody); err != nil {
		t.Fatal(err)
	}
	start := request(http.MethodPost, "/api/v1/diagnostics", nil,
		setup.Result().Cookies(), setupBody.CSRF)
	if start.Code != http.StatusAccepted {
		t.Fatalf("start=%d %s", start.Code, start.Body.String())
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(released)
		d.Close()
		t.Fatal("diagnostic collection did not reach controller log")
	}

	done := make(chan error, 1)
	go func() { done <- d.shutdown() }()
	time.Sleep(50 * time.Millisecond)
	if _, err := d.controllerLog.Write([]byte("{\"msg\":\"still-open\"}\n")); err != nil {
		close(released)
		<-done
		t.Fatalf("controller log closed under diagnostic job: %v", err)
	}
	if err := d.Store.LogEvent(context.Background(), store.Event{Category: "system", Severity: "info", Event: "still.open"}); err != nil {
		close(released)
		<-done
		t.Fatalf("store closed under diagnostic job: %v", err)
	}
	close(released)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish after diagnostics stopped")
	}
	if _, err := d.controllerLog.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("controller log remains open after shutdown: %v", err)
	}
}

func TestShutdownKeepsStoreOpenUntilOperationLeasesDrain(t *testing.T) {
	cfg := testConfig(t, "operation-shutdown")
	cfg.ApplyDrain = 20 * time.Millisecond
	d, err := Open(context.Background(), cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	release, ok := d.api.BeginNeighbourReconcileOperation()
	if !ok {
		t.Fatal("neighbour reconcile operation was not admitted")
	}
	released, closed := false, false
	t.Cleanup(func() {
		if !released {
			release()
		}
		if !closed {
			_ = d.Close()
		}
	})

	err = d.shutdown()
	if err == nil || !strings.Contains(err.Error(), "controller operations") ||
		!strings.Contains(err.Error(), "neighbour_reconcile") {
		t.Fatalf("shutdown error = %v", err)
	}
	if err := d.Store.LogEvent(context.Background(), store.Event{
		Category: "system", Severity: "info", Event: "operation.still_open",
	}); err != nil {
		t.Fatalf("store closed under operation lease: %v", err)
	}
	release()
	released = true
	if err := d.Close(); err != nil {
		t.Fatalf("close after operation drain: %v", err)
	}
	closed = true
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// testConfig builds a daemon config with a passphrase file, which is the only
// unattended path — the interactive one needs a terminal.
func testConfig(t *testing.T, passphrase string) Config {
	t.Helper()
	dir := t.TempDir()
	pf := filepath.Join(dir, "passphrase")
	if err := os.WriteFile(pf, []byte(passphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.Listen = "127.0.0.1:0"
	cfg.PassphraseFile = pf
	cfg.ShutdownGrace = 2 * time.Second
	cfg.ApplyDrain = 2 * time.Second
	return cfg
}

func TestOpenPrunesExpiredEventsBeforeServing(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "startup event prune")
	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := d.Store.LogEvent(ctx, store.Event{TS: old.Unix(), IngestedAt: old.UnixMilli(),
		Category: "system", Severity: "warning", Event: "expired",
		Source: "openwrt-logd"}); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var count int
	if err := d.Store.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("startup retained %d expired events", count)
	}
}

func TestOpenCompactsRetainedIPv6RAWarningsBeforeServing(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "startup IPv6 RA compaction")
	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	device := &store.Device{MAC: "02:00:00:00:00:72", Host: "192.0.2.72", Name: "legacy"}
	if err := d.Store.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	boot := "boot:81:0"
	now := time.Now()
	events := make([]store.Event, 0, 9)
	for id := 1; id <= 9; id++ {
		sourceTime := now.Add(time.Duration(id) * time.Millisecond).UnixMilli()
		events = append(events, store.Event{
			TS: sourceTime / 1000, IngestedAt: sourceTime, DeviceID: &device.ID,
			Category: "system", Severity: "warning", Event: "openwrt.log",
			Source: openWRTLogSource, SourceBoot: boot, SourceID: fmt.Sprint(id),
			Detail: map[string]any{
				"message":  "odhcpd[81]: No default route present, setting ra_lifetime to 0!",
				"facility": uint32(3), "priority": uint32(28), "source_time_ms": sourceTime,
			},
		})
	}
	cursor := store.IngestCursor{DeviceID: device.ID, Source: openWRTLogSource,
		BootID: boot, Cursor: "9:" + fmt.Sprint(now.Add(9*time.Millisecond).UnixMilli()),
		UpdatedAt: now.Add(10 * time.Millisecond).UnixMilli()}
	if inserted, err := d.Store.AppendEventsAndCursor(ctx, events, cursor); err != nil || inserted != 9 {
		t.Fatalf("seed inserted=%d err=%v", inserted, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var raw, conditions, occurrences int64
	if err := d.Store.SQL().QueryRowContext(ctx, `SELECT
  SUM(CASE WHEN event='openwrt.log' THEN 1 ELSE 0 END),
  SUM(CASE WHEN event=? THEN 1 ELSE 0 END),
  COALESCE(MAX(CASE WHEN event=? THEN json_extract(detail_json,'$.occurrences') END),0)
FROM events`, store.EventOpenWRTIPv6RANoDefaultRoute,
		store.EventOpenWRTIPv6RANoDefaultRoute).Scan(&raw, &conditions, &occurrences); err != nil {
		t.Fatal(err)
	}
	if raw != 0 || conditions != 1 || occurrences != 9 {
		t.Fatalf("startup compaction raw=%d conditions=%d occurrences=%d", raw, conditions, occurrences)
	}
}

func TestOpenFailsWhenIPv6RACompactionCannotCommit(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "startup IPv6 RA compaction failure")
	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	device := &store.Device{MAC: "02:00:00:00:00:73", Host: "192.0.2.73", Name: "legacy"}
	if err := d.Store.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	cursor := store.IngestCursor{DeviceID: device.ID, Source: openWRTLogSource,
		BootID: "boot:81:0", Cursor: "1:" + fmt.Sprint(now), UpdatedAt: now}
	event := store.Event{TS: now / 1000, IngestedAt: now, DeviceID: &device.ID,
		Category: "system", Severity: "warning", Event: "openwrt.log",
		Source: openWRTLogSource, SourceBoot: cursor.BootID, SourceID: "1",
		Detail: map[string]any{
			"message":  "odhcpd[81]: No default route present, setting ra_lifetime to 0!",
			"facility": uint32(3), "priority": uint32(28), "source_time_ms": now,
		}}
	if inserted, err := d.Store.AppendEventsAndCursor(ctx, []store.Event{event}, cursor); err != nil || inserted != 1 {
		t.Fatalf("seed inserted=%d err=%v", inserted, err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx, `CREATE TRIGGER reject_ipv6_ra_compaction
BEFORE DELETE ON events WHEN OLD.event='openwrt.log'
BEGIN SELECT RAISE(ABORT,'blocked compaction'); END`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(ctx, cfg, quietLogger()); err == nil ||
		!strings.Contains(err.Error(), "daemon: compact repeated IPv6 RA events at startup:") ||
		!strings.Contains(err.Error(), "blocked compaction") {
		t.Fatalf("startup compaction error=%v", err)
	}
}

func TestOpenFailsWhenStartupEventPruneFails(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "startup event prune failure")
	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := d.Store.LogEvent(ctx, store.Event{TS: old.Unix(), IngestedAt: old.UnixMilli(),
		Category: "system", Severity: "warning", Event: "expired",
		Source: "openwrt-logd"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx, `CREATE TRIGGER reject_startup_event_prune
BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, cfg, quietLogger()); err == nil ||
		!strings.Contains(err.Error(), "daemon: prune retained events at startup: store: prune OpenWrt logd events:") ||
		!strings.Contains(err.Error(), "blocked") {
		t.Fatalf("startup prune error=%v", err)
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		EnvDataDir:        "/srv/oonfee",
		EnvListen:         "127.0.0.1:9999",
		EnvPassphraseFile: "/run/secrets/pass",
	}
	cfg := DefaultConfig()
	if err := cfg.load(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.DataDir != "/srv/oonfee" || cfg.Listen != "127.0.0.1:9999" ||
		cfg.PassphraseFile != "/run/secrets/pass" {
		t.Fatalf("environment not applied: %+v", cfg)
	}
	if got, want := cfg.DBPath(), filepath.Join("/srv/oonfee", DBFileName); got != want {
		t.Fatalf("DBPath = %q, want %q", got, want)
	}
}

func TestConfigDefaultsWhenEnvIsEmpty(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.load(func(string) (string, bool) { return "", false }); err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.DataDir != DefaultDataDir || cfg.Listen != DefaultListen {
		t.Fatalf("defaults not preserved: %+v", cfg)
	}
	if cfg.PassphraseFile != "" {
		t.Fatalf("PassphraseFile defaulted to %q; it must stay unset so the "+
			"interactive prompt is the default", cfg.PassphraseFile)
	}
}

// A passphrase in the environment is readable from /proc and shows up in
// `docker inspect`. Refusing it loudly is the whole point.
func TestConfigRejectsPassphraseInEnvironment(t *testing.T) {
	cfg := DefaultConfig()
	err := cfg.load(func(k string) (string, bool) {
		if k == EnvPassphraseRejected {
			return "hunter2", true
		}
		return "", false
	})
	if err == nil {
		t.Fatal("a passphrase in the environment was accepted")
	}
	if !strings.Contains(err.Error(), EnvPassphraseFile) {
		t.Errorf("the rejection should point at the supported alternative: %v", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the rejection echoed the secret it was rejecting: %v", err)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*Config)
	}{
		{"empty data dir", func(c *Config) { c.DataDir = "" }},
		{"relative data dir", func(c *Config) { c.DataDir = "data" }},
		{"empty listen", func(c *Config) { c.Listen = "" }},
		{"zero shutdown grace", func(c *Config) { c.ShutdownGrace = 0 }},
		{"zero apply drain", func(c *Config) { c.ApplyDrain = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mut(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("Validate accepted it")
			}
		})
	}
}

func TestOpenServeHealthzShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := Open(ctx, testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx) }()

	resp, err := waitForHealthz(d.Addr())
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("healthz body = %q, want %q", body, "ok")
	}

	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve returned %v, want a clean shutdown", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after the context was cancelled")
	}
}

func waitForHealthz(addr string) (*http.Response, error) {
	var lastErr error
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			return resp, nil
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	return nil, lastErr
}

// The keyring is created on first start and opened on the next, and a wrong
// passphrase must fail rather than quietly initialise a second keyring beside
// the credentials it cannot read.
func TestKeyringLifecycleAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "pass")

	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	blob, err := d.Keys.SealCredential("aa:bb:cc:dd:ee:ff", "oonfeewrt", "device-pw")
	if err != nil {
		t.Fatalf("SealCredential: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(secrets.DefaultPath(cfg.DataDir)); err != nil {
		t.Fatalf("keyring was not created: %v", err)
	}

	d2, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	user, pass, err := d2.Keys.OpenCredential("aa:bb:cc:dd:ee:ff", blob)
	if err != nil {
		t.Fatalf("credential from the previous run does not open: %v", err)
	}
	if user != "oonfeewrt" || pass != "device-pw" {
		t.Fatalf("got %q/%q", user, pass)
	}
	d2.Close()

	wrong := cfg
	wrong.PassphraseFile = filepath.Join(t.TempDir(), "wrong")
	if err := os.WriteFile(wrong.PassphraseFile, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	d3, err := Open(ctx, wrong, quietLogger())
	if err == nil {
		d3.Close()
		t.Fatal("Open accepted the wrong passphrase")
	}
	if !errors.Is(err, secrets.ErrBadPassphrase) {
		t.Fatalf("got %v, want ErrBadPassphrase", err)
	}
}

func TestOpenRefusesSecondProcessForTheSameDataDirectory(t *testing.T) {
	cfg := testConfig(t, "exclusive process")
	first, err := Open(context.Background(), cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	secondCfg := cfg
	secondCfg.Listen = "127.0.0.1:0"
	if second, err := Open(context.Background(), secondCfg, quietLogger()); !errors.Is(err, processlock.ErrInUse) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("second daemon error=%v, want exclusive-access refusal", err)
	}
}

func TestMissingKeyringBesideExistingDatabaseIsRefused(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "placeholder passphrase")
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.DBPath(), []byte("existing database fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(ctx, cfg, quietLogger())
	if err == nil {
		d.Close()
		t.Fatal("missing keyring was replaced beside an existing database")
	}
	if !strings.Contains(err.Error(), "restore the matching keyring") {
		t.Fatalf("missing-keyring refusal lacks recovery guidance: %v", err)
	}
	if _, statErr := os.Stat(secrets.DefaultPath(cfg.DataDir)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing keyring was created: %v", statErr)
	}
}

// Open binds the listener before prompting for or reading the passphrase, so a
// port clash is reported without first asking an operator to type a secret.
func TestOpenReportsPortClashBeforeTouchingTheKeyring(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "pass")

	first, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer first.Close()

	clash := cfg
	clash.Listen = first.Addr()
	clash.DataDir = filepath.Join(t.TempDir(), "other")
	d, err := Open(ctx, clash, quietLogger())
	if err == nil {
		d.Close()
		t.Fatal("Open succeeded on an address already in use")
	}
	if _, statErr := os.Stat(secrets.DefaultPath(clash.DataDir)); statErr == nil {
		t.Fatal("a keyring was created despite the daemon failing to start")
	}
}

func TestNoPassphraseSourceIsRefused(t *testing.T) {
	cfg := testConfig(t, "pass")
	cfg.PassphraseFile = ""

	// os.Stdin under `go test` is not a terminal, which is exactly the
	// unattended case this must refuse.
	if _, err := passphraseFor(cfg, true, os.Stdin, io.Discard); !errors.Is(err, ErrNoPassphraseSource) {
		t.Fatalf("got %v, want ErrNoPassphraseSource", err)
	}
}

func TestConnectRefusesAnUnadoptedDevice(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	dev := &store.Device{MAC: "aa:bb:cc:dd:ee:ff", Host: "192.0.2.1", Name: "ap1"}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	if _, err := d.Connect(ctx, dev); err == nil {
		t.Fatal("Connect used a device that was never adopted")
	} else if !strings.Contains(err.Error(), "not adopted") {
		t.Fatalf("unhelpful error for an un-adopted device: %v", err)
	}
}

func TestHostPort(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dev   store.Device
		https bool
		want  string
	}{
		{"default http port omitted", store.Device{Host: "192.168.1.1", Port: 80}, false, "192.168.1.1"},
		{"default https port omitted", store.Device{Host: "192.168.1.1", Port: 443}, true, "192.168.1.1"},
		{"non-default kept", store.Device{Host: "192.168.1.1", Port: 8080}, false, "192.168.1.1:8080"},
		{"zero treated as default", store.Device{Host: "192.168.1.1"}, false, "192.168.1.1"},
		{"https on 80 is not default", store.Device{Host: "192.168.1.1", Port: 80}, true, "192.168.1.1:80"},
		{"ipv6 bracketed", store.Device{Host: "fd00::1", Port: 8080}, false, "[fd00::1]:8080"},
		{"ipv6 default http bracketed", store.Device{Host: "fd00::1", Port: 80}, false, "[fd00::1]:80"},
		{"ipv6 default https bracketed", store.Device{Host: "fd00::1", Port: 443}, true, "[fd00::1]:443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostPort(&tc.dev, tc.https); got != tc.want {
				t.Fatalf("hostPort = %q, want %q", got, tc.want)
			}
		})
	}
}

// ---- apply barrier ----

func TestApplyBarrierWaitsAndTimesOut(t *testing.T) {
	var b applyBarrier
	if !b.wait(time.Millisecond) {
		t.Fatal("wait on an idle barrier did not return immediately")
	}

	end := b.begin()
	if got := b.inFlight(); got != 1 {
		t.Fatalf("inFlight = %d, want 1", got)
	}
	if b.wait(20 * time.Millisecond) {
		t.Fatal("wait reported idle while an apply was running")
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		end()
		end() // idempotent: deferred and called on an early return
	}()
	if !b.wait(5 * time.Second) {
		t.Fatal("wait did not observe the apply finishing")
	}
	if got := b.inFlight(); got != 0 {
		t.Fatalf("inFlight = %d after completion, want 0", got)
	}
}

func TestApplyBarrierConcurrent(t *testing.T) {
	var b applyBarrier
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		end := b.begin()
		go func() {
			defer wg.Done()
			time.Sleep(time.Millisecond)
			end()
		}()
	}
	if !b.wait(5 * time.Second) {
		t.Fatal("wait timed out with 16 short applies")
	}
	wg.Wait()
	if got := b.inFlight(); got != 0 {
		t.Fatalf("inFlight = %d, want 0", got)
	}
}

// An apply must not be cancelled because the operator closed their browser tab
// or the daemon got SIGTERM: the rollback timer on the device keeps running
// either way, and cancelling only removes the party that could confirm.
func TestTrackApplyDetachesFromCallerCancellation(t *testing.T) {
	d := &Daemon{Config: DefaultConfig()}
	ctx, cancel := context.WithCancel(context.Background())
	type key struct{}
	ctx = context.WithValue(ctx, key{}, "carried")
	cancel()

	err := d.TrackApply(ctx, 0, func(actx context.Context) error {
		if actx.Err() != nil {
			t.Errorf("apply context is already cancelled: %v", actx.Err())
		}
		if _, ok := actx.Deadline(); !ok {
			t.Error("apply context has no deadline; a wedged apply would hold shutdown open")
		}
		if v, _ := actx.Value(key{}).(string); v != "carried" {
			t.Error("apply context lost the caller's values")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("TrackApply: %v", err)
	}
}

func TestNestedTrackApplyKeepsTheFleetDeadline(t *testing.T) {
	d := &Daemon{Config: DefaultConfig()}
	d.Config.ApplyDrain = 2 * time.Minute
	caller, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()

	if err := d.TrackApply(caller, 0, func(outer context.Context) error {
		outerDeadline, ok := outer.Deadline()
		if !ok {
			t.Fatal("outer apply has no deadline")
		}
		return d.TrackApply(outer, 7, func(inner context.Context) error {
			innerDeadline, ok := inner.Deadline()
			if !ok {
				t.Fatal("nested apply has no deadline")
			}
			if !innerDeadline.Equal(outerDeadline) {
				t.Fatalf("nested deadline %s reset outer deadline %s",
					innerDeadline, outerDeadline)
			}
			if time.Until(innerDeadline) < time.Minute {
				t.Fatal("caller's short HTTP deadline leaked into the fleet run")
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
}

// Shutdown must wait for applies rather than exiting while a device still has a
// rollback armed.
func TestShutdownWaitsForInFlightApply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := testConfig(t, "pass")
	cfg.ApplyDrain = 5 * time.Second
	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx) }()
	if _, err := waitForHealthz(d.Addr()); err != nil {
		t.Fatalf("healthz: %v", err)
	}

	release := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		_ = d.TrackApply(context.Background(), 0, func(context.Context) error {
			close(finished)
			<-release
			return nil
		})
	}()
	<-finished // the apply is registered

	cancel()
	select {
	case err := <-served:
		t.Fatalf("Serve returned (%v) while an apply was still running", err)
	case <-time.After(300 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after the apply finished")
	}
}

// If an apply will not finish, shutdown proceeds but says so — and the message
// has to be actionable, because the device may revert a change nobody confirmed.
func TestShutdownReportsAnApplyThatOutlastsTheBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := testConfig(t, "pass")
	cfg.ApplyDrain = 200 * time.Millisecond
	d, err := Open(ctx, cfg, quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx) }()
	if _, err := waitForHealthz(d.Addr()); err != nil {
		t.Fatalf("healthz: %v", err)
	}

	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	go func() {
		_ = d.TrackApply(context.Background(), 0, func(context.Context) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	cancel()
	select {
	case err := <-served:
		if err == nil {
			t.Fatal("shutdown reported success while an apply was abandoned")
		}
		if !strings.Contains(err.Error(), "revert") {
			t.Fatalf("the error does not say what is at risk: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown never returned")
	}
}

// The collector must skip devices that were never adopted. Polling one produces
// a stream of authentication failures that reads like a broken device rather
// than one nobody has set up yet.
func TestCollectorSkipsUnadoptedDevices(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := Open(ctx, testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	pending := &store.Device{MAC: "aa:bb:cc:00:00:01", Host: "192.0.2.1", Name: "pending"}
	if err := d.Store.UpsertDevice(ctx, pending); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	if err := d.StartCollector(ctx, collector.Options{
		Baseline: 50 * time.Millisecond, Log: quietLogger(),
	}); err != nil {
		t.Fatalf("StartCollector: %v", err)
	}
	if _, ok := d.collectorRef().Tier(pending.ID); ok {
		t.Fatal("an un-adopted device was added to the poll loop")
	}

	// ...and an adopted one is picked up when it appears.
	adopted := int64(1)
	blob, err := d.Keys.SealCredential("aa:bb:cc:00:00:02", "oonfeewrt", "pw")
	if err != nil {
		t.Fatalf("SealCredential: %v", err)
	}
	live := &store.Device{MAC: "aa:bb:cc:00:00:02", Host: "127.0.0.1", Port: 1,
		Name: "live", AdoptedAt: &adopted, CredEnc: blob}
	if err := d.Store.UpsertDevice(ctx, live); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	d.Track(live)
	if _, ok := d.collectorRef().Tier(live.ID); !ok {
		t.Fatal("Track did not add the adopted device")
	}

	// It is unreachable — port 1 refuses immediately, which is the same fact as
	// an offline device but arrives without waiting out a connect timeout. The
	// sink should record it rather than stay silent.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		events, err := d.Store.RecentEvents(ctx, 20)
		if err != nil {
			t.Fatalf("RecentEvents: %v", err)
		}
		for _, e := range events {
			if e.Event == "device.unreachable" {
				d.Untrack(live.ID)
				if _, ok := d.collectorRef().Tier(live.ID); ok {
					t.Fatal("Untrack left the device in the poll loop")
				}
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("an unreachable device produced no device.unreachable event")
}

// A pause is honoured where the poll loop is built and wherever a device is
// re-registered: at startup, and by a Track carrying a row read before the
// pause landed. Resuming brings the device back.
func TestCollectorHoldsNoPollerForAPausedDevice(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := Open(ctx, testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	adopted := int64(1)
	blob, err := d.Keys.SealCredential("aa:bb:cc:00:10:01", "oonfeewrt", "pw")
	if err != nil {
		t.Fatalf("SealCredential: %v", err)
	}
	dev := &store.Device{MAC: "aa:bb:cc:00:10:01", Host: "127.0.0.1", Port: 1,
		Name: "paused", AdoptedAt: &adopted, CredEnc: blob}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	stale := *dev // read before the pause
	at := int64(100)
	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, &at); err != nil {
		t.Fatalf("SetDevicePaused: %v", err)
	}
	if err := d.StartCollector(ctx, collector.Options{
		Baseline: time.Hour, Log: quietLogger(),
	}); err != nil {
		t.Fatalf("StartCollector: %v", err)
	}
	if _, ok := d.collectorRef().Tier(dev.ID); ok {
		t.Fatal("a paused device was registered at startup")
	}
	d.Track(&stale)
	if _, ok := d.collectorRef().Tier(dev.ID); ok {
		t.Fatal("a row read before the pause re-registered the poller")
	}
	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, nil); err != nil {
		t.Fatalf("resume: %v", err)
	}
	d.Track(&stale)
	if _, ok := d.collectorRef().Tier(dev.ID); !ok {
		t.Fatal("a resumed device was not registered")
	}
	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, &at); err != nil {
		t.Fatalf("pause: %v", err)
	}
	d.Track(&stale)
	if _, ok := d.collectorRef().Tier(dev.ID); ok {
		t.Fatal("pausing a polled device left its poller running")
	}
}

// Track fails closed: when the stored pause cannot be read, a row read before
// a pause must not re-register the poller on the strength of a failed read,
// and a caller whose own row says paused still takes the device out.
func TestTrackAddsNoPollerWhenThePauseCannotBeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := Open(ctx, testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	adopted := int64(1)
	blob, err := d.Keys.SealCredential("aa:bb:cc:00:10:02", "oonfeewrt", "pw")
	if err != nil {
		t.Fatalf("SealCredential: %v", err)
	}
	dev := &store.Device{MAC: "aa:bb:cc:00:10:02", Host: "127.0.0.1", Port: 1,
		Name: "unreadable", AdoptedAt: &adopted, CredEnc: blob}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	at := int64(100)
	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, &at); err != nil {
		t.Fatalf("SetDevicePaused: %v", err)
	}
	if err := d.StartCollector(ctx, collector.Options{
		Baseline: time.Hour, Log: quietLogger(),
	}); err != nil {
		t.Fatalf("StartCollector: %v", err)
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := d.Store.SQL().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	unreadable := func() { exec(`ALTER TABLE devices RENAME TO devices_unreadable`) }
	readable := func() { exec(`ALTER TABLE devices_unreadable RENAME TO devices`) }
	registered := func() bool { _, ok := d.collectorRef().Tier(dev.ID); return ok }

	stale := *dev // read before the pause
	unreadable()
	d.Track(&stale)
	readable()
	if registered() {
		t.Fatal("a failed read of the pause let a stale row register the poller")
	}

	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, nil); err != nil {
		t.Fatalf("resume: %v", err)
	}
	d.Track(&stale)
	if !registered() {
		t.Fatal("precondition: a resumed device was not registered")
	}
	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, &at); err != nil {
		t.Fatalf("pause: %v", err)
	}
	paused := *dev
	paused.PausedAt = &at
	unreadable()
	d.Track(&paused)
	readable()
	if registered() {
		t.Fatal("a caller's paused row left the poller running when the store could not be read")
	}
}

// An apply must automatically stop the poll loop for that device: a read landing
// between staged operations sees a config that is neither the old nor the new.
func TestTrackApplyQuiescesTheDevice(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := Open(ctx, testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	adopted := int64(1)
	blob, _ := d.Keys.SealCredential("aa:bb:cc:00:00:03", "oonfeewrt", "pw")
	dev := &store.Device{MAC: "aa:bb:cc:00:00:03", Host: "127.0.0.1", Port: 1,
		Name: "dev", AdoptedAt: &adopted, CredEnc: blob}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	if err := d.StartCollector(ctx, collector.Options{
		Baseline: 50 * time.Millisecond, Log: quietLogger(),
	}); err != nil {
		t.Fatalf("StartCollector: %v", err)
	}

	err = d.TrackApply(ctx, dev.ID, func(context.Context) error {
		if n := d.applies.inFlight(); n != 1 {
			t.Errorf("inFlight = %d during an apply, want 1", n)
		}
		if !d.collectorRef().Quiesced(dev.ID) {
			t.Error("the device is still being polled during its own apply")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("TrackApply: %v", err)
	}
	if n := d.applies.inFlight(); n != 0 {
		t.Errorf("inFlight = %d after the apply, want 0", n)
	}
	if d.collectorRef().Quiesced(dev.ID) {
		t.Error("polling was not resumed after the apply finished")
	}
}

// Force must work in the situation it exists for.
//
// It is documented as removing a device "even if the device could not be
// reached at all — for hardware that is gone for good", and an unreachable
// device always fails phase 2 with ErrOperatorRequired: there is no controller
// session and no SSH. The Force check used to sit AFTER the early return for
// that error, so the flag was unreachable in exactly that case and the caller
// got a 409 asking for the credential of a router that no longer exists.
func TestForceRemovesADeviceThatCannotBeReached(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "operator passphrase"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	// An adopted device at an address nothing answers on: no controller
	// session, no SSH, which is what "gone for good" looks like.
	blob, err := d.Keys.SealCredential("de:ad:be:ef:00:01", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	at := int64(1)
	dev := &store.Device{MAC: "de:ad:be:ef:00:01", Host: "127.0.0.1", Port: 1,
		Name: "gone", Scheme: "http", AdoptedAt: &at, CredEnc: blob}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if err := d.Store.RecordOwned(ctx, []store.OwnedSection{{
		DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan1_radio0",
		RenderedHash: "known", AppliedAt: 1,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := d.StartCollector(ctx, collector.Options{
		Baseline: time.Minute, Log: quietLogger(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.collectorRef().Tier(dev.ID); !ok {
		t.Fatal("precondition: adopted device is not tracked")
	}

	// Without Force: refuse because phase 1 could not be proved. An SSH
	// credential cannot repair the controller session, and neither the row nor
	// its polling target may disappear on this retryable failure.
	res, err := d.Unadopt(ctx, api.UnadoptRequest{DeviceID: dev.ID})
	if err == nil || errors.Is(err, api.ErrOperatorRequired) {
		t.Fatalf("unforced unreachable unadopt = %v, want a phase-1 controller error", err)
	}
	if res.Removed {
		t.Error("unforced unadopt removed a device with unproved config and a footprint")
	}
	if res.ConfigRevertComplete || len(res.ConfigRemains) != 1 {
		t.Fatalf("unproved config hand-back was not reported exactly: %+v", res)
	}
	if _, err := d.Store.DeviceByID(ctx, dev.ID); err != nil {
		t.Fatalf("the device row should survive a refused unadopt: %v", err)
	}
	if _, ok := d.collectorRef().Tier(dev.ID); !ok {
		t.Fatal("a failed unadopt silently stopped polling until restart")
	}

	// With Force: gone from the inventory, and the residue reported — that
	// response is the last record of what is still on the device.
	res, err = d.Unadopt(ctx, api.UnadoptRequest{DeviceID: dev.ID, Force: true})
	if err != nil {
		t.Fatalf("forced unadopt: %v", err)
	}
	if !res.Removed {
		t.Fatal("Force did not remove the device — the flag is dead code again")
	}
	if !res.FootprintRemains {
		t.Error("a forced removal from an unreachable device must still report " +
			"that a footprint remains; claiming otherwise says the device is clean")
	}
	if len(res.Residue) == 0 {
		t.Error("forced removal deleted the only record of what is on the device " +
			"without listing it")
	}
	if got := strings.Join(res.CleanupCommands, "\n"); !strings.Contains(got, "uci -q delete rpcd.oonfeewrt") ||
		!strings.Contains(got, "rm -f '/usr/share/rpcd/acl.d/oonfeewrt.json'") ||
		!strings.Contains(got, "uci -q delete wireless.oowrt_wlan1_radio0") {
		t.Errorf("forced removal did not preserve an actionable cleanup recipe: %q", got)
	}
	if len(res.ConfigRemains) != 1 || res.ConfigRemains[0] != "wireless.oowrt_wlan1_radio0" {
		t.Fatalf("forced removal lost the exact config residue: %+v", res.ConfigRemains)
	}
	if _, err := d.Store.DeviceByID(ctx, dev.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the device row survived a forced unadopt: %v", err)
	}
	if _, ok := d.collectorRef().Tier(dev.ID); ok {
		t.Fatal("a forced inventory removal left the device in the poll loop")
	}
}

// A prompt that cannot be answered should say what would answer it.
//
// The commonest cause of a failed unlock in practice is not a typo: it is that
// the passphrase was generated by an automated run and written to a file, so
// nobody ever knew it. The underlying error — "wrong passphrase, or the keyring
// is corrupt" — is accurate and answers none of "what do I do now".
//
// Tested on the message rather than through Open, because the branch only
// exists when a human was prompted at a real terminal, which a test cannot
// stage. Without a terminal the daemon fails earlier and more helpfully.
func TestUnlockHintNamesThePassphraseFile(t *testing.T) {
	base := errors.New("secrets: cannot unwrap the key")

	got := unlockHint(Config{}, "/data/keyring.json", base)
	if !strings.Contains(got.Error(), "-passphrase-file") {
		t.Errorf("a failed unlock did not name the flag that would fix it: %v", got)
	}
	if !strings.Contains(got.Error(), "/data/keyring.json") {
		t.Errorf("the hint does not say which keyring: %v", got)
	}
	// The original failure has to survive: a caller matching on it must keep
	// working, and the hint is an addition rather than a replacement.
	if !errors.Is(got, base) {
		t.Error("the hint replaced the underlying error instead of wrapping it")
	}
}

// The other half, which is what makes the first half safe to trust: someone who
// already passed the flag has a different problem, and telling them to use the
// flag they just used is noise dressed as help.
func TestUnlockHintStaysQuietWhenAFileWasUsed(t *testing.T) {
	base := errors.New("secrets: cannot unwrap the key")

	got := unlockHint(Config{PassphraseFile: "/run/pass"}, "/data/keyring.json", base)
	if strings.Contains(got.Error(), "-passphrase-file") {
		t.Errorf("told an operator to use the flag they already used: %v", got)
	}
	if got != base {
		t.Errorf("wrapped an error it had nothing to add to: %v", got)
	}
}
