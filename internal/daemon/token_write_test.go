package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/applyengine"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// An API token reaches routers through a fleet apply or a manual neighbour
// push. These run a real token through the daemon's own HTTP handler, its
// apply and push code and mock routers, so moving the recheck after a write,
// dropping it, or losing the token in a detached context fails here.

const writeTestSecret = "oft_" + "daemonTokenRecheckTestSecret0123456789abcde"

// seedWriteToken gives the controller an owner and an admin-ceiling token
// whose secret is writeTestSecret.
func seedWriteToken(t *testing.T, d *Daemon) (int64, store.AccountActor) {
	t.Helper()
	ctx := context.Background()
	owner, err := d.Store.CreateFirstAdmin(ctx, "owner", "owner-hash")
	if err != nil {
		t.Fatal(err)
	}
	actor := store.AccountActor{AdminID: owner.ID, Username: owner.Username}
	digest := sha256.Sum256([]byte(writeTestSecret))
	token, err := d.Store.CreateAPIToken(ctx, actor, "owner-hash", "script", store.RoleAdmin, false,
		digest[:], time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return token.ID, actor
}

// tokenRequest sends one request with writeTestSecret from a direct loopback
// client, which counts as a secure transport.
func tokenRequest(d *Daemon, method, path string, body any) *httptest.ResponseRecorder {
	var payload io.Reader = http.NoBody
	if body != nil {
		blob, _ := json.Marshal(body)
		payload = bytes.NewReader(blob)
	}
	req := httptest.NewRequest(method, path, payload)
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("Authorization", "Bearer "+writeTestSecret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	d.http.Handler.ServeHTTP(w, req)
	return w
}

// tapRouter forwards to a mock router. Every request body is shown to hook
// first, which may block it; rewrite substitutes response bytes, so two mocks
// can report different BSSIDs.
func tapRouter(t *testing.T, mockAddr string, rewrite map[string]string,
	hook func(body []byte)) string {
	t.Helper()
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: mockAddr})
	proxy.ModifyResponse = func(resp *http.Response) error {
		if len(rewrite) == 0 {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		for from, to := range rewrite {
			body = bytes.ReplaceAll(body, []byte(from), []byte(to))
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Del("Content-Length")
		return nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if hook != nil {
			hook(body)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func isNeighbourPush(body []byte) bool { return bytes.Contains(body, []byte("rrm_nr_set")) }

// twoAPApplyFixture is two adopted APs, each with a pending WLAN change.
func twoAPApplyFixture(t *testing.T) (*Daemon, *store.Device, *store.Device, *api.PreviewResult) {
	t.Helper()
	ctx := context.Background()
	d := openDaemon(t)
	d.Config.ApplyDrain = applyengine.MinApplyBudget() + 5*time.Second
	first := seedAP(t, d, "02:00:00:00:16:01", "first-ap", startMock(t), capability.Present)
	second := seedAP(t, d, "02:00:00:00:16:02", "second-ap", startMock(t), capability.Present)
	for _, dev := range []*store.Device{first, second} {
		if err := d.Store.SetCapabilities(ctx, dev.ID,
			bindingCaps("Generic MAC80211"), string(capability.ClassA)); err != nil {
			t.Fatal(err)
		}
		bindingSetOption(t, d, dev.ID, "wireless", "default_radio0", "oonfeewrt", "1")
	}
	bindingSaveWLAN(t, d, []int64{first.ID, second.ID}, "OpenWrt", "hunter22", model.PMFDisabled)
	preview := bindingPreview(t, d)
	if len(preview.Devices) != 2 {
		t.Fatalf("preview rows = %+v, want two", preview.Devices)
	}
	for _, row := range preview.Devices {
		if row.Error != "" || len(row.Changes) == 0 {
			t.Fatalf("fixture did not give both devices pending changes: %+v", preview.Devices)
		}
	}
	return d, first, second, preview
}

// startTokenApply starts a fleet apply by API token while hold keeps one
// device's turn, and returns once the apply waits on it.
func startTokenApply(t *testing.T, d *Daemon, preview *api.PreviewResult,
	hold *store.Device) (release func(), done <-chan *httptest.ResponseRecorder) {
	t.Helper()
	release, err := d.deviceOps.acquire(context.Background(), hold.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		out <- tokenRequest(d, http.MethodPost, "/api/v1/site/apply", map[string]any{
			"operation_id": daemonApplyOperationID, "preview_token": preview.PreviewToken,
		})
	}()
	waitForGateUsers(t, &d.deviceOps, hold.ID, 2)
	return release, out
}

func awaitResponse(t *testing.T, done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case w := <-done:
		return w
	case <-time.After(60 * time.Second):
		t.Fatal("the request did not finish")
		return nil
	}
}

// Revoked or expired while the apply waits for its first device, the token
// writes to no router and the operation records that nothing was written.
func TestTokenFleetApplyInvalidatedBeforeItsFirstWriteWritesNothing(t *testing.T) {
	for _, c := range []struct {
		name       string
		invalidate func(t *testing.T, d *Daemon, id int64, actor store.AccountActor, clock *atomic.Int64)
	}{
		{"revoked", func(t *testing.T, d *Daemon, id int64, actor store.AccountActor, _ *atomic.Int64) {
			if _, err := d.Store.RevokeAPIToken(context.Background(), id, actor); err != nil {
				t.Fatal(err)
			}
		}},
		// The token lasts a day; the controller's clock moves two days on.
		{"expired", func(_ *testing.T, _ *Daemon, _ int64, _ store.AccountActor, clock *atomic.Int64) {
			clock.Store(int64(48 * time.Hour))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, first, second, preview := twoAPApplyFixture(t)
			id, actor := seedWriteToken(t, d)
			var clock atomic.Int64
			d.api.Now = func() time.Time { return time.Now().Add(time.Duration(clock.Load())) }
			before := []string{bindingConfigFingerprint(t, d, first.ID), bindingConfigFingerprint(t, d, second.ID)}

			release, done := startTokenApply(t, d, preview, first)
			c.invalidate(t, d, id, actor, &clock)
			release()
			w := awaitResponse(t, done)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("apply status %d: %s", w.Code, w.Body.String())
			}
			for i, dev := range []*store.Device{first, second} {
				if bindingConfigFingerprint(t, d, dev.ID) != before[i] {
					t.Fatalf("%s was written after its token went", dev.Name)
				}
			}
			op, err := d.Store.ApplyOperation(context.Background(), daemonApplyOperationID)
			if err != nil {
				t.Fatal(err)
			}
			if op.State != store.ApplyOperationFailed || op.WriteState != store.ApplyWriteStateNone {
				t.Fatalf("durable operation = %+v, want failed with nothing written", op)
			}
		})
	}
}

// Revoked after the first device took its change, the apply stops before
// the next device, which keeps its old configuration.
func TestTokenFleetApplyRevokedAfterAWriteStopsBeforeTheNextDevice(t *testing.T) {
	d, first, second, preview := twoAPApplyFixture(t)
	id, actor := seedWriteToken(t, d)
	before := bindingConfigFingerprint(t, d, second.ID)

	release, done := startTokenApply(t, d, preview, second)
	if _, err := d.Store.RevokeAPIToken(context.Background(), id, actor); err != nil {
		t.Fatal(err)
	}
	release()
	w := awaitResponse(t, done)
	if w.Code != http.StatusOK {
		t.Fatalf("apply status %d: %s", w.Code, w.Body.String())
	}
	var res api.ApplyResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Aborted || res.AbortedAfter != first.Name || len(res.Devices) != 2 {
		t.Fatalf("apply result = %+v, want stopped after %s", res, first.Name)
	}
	if row := res.Devices[0]; row.Outcome != string(applyengine.Applied) {
		t.Fatalf("first device = %+v, want applied", row)
	}
	if row := res.Devices[1]; row.Outcome != "error" || row.Changes != 0 ||
		!strings.Contains(row.Reason, "revoked") {
		t.Fatalf("second device = %+v, want refused with no changes", row)
	}
	if len(res.Remaining) != 1 || res.Remaining[0].DeviceID != second.ID {
		t.Fatalf("remaining = %+v, want the refused second device", res.Remaining)
	}
	if bindingConfigFingerprint(t, d, second.ID) != before {
		t.Fatal("the device after the revocation was written")
	}
	op, err := d.Store.ApplyOperation(context.Background(), daemonApplyOperationID)
	if err != nil {
		t.Fatal(err)
	}
	if op.State != store.ApplyOperationFailed || op.WriteState != store.ApplyWriteStatePossible ||
		len(op.Devices) != 2 || op.Devices[1].WriteState != store.ApplyWriteStateNone {
		t.Fatalf("durable operation = %+v", op)
	}
}

// Revoked while the push reads the fleet, the token pushes nothing.
func TestTokenNeighbourPushRevokedDuringReadsPushesNothing(t *testing.T) {
	d := openDaemon(t)
	id, actor := seedWriteToken(t, d)
	seedRoamingWLAN(t, d, "OpenWrt", true)
	reading, proceed := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	var pushes atomic.Int32
	host := tapRouter(t, startMock(t), nil, func(body []byte) {
		if isNeighbourPush(body) {
			pushes.Add(1)
		}
		if first.CompareAndSwap(false, true) {
			close(reading)
			<-proceed
		}
	})
	seedAP(t, d, "02:00:00:00:16:11", "kv-ap", host, capability.Present)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- tokenRequest(d, http.MethodPost, "/api/v1/roaming/neighbours", nil) }()
	<-reading
	// In the store only, so the request's cancellation is not what stops it.
	if _, err := d.Store.RevokeAPIToken(context.Background(), id, actor); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	if w := awaitResponse(t, done); w.Code != http.StatusUnauthorized {
		t.Fatalf("push status %d: %s", w.Code, w.Body.String())
	}
	if n := pushes.Load(); n != 0 {
		t.Fatalf("a revoked token pushed neighbour lists %d time(s)", n)
	}
}

// Revoked while the first device is pushed, the push stops before the next
// device and says so on its row.
func TestTokenNeighbourPushRevokedMidRunStopsBeforeTheNextDevice(t *testing.T) {
	d := openDaemon(t)
	id, actor := seedWriteToken(t, d)
	seedRoamingWLAN(t, d, "OpenWrt", true)
	pushing, proceed := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	var pushes atomic.Int32
	hook := func(body []byte) {
		if !isNeighbourPush(body) {
			return
		}
		pushes.Add(1)
		if held.CompareAndSwap(false, true) {
			close(pushing)
			<-proceed
		}
	}
	seedAP(t, d, "02:00:00:00:16:21", "kv-one", tapRouter(t, startMock(t), nil, hook), capability.Present)
	// The same mock data under other BSSIDs, so both devices are planned.
	seedAP(t, d, "02:00:00:00:16:22", "kv-two", tapRouter(t, startMock(t), map[string]string{
		"00:ab:24:4": "00:cd:24:4", "0000ab244": "0000cd244",
	}, hook), capability.Present)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- tokenRequest(d, http.MethodPost, "/api/v1/roaming/neighbours", nil) }()
	select {
	case <-pushing:
	case w := <-done:
		t.Fatalf("no push started: %d %s", w.Code, w.Body.String())
	}
	if _, err := d.Store.RevokeAPIToken(context.Background(), id, actor); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	w := awaitResponse(t, done)
	if w.Code != http.StatusOK {
		t.Fatalf("push status %d: %s", w.Code, w.Body.String())
	}
	if n := pushes.Load(); n != 1 {
		t.Fatalf("pushes = %d, want only the one in flight at revocation", n)
	}
	var res api.NeighbourResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Devices) != 2 {
		t.Fatalf("devices = %+v", res.Devices)
	}
	updated, stopped := 0, 0
	for _, row := range res.Devices {
		if row.Updated > 0 {
			updated++
		}
		if strings.Contains(row.Error, "not pushed") && strings.Contains(row.Error, "revoked") {
			stopped++
		}
	}
	if updated != 1 || stopped != 1 {
		t.Fatalf("devices = %+v, want one pushed and one stopped", res.Devices)
	}
}
