package api

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/portablebackup"
	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// localLibreSpeed is a fake of LibreSpeed's documented backend on this host:
// garbage.php sends ckSize chunks of 1 MiB, empty.php reads and answers
// nothing. It counts every request, so a test can prove nothing was sent.
// With a gate, garbage.php waits until the gate is closed.
func localLibreSpeed(t *testing.T, gate chan struct{}) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/speedtest/backend/garbage.php":
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
			chunks, _ := strconv.Atoi(r.URL.Query().Get("ckSize"))
			for range chunks {
				_, _ = w.Write(make([]byte, 1<<20))
			}
		case "/speedtest/backend/empty.php":
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// lanNetwork gives each fake a LAN name and address and points the
// controller's LibreSpeed network at them: the name resolves to its address,
// which the guard checks, and a dial of that address reaches the fake. It
// returns each fake's base URL and counts every dial.
func lanNetwork(h *harness, fakes map[string]*httptest.Server) (map[string]string, *atomic.Int64) {
	var dials atomic.Int64
	addresses, listeners, bases := map[string]string{}, map[string]string{}, map[string]string{}
	n := 10
	for name, server := range fakes {
		ip := "10.20.30." + strconv.Itoa(n)
		n++
		_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
		addresses[name], listeners[net.JoinHostPort(ip, port)] = ip, server.Listener.Addr().String()
		bases[name] = "http://" + name + ":" + port + "/speedtest/"
	}
	h.srv.speedTestNetwork = speedtest.Network{
		Lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if ip, ok := addresses[host]; ok {
				return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dials.Add(1)
			listener, ok := listeners[address]
			if !ok {
				return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrNotExist}
			}
			return (&net.Dialer{}).DialContext(ctx, network, listener)
		},
	}
	return bases, &dials
}

