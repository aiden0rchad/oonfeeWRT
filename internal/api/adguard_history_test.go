package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// The schedule is the owner's, off by default and needs a saved connection;
// reading history never contacts AdGuard Home; once on, a poll's completed
// hours reach the history endpoint with the bucket length; and none of it
// touches the Fleet.
func TestAdGuardHistoryIsOwnerScheduledAndNeverTouchesFleet(t *testing.T) {
	h := newHarness(t)
	h.setup()
	spy := &speedFleetSpy{}
	h.srv.Fleet = spy
	var reads atomic.Int64
	now := time.Now()
	hour := now.Unix() - now.Unix()%3600 - 3600
	h.srv.AdGuardHistory.Read = func(context.Context, integrations.AdGuardConfig) integrations.AdGuardHistoryRead {
		reads.Add(1)
		return integrations.AdGuardHistoryRead{Outcome: integrations.HistoryOK,
			Hours: []integrations.AdGuardHour{{Hour: hour, Queries: 40, Blocked: 4}}}
	}

	view := h.json(h.do(http.MethodGet, "/api/v1/integrations/adguard/history", nil))
	if view["enabled"] != false || view["interval_s"] != float64(3600) || view["bucket_s"] != float64(3600) || view["retention_days"] != float64(90) {
		t.Fatalf("default view=%v", view)
	}
	on := map[string]any{"enabled": true, "interval_s": 3600, "revision": 0}
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", on); w.Code != http.StatusConflict {
		t.Fatalf("on without a connection: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", map[string]any{"enabled": true, "interval_s": 60, "revision": 0}); w.Code != http.StatusBadRequest {
		t.Fatalf("unlisted interval: %d", w.Code)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", map[string]any{"enabled": true, "interval_s": 3600}); w.Code != http.StatusBadRequest {
		t.Fatalf("no revision: %d", w.Code)
	}
	opened := h.json(h.do(http.MethodGet, "/api/v1/integrations/adguard", nil))
	if w := h.do(http.MethodPost, "/api/v1/integrations/adguard",
		map[string]any{"url": "https://dns.example.test", "username": "reader", "password": "x", "revision": opened["revision"]}); w.Code != http.StatusOK {
		t.Fatalf("save connection: %d %s", w.Code, w.Body)
	}
	// A "turn history on" form opened before the connection was saved did not
	// show this server: it is refused and nothing is turned on.
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", on); w.Code != http.StatusConflict {
		t.Fatalf("first enable from before the connection was saved: %d %s", w.Code, w.Body)
	}
	current := adguardRevision(h)
	w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", map[string]any{"enabled": true, "interval_s": 3600, "revision": current})
	if w.Code != http.StatusOK || h.json(w)["changed"] != true {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	// A form still holding the revision it was opened with cannot change the schedule again.
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", map[string]any{"enabled": true, "interval_s": 900, "revision": current}); w.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body)
	}
	if view := h.json(h.do(http.MethodGet, "/api/v1/integrations/adguard/history", nil)); view["interval_s"] != float64(3600) || view["revision"] != float64(current+1) || view["enabled"] != true {
		t.Fatalf("after a stale change: %v", view)
	}
	if reads.Load() != 0 {
		t.Fatal("AdGuard Home was contacted without the poller running")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.srv.AdGuardHistory.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	var points []any
	for time.Now().Before(deadline) {
		view = h.json(h.do(http.MethodGet, "/api/v1/integrations/adguard/history?range=24h", nil))
		if points, _ = view["points"].([]any); len(points) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if len(points) != 1 || view["last_outcome"] != "ok" {
		t.Fatalf("after a poll: %v", view)
	}
	point := points[0].(map[string]any)
	if point["hour"] != float64(hour*1000) || point["queries"] != float64(40) || point["blocked"] != float64(4) {
		t.Fatalf("point=%v", point)
	}
	if n := spy.calls.Load(); n != 0 {
		t.Fatalf("AdGuard Home history made %d Fleet call(s)", n)
	}

	before := reads.Load()
	seedAccount(t, h, "viewer", store.RoleViewer)
	loginAs(t, h, "viewer")
	if w := h.do(http.MethodGet, "/api/v1/integrations/adguard/history?range=90d", nil); w.Code != http.StatusOK {
		t.Fatalf("viewer read: %d", w.Code)
	}
	if w := h.do(http.MethodGet, "/api/v1/integrations/adguard/history?range=1y", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown range: %d", w.Code)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", map[string]any{"enabled": false, "interval_s": 3600, "revision": 1}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer changed the schedule: %d", w.Code)
	}
	if reads.Load() != before {
		t.Fatal("reading history contacted AdGuard Home")
	}
}

// Turning history off answers only once a poll in progress has stopped, even
// when another owner turned it off first and this request changes nothing:
// no request of the old schedule is sent after the owner has the answer.
func TestAdGuardHistoryOffAnswersAfterThePollStopped(t *testing.T) {
	h := newHarness(t)
	h.setup()
	inRead, release := make(chan struct{}), make(chan struct{})
	var stopped atomic.Bool
	h.srv.AdGuardHistory.Read = func(context.Context, integrations.AdGuardConfig) integrations.AdGuardHistoryRead {
		close(inRead)
		<-release // a read that does not watch its context
		stopped.Store(true)
		return integrations.AdGuardHistoryRead{Outcome: integrations.HistoryUnreachable}
	}
	if w := h.do(http.MethodPost, "/api/v1/integrations/adguard",
		map[string]any{"url": "https://dns.example.test", "username": "reader", "password": "x", "revision": 0}); w.Code != http.StatusOK {
		t.Fatalf("save connection: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/adguard/history", map[string]any{"enabled": true, "interval_s": 3600, "revision": adguardRevision(h)}); w.Code != http.StatusOK {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.srv.AdGuardHistory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-inRead
	// Another owner's change lands first.
	if _, err := h.srv.Store.SQL().ExecContext(ctx, `UPDATE adguard_history_setting SET enabled=0,revision=revision+1`); err != nil {
		t.Fatal(err)
	}
	off := map[string]any{"enabled": false, "interval_s": 3600, "revision": adguardRevision(h)}
	answered := make(chan map[string]any)
	go func() { answered <- h.json(h.do(http.MethodPut, "/api/v1/integrations/adguard/history", off)) }()
	select {
	case view := <-answered:
		t.Fatalf("answered %v while the poll was still running", view)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	view := <-answered
	if view["changed"] != false || view["enabled"] != false || !stopped.Load() {
		t.Fatalf("off answer=%v poll stopped=%v", view, stopped.Load())
	}
}
