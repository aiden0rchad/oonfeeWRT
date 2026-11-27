package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

const wgTestKey = "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA="

func wgSnapshot(dev *store.Device, at time.Time, handshakeAgo time.Duration) collector.Snapshot {
	stamp := at.Add(-handshakeAgo).Unix() * 1000
	rx, tx := int64(1000), int64(2000)
	return collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: at, WireGuard: &collector.WireGuardRead{
		State: collector.WireGuardPeers,
		Interfaces: []integrations.WireGuardInterface{{Name: "wg0", Peers: []integrations.WireGuardPeer{{
			PublicKey: wgTestKey, LastHandshake: &stamp, HandshakeState: "observed", RXBytes: &rx, TXBytes: &tx}}}},
	}}
}

func wgEvents(t *testing.T, d *Daemon) []string {
	t.Helper()
	rows, err := d.Store.SQL().Query(`SELECT event FROM events WHERE event LIKE 'wireguard.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// The report says "not read" until a poll carries the reads, then the read
// with each peer judged; a failed poll makes it unavailable rather than
// showing the last peers as current. Handshake events are written only while
// the device has an enabled stale-handshake rule and the peer a threshold,
// and only for a change seen between two judged reads: never on the first,
// never because of an unavailable read in between, and a rule turned off
// forgets every state.
func TestWireGuardReportAndHandshakeEventsFollowTheRule(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	dev := seedAP(t, d, "02:00:00:00:33:01", "wg-router", "192.0.2.33", capability.Present)
	report := func() string {
		t.Helper()
		res, err := d.WireGuardPeersReport(ctx, dev.ID)
		if err != nil {
			t.Fatal(err)
		}
		return res.State
	}
	if got := report(); got != "not_read" {
		t.Fatalf("before any read: %s", got)
	}
	// A first attempt that fails is unavailable, not "not read yet".
	d.recordWireGuard(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: time.Now().Add(-5 * time.Minute), Err: errors.New("timeout")})
	if got := report(); got != "unavailable" {
		t.Fatalf("after a failed first poll: %s", got)
	}
	now := time.Now()
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-4*time.Minute), time.Hour))
	res, err := d.WireGuardPeersReport(ctx, dev.ID)
	if err != nil || res.State != "peers" || res.RuleActive || res.Interfaces[0].Peers[0].Judgement != "off" {
		t.Fatalf("first read: %+v %v", res, err)
	}

	owner, err := d.Store.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	fifteen := 15
	if _, _, err := d.Store.SetWireGuardPeerSetting(ctx, store.AccountActor{AdminID: owner.ID, Username: owner.Username},
		dev.ID, dev.MAC, store.WireGuardPeerKey{Interface: "wg0", PublicKey: wgTestKey}, 0, &fifteen); err != nil {
		t.Fatal(err)
	}
	// Stale, then fresh, with no rule: nothing is written.
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-3*time.Minute), time.Hour))
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-170*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 0 {
		t.Fatalf("events without a rule: %v", got)
	}
	state, err := d.Store.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rule := alerts.RuleRecord{Rule: alerts.Rule{Config: alerts.Config{Name: "wg", DeviceID: dev.ID, Condition: alerts.WireGuardStale,
		HoldSeconds: 300, CooldownSeconds: 3600, Enabled: true, Urgency: alerts.UrgencyWarning}, Category: alerts.CategoryDevice, ID: 1, State: "unknown"},
		TargetIdentity: dev.MAC}
	state.Rules, state.NextRuleID = append(state.Rules, rule), 1
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	// Fresh (the baseline, silent), unavailable (changes nothing), stale
	// (one event), fresh (one event).
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-160*time.Second), time.Minute))
	unavailable := wgSnapshot(dev, now.Add(-150*time.Second), 0)
	unavailable.WireGuard = &collector.WireGuardRead{State: collector.WireGuardUnavailable, Reason: collector.WireGuardAccessReason, Cause: collector.CausePermission}
	d.recordWireGuard(ctx, unavailable)
	if got := wgEvents(t, d); len(got) != 0 {
		t.Fatalf("events from a baseline or an unavailable read: %v", got)
	}
	if res, _ := d.WireGuardPeersReport(ctx, dev.ID); res.State != "unavailable" || res.Reason[0] != 'T' || len(res.Interfaces) != 0 || !res.RuleActive {
		t.Fatalf("unavailable read: %+v", res)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-140*time.Second), time.Hour))
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-130*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 2 || got[0] != wireGuardStaleEvent || got[1] != wireGuardResumedEvent {
		t.Fatalf("events = %v", got)
	}
	// A threshold change judges the same handshake against a new limit: the
	// peer's state re-seeds silently, it is not a handshake event.
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-125*time.Second), 10*time.Minute)) // within 15 min
	five := 5
	if _, _, err := d.Store.SetWireGuardPeerSetting(ctx, store.AccountActor{AdminID: owner.ID, Username: owner.Username},
		dev.ID, dev.MAC, store.WireGuardPeerKey{Interface: "wg0", PublicKey: wgTestKey}, 1, &five); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-124*time.Second), 10*time.Minute)) // past 5 min, same handshake
	if got := wgEvents(t, d); len(got) != 2 {
		t.Fatalf("a threshold edit wrote a handshake event: %v", got)
	}
	// The rule off forgets the state: turning it on again starts silently.
	state.Rules[0].Enabled = false
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-120*time.Second), time.Hour))
	state.Rules[0].Enabled = true
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-110*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 2 {
		t.Fatalf("events after the rule was off: %v", got)
	}
	// Disabled and enabled again through the alert manager between two
	// reads, with no read while it was off: the old baseline is not reused.
	if _, err := d.routes(); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-100*time.Second), time.Minute)) // baseline: fresh
	for _, on := range []bool{false, true} {
		if _, err := d.api.Alerts.SetRuleEnabled(ctx, 1, on); err != nil {
			t.Fatal(err)
		}
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-90*time.Second), time.Hour))
	if got := wgEvents(t, d); len(got) != 2 {
		t.Fatalf("a re-enabled rule reused its old baseline: %v", got)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-80*time.Second), time.Minute))
	if got := wgEvents(t, d); len(got) != 3 || got[2] != wireGuardResumedEvent {
		t.Fatalf("after a re-enable the next change is an event again: %v", got)
	}
	// The judgement and its events are written under the alert manager's
	// lock: while a rule change holds it, a read's events wait.
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = d.api.Alerts.WithRules(ctx, func([]alerts.RuleRecord) error { close(held); <-release; return nil })
	}()
	<-held
	done := make(chan struct{})
	go func() { d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-75*time.Second), time.Hour)); close(done) }()
	select {
	case <-done:
		t.Fatal("a read was judged while a rule change held the alert manager")
	case <-time.After(100 * time.Millisecond):
	}
	if got := wgEvents(t, d); len(got) != 3 {
		t.Fatalf("an event was written while a rule change held the alert manager: %v", got)
	}
	close(release)
	<-done
	if got := wgEvents(t, d); len(got) != 4 || got[3] != wireGuardStaleEvent {
		t.Fatalf("events once the lock was released: %v", got)
	}
	// A rule saved for another device's MAC (a removed device whose ID was
	// reused) opts nothing in: no rule is active and no event is written.
	state, err = d.Store.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Rules[0].TargetIdentity = "02:00:00:00:99:99"
	if err := d.Store.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-70*time.Second), time.Minute))
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-65*time.Second), time.Hour))
	if res, _ := d.WireGuardPeersReport(ctx, dev.ID); res.RuleActive {
		t.Fatal("a rule saved for another device's MAC is reported active")
	}
	if got := wgEvents(t, d); len(got) != 4 {
		t.Fatalf("a rule saved for another device wrote events: %v", got)
	}

	failed := collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: now.Add(-time.Minute), Err: errors.New("unreachable")}
	d.recordWireGuard(ctx, failed)
	if got := report(); got != "unavailable" {
		t.Fatalf("after a failed poll: %s", got)
	}
	// A poll the controller could not make is not blamed on the router.
	notMade := collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: now.Add(-50 * time.Second), Err: collector.NotAsked(errors.New("no session"))}
	d.recordWireGuard(ctx, notMade)
	if res, err := d.WireGuardPeersReport(ctx, dev.ID); err != nil || res.State != "unavailable" || !strings.Contains(res.Reason, "controller could not make") {
		t.Fatalf("after a poll not made: %+v, %v", res, err)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-30*time.Second), time.Minute))
	if got := report(); got != "peers" {
		t.Fatalf("after a good read: %s", got)
	}
	// An answered batch with a required answer refused is not "did not answer".
	d.wireGuard.mu.Lock()
	d.wireGuard.byID[dev.ID].pollFailedAt, d.wireGuard.byID[dev.ID].failure = now.Add(-20*time.Second), collector.PollAnswered
	d.wireGuard.mu.Unlock()
	if res, _ := d.WireGuardPeersReport(ctx, dev.ID); res.State != "unavailable" || strings.Contains(res.Reason, "did not answer") || !strings.Contains(res.Reason, "answered the last poll") {
		t.Fatalf("after an answered but unusable poll: %+v", res)
	}
	// A read from another router under this ID (removed, ID reused before
	// the old read was forgotten) is never shown as this device's peers.
	other := wgSnapshot(dev, now.Add(-10*time.Second), time.Minute)
	other.MAC = "02:00:00:00:99:99"
	d.recordWireGuard(ctx, other)
	if got := report(); got != "not_read" {
		t.Fatalf("another router's read shown under this ID: %s", got)
	}
	d.recordWireGuard(ctx, wgSnapshot(dev, now.Add(-5*time.Second), time.Minute))
	if got := report(); got != "peers" {
		t.Fatalf("this router's read after the other's: %s", got)
	}
	d.wireGuard.forget(dev.ID)
	if got := report(); got != "not_read" {
		t.Fatalf("after an access refresh: %s", got)
	}
}

// The live helper check makes no router call when this controller runs no
// collector (controller mode), while the device is paused, or while a change
// holds it (quiesced).
func TestWireGuardLiveCheckMakesNoCallWithoutPolling(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	d := openDaemon(t)
	if d.collectorRef() != nil {
		t.Fatal("test daemon unexpectedly runs a collector")
	}
	dev := seedAP(t, d, "02:00:00:00:33:02", "wg-live", strings.TrimPrefix(srv.URL, "http://"), capability.Present)
	res, err := d.ReadWireGuard(context.Background(), dev.ID)
	if err != nil || res.State != "unavailable" || calls.Load() != 0 {
		t.Fatalf("controller mode: %+v, %v, %d router calls", res, err, calls.Load())
	}
	// A registered collector that is never started: no poll of its own.
	fleet := collector.New(d.sink(), collector.Options{Log: quietLogger()})
	fleet.Add(d.target(dev))
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()
	release := fleet.Quiesce(dev.ID)
	res, err = d.ReadWireGuard(context.Background(), dev.ID)
	release()
	if err != nil || res.State != "unavailable" || calls.Load() != 0 {
		t.Fatalf("quiesced: %+v, %v, %d router calls", res, err, calls.Load())
	}
	at := time.Now().Unix()
	if _, err := d.Store.SetDevicePaused(context.Background(), dev.ID, &at); err != nil {
		t.Fatal(err)
	}
	res, err = d.ReadWireGuard(context.Background(), dev.ID)
	if err != nil || res.State != "unavailable" || calls.Load() != 0 {
		t.Fatalf("paused: %+v, %v, %d router calls", res, err, calls.Load())
	}
}

// A pause that commits while a live check's router call is in flight waits
// for that call to finish, and no call starts after it commits.
func TestWireGuardLiveCheckAndPauseAreOrdered(t *testing.T) {
	var calls atomic.Int32
	entered, unblock := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		select {
		case entered <- struct{}{}:
			<-unblock
		default:
		}
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	var once sync.Once
	free := func() { once.Do(func() { close(unblock) }) }
	defer free() // before srv.Close, which waits for the held handler
	d := openDaemon(t)
	dev := seedAP(t, d, "02:00:00:00:33:03", "wg-live-pause", strings.TrimPrefix(srv.URL, "http://"), capability.Present)
	fleet := collector.New(d.sink(), collector.Options{Log: quietLogger()})
	fleet.Add(d.target(dev))
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = d.ReadWireGuard(context.Background(), dev.ID)
	}()
	<-entered // the live check's router call is in flight
	paused := make(chan struct{})
	go func() {
		defer close(paused)
		// What the pause endpoint does around its commit.
		release := d.livePause.holdForPause(dev.ID)
		at := time.Now().Unix()
		_, err := d.Store.SetDevicePaused(context.Background(), dev.ID, &at)
		release()
		if err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-paused:
		t.Fatal("the pause committed while a live router call was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	free()
	<-done
	<-paused
	before := calls.Load()
	if res, err := d.ReadWireGuard(context.Background(), dev.ID); err != nil || res.State != "unavailable" || calls.Load() != before {
		t.Fatalf("after the pause: %+v, %v, %d new router calls", res, err, calls.Load()-before)
	}
}