// The provider is the owner's: Cloudflare until an owner chooses, a change
// is validated and audited, the disclosure names the new provider and its
// exact endpoints before anything is sent to it, a Run pressed under the old
// disclosure is refused, the result records the provider and server it ran
// against, and none of it touches the Fleet.
func TestSpeedTestProviderIsTheOwnersAndDisclosedBeforeAnyRequest(t *testing.T) {
	h := newHarness(t)
	h.setup()
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	fake, requests := localLibreSpeed(t, nil)
	bases, _ := lanNetwork(h, map[string]*httptest.Server{"librespeed.lan": fake})
	base := bases["librespeed.lan"]

	body := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))
	provider := body["provider"].(map[string]any)
	test := body["test"].(map[string]any)
	if provider["provider"] != "cloudflare" || provider["server_url"] != "" || provider["revision"] != float64(0) ||
		test["provider"] != "Cloudflare" || test["endpoint"] != "https://speed.cloudflare.com" ||
		body["disclosure"].(map[string]any)["provider_note"] != "" {
		t.Fatalf("default provider=%v test=%v", provider, test)
	}
	cloudflarePlan := test["plan_id"].(string)

	for name, bad := range map[string]map[string]any{
		"unknown provider":       {"provider": "ookla", "revision": 0},
		"no revision":            {"provider": "cloudflare"},
		"server for cloudflare":  {"provider": "cloudflare", "server_url": base, "revision": 0},
		"librespeed no server":   {"provider": "librespeed", "revision": 0},
		"credentials in address": {"provider": "librespeed", "server_url": "https://user:pw@speed.example/", "revision": 0},
		"query in address":       {"provider": "librespeed", "server_url": base + "?x=1", "revision": 0},
		"not http":               {"provider": "librespeed", "server_url": "file:///etc/passwd", "revision": 0},
		"the controller host":    {"provider": "librespeed", "server_url": fake.URL + "/speedtest/", "revision": 0},
		"cloud metadata":         {"provider": "librespeed", "server_url": "http://169.254.169.254/", "revision": 0},
	} {
		if w := h.do(http.MethodPut, "/api/v1/speedtests/provider", bad); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}

	w := h.do(http.MethodPut, "/api/v1/speedtests/provider",
		map[string]any{"provider": "librespeed", "server_url": " " + strings.TrimSuffix(base, "/") + " ", "revision": 0})
	saved := h.json(w)
	if w.Code != http.StatusOK || saved["changed"] != true || saved["server_url"] != base || saved["revision"] != float64(1) {
		t.Fatalf("save: %d %v", w.Code, saved)
	}
	if w := h.do(http.MethodPut, "/api/v1/speedtests/provider",
		map[string]any{"provider": "cloudflare", "revision": 0}); w.Code != http.StatusConflict {
		t.Fatalf("stale form: %d %s", w.Code, w.Body)
	}
	// The consent given for Cloudflare does not carry over.
	if w := h.do(http.MethodPost, "/api/v1/speedtests",
		map[string]any{"acknowledge_data_use": true, "plan_id": cloudflarePlan}); w.Code != http.StatusConflict {
		t.Fatalf("run under the old disclosure: %d %s", w.Code, w.Body)
	}
	if active, err := h.db.ActiveSpeedTest(context.Background()); err != nil || active != nil {
		t.Fatalf("old disclosure created job=%+v err=%v", active, err)
	}

	body = h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))
	test = body["test"].(map[string]any)
	if test["provider"] != "LibreSpeed" || test["endpoint"] != base ||
		test["download_endpoint"] != base+"backend/garbage.php" || test["upload_endpoint"] != base+"backend/empty.php" ||
		body["disclosure"].(map[string]any)["provider_note"] == "" {
		t.Fatalf("disclosure after the change=%v", body)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d request(s) reached the provider before a run was confirmed", n)
	}

	started := h.do(http.MethodPost, "/api/v1/speedtests",
		map[string]any{"acknowledge_data_use": true, "plan_id": test["plan_id"]})
	if started.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", started.Code, started.Body)
	}
	job := waitSpeedJob(t, h.db, h.json(started)["id"].(string), "completed")
	if job.Provider != "LibreSpeed" || job.Endpoint != base || job.DownloadMbps == nil ||
		job.BytesDownloaded != 10<<20 || job.BytesUploaded != 5<<20 {
		t.Fatalf("recorded job=%+v", job)
	}
	if requests.Load() == 0 {
		t.Fatal("the run never reached the chosen provider")
	}

	var audits, startAudits int
	if err := h.db.SQL().QueryRow(`SELECT COUNT(*) FROM events WHERE event=? AND detail_json LIKE ?`,
		store.SpeedTestProviderEvent, `%"server_url":"`+base+`"%`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SQL().QueryRow(`SELECT COUNT(*) FROM events WHERE event='speedtest.start' AND detail_json LIKE ?`,
		`%"endpoint":"`+base+`"%`).Scan(&startAudits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 || startAudits != 1 {
		t.Fatalf("provider audits=%d start audits naming the endpoint=%d", audits, startAudits)
	}

	seedAccount(t, h, "viewer", store.RoleViewer)
	loginAs(t, h, "viewer")
	if got := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))["provider"].(map[string]any); got["provider"] != "librespeed" {
		t.Fatalf("viewer provider=%v", got)
	}
	if w := h.do(http.MethodPut, "/api/v1/speedtests/provider", map[string]any{"provider": "cloudflare", "revision": 1}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer changed the provider: %d", w.Code)
	}
	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("speed-test provider work made %d Fleet call(s)", n)
	}
}

// A saved setting that fails validation (only reachable by editing the
// database or restoring a hand-made backup) leaves the disclosure empty and
// the provider in error, its address is shown to nobody, and a Run under the
// plan reviewed before it was saved is refused, so nothing is sent to an
// address that was never checked.
func TestSpeedTestProviderInvalidSavedSettingDisclosesNothingAndRunsNothing(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, dials := lanNetwork(h, map[string]*httptest.Server{})
	cloudflarePlan := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))["test"].(map[string]any)["plan_id"]
	if _, err := h.db.SQL().Exec(`INSERT INTO speed_test_provider (id,provider,server_url,revision,changed_at,changed_by)
VALUES (1,'librespeed','http://user:sentinel-secret@10.20.30.10/',1,1,'admin')`); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		t.Helper()
		w := h.do(http.MethodGet, "/api/v1/speedtests", nil)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "sentinel-secret") {
			t.Fatalf("read: %d %s", w.Code, w.Body)
		}
		return h.json(w)
	}
	body := read()
	if provider := body["provider"].(map[string]any); provider["error"] == nil || provider["server_url"] != "" ||
		provider["revision"] != float64(1) || body["test"].(map[string]any)["plan_id"] != "" {
		t.Fatalf("invalid setting disclosed %v", body)
	}
	if w := h.do(http.MethodPost, "/api/v1/speedtests",
		map[string]any{"acknowledge_data_use": true, "plan_id": cloudflarePlan}); w.Code == http.StatusAccepted {
		t.Fatalf("started under an invalid provider: %s", w.Body)
	}
	if active, err := h.db.ActiveSpeedTest(context.Background()); err != nil || active != nil {
		t.Fatalf("invalid provider created job=%+v err=%v", active, err)
	}
	seedAccount(t, h, "viewer", store.RoleViewer)
	loginAs(t, h, "viewer")
	read()
	loginAs(t, h, "admin")
	if w := h.do(http.MethodPut, "/api/v1/speedtests/provider", map[string]any{"provider": "cloudflare", "revision": 1}); w.Code != http.StatusOK {
		t.Fatalf("repair: %d %s", w.Code, w.Body)
	}
	if got := read()["test"].(map[string]any); got["provider"] != "Cloudflare" {
		t.Fatalf("after repair test=%v", got)
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("%d connection(s) attempted to the refused address", n)
	}
}

// A Save while a disclosure is being read waits for it, so every response
// describes one setting: the provider line and the plan, endpoints and note
// a Run is checked against never come from two different saves.
func TestSpeedTestDisclosureIsOneSettingDuringASave(t *testing.T) {
	h := newHarness(t)
	h.setup()
	fake, requests := localLibreSpeed(t, nil)
	bases, _ := lanNetwork(h, map[string]*httptest.Server{"librespeed.lan": fake})
	save := h.request(http.MethodPut, "/api/v1/speedtests/provider",
		map[string]any{"provider": "librespeed", "server_url": bases["librespeed.lan"], "revision": 0})
	saved := make(chan int, 1)
	choose := h.srv.SpeedTests.Runners
	var once sync.Once
	h.srv.SpeedTests.Runners = func(ctx context.Context) (speedtest.Runner, error) {
		once.Do(func() {
			go func() {
				w := httptest.NewRecorder()
				h.mux.ServeHTTP(w, save)
				saved <- w.Code
			}()
			// Long enough for an unsynchronised Save to commit in between.
			time.Sleep(100 * time.Millisecond)
		})
		return choose(ctx)
	}
	body := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))
	provider, test := body["provider"].(map[string]any), body["test"].(map[string]any)
	if provider["provider"] != "cloudflare" || test["provider"] != "Cloudflare" ||
		body["disclosure"].(map[string]any)["provider_note"] != "" {
		t.Fatalf("one response described two settings: provider=%v test=%v", provider, test)
	}
	if code := <-saved; code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
	body = h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))
	if body["provider"].(map[string]any)["server_url"] != bases["librespeed.lan"] ||
		body["test"].(map[string]any)["endpoint"] != bases["librespeed.lan"] {
		t.Fatalf("after the save: %v", body)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d request(s) sent without a run", n)
	}
}

// A test already running keeps the server it was confirmed for when the
// owner saves another one: it finishes there and is recorded against it, and
// the new server receives nothing until a run is confirmed for it.
func TestSpeedTestSaveDuringARunLeavesTheRunOnItsServer(t *testing.T) {
	h := newHarness(t)
	h.setup()
	gate := make(chan struct{})
	office, officeRequests := localLibreSpeed(t, gate)
	lab, labRequests := localLibreSpeed(t, nil)
	bases, _ := lanNetwork(h, map[string]*httptest.Server{"office.lan": office, "lab.lan": lab})
	if w := h.do(http.MethodPut, "/api/v1/speedtests/provider",
		map[string]any{"provider": "librespeed", "server_url": bases["office.lan"], "revision": 0}); w.Code != http.StatusOK {
		t.Fatalf("save office: %d %s", w.Code, w.Body)
	}
	plan := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))["test"].(map[string]any)["plan_id"]
	started := h.do(http.MethodPost, "/api/v1/speedtests", map[string]any{"acknowledge_data_use": true, "plan_id": plan})
	if started.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", started.Code, started.Body)
	}
	id := h.json(started)["id"].(string)
	for deadline := time.Now().Add(5 * time.Second); officeRequests.Load() <= int64(5); {
		if time.Now().After(deadline) {
			t.Fatal("the run never reached the download")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if w := h.do(http.MethodPut, "/api/v1/speedtests/provider",
		map[string]any{"provider": "librespeed", "server_url": bases["lab.lan"], "revision": 1}); w.Code != http.StatusOK {
		t.Fatalf("save lab during the run: %d %s", w.Code, w.Body)
	}
	if got := h.json(h.do(http.MethodGet, "/api/v1/speedtests", nil))["test"].(map[string]any); got["endpoint"] != bases["lab.lan"] {
		t.Fatalf("disclosure after the save=%v", got)
	}
	close(gate)
	job := waitSpeedJob(t, h.db, id, "completed")
	if job.Endpoint != bases["office.lan"] || job.BytesUploaded != 5<<20 {
		t.Fatalf("job=%+v", job)
	}
	if n := labRequests.Load(); n != 0 {
		t.Fatalf("the newly saved server received %d request(s) without a run", n)
	}
}

// A portable backup carries the owner's provider, so a controller started
// from the restored database discloses the same server before any run, and
// neither the backup nor that disclosure sends anything to the server.
func TestSpeedTestProviderTravelsInAPortableBackupWithoutARequest(t *testing.T) {
	h := newBackupHarness(t)
	fake, requests := localLibreSpeed(t, nil)
	bases, dials := lanNetwork(h, map[string]*httptest.Server{"librespeed.lan": fake})
	if w := h.do(http.MethodPut, "/api/v1/speedtests/provider",
		map[string]any{"provider": "librespeed", "server_url": bases["librespeed.lan"], "revision": 0}); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	completed := waitBackupState(t, h, startBackup(t, h, testExportPassphrase, testExportPassphrase).ID, "completed")
	w := loopbackBackupDo(h, http.MethodGet, "/api/v1/backups/"+completed.ID+"/download", nil)
	artifact := filepath.Join(t.TempDir(), "provider.oowrtbak")
	if err := os.WriteFile(artifact, w.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	stage, err := portablebackup.Extract(context.Background(), artifact, t.TempDir(), []byte(testExportPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Cleanup()
	db, err := sql.Open("sqlite", stage.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	var provider, server string
	err = db.QueryRow(`SELECT provider,server_url FROM speed_test_provider WHERE id=1`).Scan(&provider, &server)
	db.Close()
	if err != nil || provider != speedtest.ProviderLibreSpeed || server != bases["librespeed.lan"] {
		t.Fatalf("backed-up provider=%q server=%q err=%v", provider, server, err)
	}
	// A controller on the restored database, on the same network.
	restoredDB, err := store.Open(context.Background(), "sqlite", stage.DatabasePath, h.srv.Keys)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	srv := New(restoredDB, newStubFleet(), nil, quiet())
	srv.Keys = h.srv.Keys
	srv.speedTestNetwork = h.srv.speedTestNetwork
	restored := &harness{t: t, srv: srv, mux: srv.Routes(), db: restoredDB, fleet: newStubFleet()}
	login := restored.do(http.MethodPost, "/api/v1/login", map[string]string{"username": "admin", "password": testPassword})
	if login.Code != http.StatusOK {
		t.Fatalf("login to the restored controller: %d %s", login.Code, login.Body)
	}
	restored.csrf, _ = restored.json(login)["csrf"].(string)
	body := restored.json(restored.do(http.MethodGet, "/api/v1/speedtests", nil))
	if test := body["test"].(map[string]any); test["provider"] != speedtest.ProviderLibreSpeedName || test["endpoint"] != bases["librespeed.lan"] {
		t.Fatalf("restored disclosure=%v", test)
	}
	if requests.Load() != 0 || dials.Load() != 0 {
		t.Fatalf("the backup or the restored disclosure reached the server: requests=%d dials=%d", requests.Load(), dials.Load())
	}
}
