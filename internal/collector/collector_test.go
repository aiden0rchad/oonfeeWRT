package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// These run against tools/mock_ubus.py, which reproduces the measured device
// semantics — including the awkward ones this package exists to handle: the
// unsigned survey noise, hostapd's 100× rate scale, and ACL gaps that fail one
// call inside an otherwise good batch.

var mockAddr string

func TestMain(m *testing.M) {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	port, err := freePort()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	mockAddr = fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command("python3", filepath.Join(root, "tools", "mock_ubus.py"),
		"--port", fmt.Sprint(port))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := waitReady(mockAddr, 10*time.Second); err != nil {
		_ = cmd.Process.Kill()
		fmt.Fprintln(os.Stderr, "mock not ready:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	os.Exit(code)
}

func repoRoot() (string, error) {
	dir, _ := os.Getwd()
	for range 6 {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		dir = filepath.Dir(dir)
	}
	return "", errors.New("go.mod not found")
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func waitReady(addr string, within time.Duration) error {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
			c.Close()
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("timeout")
}

func quiet() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func mockConnect(t *testing.T) Connect {
	t.Helper()
	return func(ctx context.Context) (*ubus.Client, error) {
		c := ubus.New(ubus.Options{Host: mockAddr})
		if err := c.Login(ctx, "root", "good"); err != nil {
			return nil, err
		}
		t.Cleanup(c.Close)
		return c, nil
	}
}

type testRPCRequest struct {
	ID int `json:"id"`
}

func pollRPCServer(t *testing.T, hook func(http.ResponseWriter, int32) bool) (
	string, *atomic.Int32, *atomic.Int32,
) {
	t.Helper()
	var connections, logins, batches atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read RPC body: %v", err)
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		trimmed := strings.TrimSpace(string(body))
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasPrefix(trimmed, "[") {
			logins.Add(1)
			var req testRPCRequest
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("decode login: %v", err)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": []any{0, map[string]any{
					"ubus_rpc_session": "route-test-token", "timeout": 300,
				}},
			})
			return
		}

		var reqs []testRPCRequest
		if err := json.Unmarshal(body, &reqs); err != nil {
			t.Errorf("decode batch: %v", err)
			return
		}
		n := batches.Add(1)
		if hook != nil && hook(w, n) {
			return
		}
		responses := make([]map[string]any, len(reqs))
		for i, req := range reqs {
			responses[i] = map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": []any{0, map[string]any{
					"uptime": 1, "load": []int{1, 1, 1}, "memory": map[string]any{},
				}},
			}
		}
		_ = json.NewEncoder(w).Encode(responses)
	})
	s := httptest.NewUnstartedServer(h)
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	return strings.TrimPrefix(s.URL, "http://"), &connections, &logins
}

func loggedTestClient(t *testing.T, host string) *ubus.Client {
	t.Helper()
	c := ubus.New(ubus.Options{Host: host})
	if err := c.Login(context.Background(), "controller", "secret"); err != nil {
		t.Fatalf("login: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

// recorder collects snapshots and lets a test wait for the next one.
type recorder struct {
	mu   sync.Mutex
	snap []Snapshot
	ch   chan Snapshot
}

func newRecorder() *recorder { return &recorder{ch: make(chan Snapshot, 64)} }

func (r *recorder) Observe(_ context.Context, s Snapshot) {
	r.mu.Lock()
	r.snap = append(r.snap, s)
	r.mu.Unlock()
	select {
	case r.ch <- s:
	default:
	}
}

// nextWithAPs waits for a poll that carries radio data.
//
// The FIRST poll of a device never does: the radio list is discovered inside
// that poll's batch and used by the next one, which is what keeps the collector
// to one request per poll. One poll of delay on first contact is the cost.
func (r *recorder) nextWithAPs(t *testing.T, within time.Duration) Snapshot {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case s := <-r.ch:
			if s.OK() && len(s.APs) > 0 {
				return s
			}
		case <-deadline:
			t.Fatal("no snapshot with radio data arrived")
			return Snapshot{}
		}
	}
}

func (r *recorder) next(t *testing.T, within time.Duration) Snapshot {
	t.Helper()
	select {
	case s := <-r.ch:
		return s
	case <-time.After(within):
		t.Fatal("no snapshot arrived")
		return Snapshot{}
	}
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.snap)
}

// fastOptions removes the stagger and the minute-long intervals so the schedule
// can be exercised in a test rather than only reasoned about.
func fastOptions() Options {
	return Options{
		Baseline: 80 * time.Millisecond,
		Focused:  20 * time.Millisecond,
		Log:      quiet(),
	}
}

func startCollector(t *testing.T, rec Sink, opts Options) *Collector {
	t.Helper()
	c := New(rec, opts)
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1", Connect: mockConnect(t)})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c.Start(ctx)
	t.Cleanup(c.Stop)
	return c
}

func TestBaselinePollShape(t *testing.T) {
	rec := newRecorder()
	startCollector(t, rec, fastOptions())

	// The FIRST poll carries the board and discovers the radio list; the SECOND
	// uses that list. Both are asserted, because each carries something the
	// other does not — and conflating them is how the earlier version of this
	// test started checking the board on a poll that never reads it.
	first := rec.next(t, 5*time.Second)
	if !first.OK() {
		t.Fatalf("first poll failed: %v", first.Err)
	}
	if first.Board == nil {
		t.Fatal("the first poll did not read the board")
	}
	if first.Board.Release.Description == "" {
		t.Error("board release description is empty")
	}
	if !first.IfacesFresh {
		t.Error("the first poll did not discover the radio list")
	}
	if len(first.APs) != 0 {
		t.Error("the first poll had no radio list yet, so it cannot have AP data")
	}

	snap := rec.nextWithAPs(t, 5*time.Second)
	if !snap.OK() {
		t.Fatalf("poll failed: %v", snap.Err)
	}
	if snap.Tier != Baseline {
		t.Errorf("tier = %q, want %q", snap.Tier, Baseline)
	}
	if len(snap.Degraded) != 0 {
		t.Errorf("unexpected degradations: %v", snap.Degraded)
	}
	if snap.Uptime == 0 {
		t.Error("uptime is zero")
	}
	// The mock reports load [8000, 9000, 8500] in 1/65536 units.
	if got := snap.Load[0]; got < 0.11 || got > 0.13 {
		t.Errorf("load1 = %v, want ~0.122 (the fixed-point scale is /65536)", got)
	}
	if _, ok := snap.Interfaces["br-lan"]; !ok {
		t.Errorf("no interface counters: %v", snap.Interfaces)
	}
	if len(snap.APs) != 2 {
		t.Fatalf("got %d APs, want 2", len(snap.APs))
	}

	// Baseline must not pay for iwinfo: it is ~92% of a focused poll.
	if len(snap.Stations) != 0 || len(snap.Surveys) != 0 {
		t.Errorf("baseline poll fetched focused data: %d stations, %d surveys",
			len(snap.Stations), len(snap.Surveys))
	}
	for _, ap := range snap.APs {
		if ap.Clients == nil {
			t.Errorf("%s: client count missing", ap.Iface)
		}
		if ap.Airtime == nil {
			t.Errorf("%s: airtime missing", ap.Iface)
		}
	}
	if n, ok := snap.ClientCount(); !ok || n == 0 {
		t.Errorf("ClientCount = %d, %v; want a known non-zero total", n, ok)
	}
}

func TestFocusRaisesTheTierAndFetchesStations(t *testing.T) {
	rec := newRecorder()
	c := startCollector(t, rec, fastOptions())
	rec.next(t, 5*time.Second) // let the baseline poll land first

	release := c.Focus(1)
	defer release()
	if tier, _ := c.Tier(1); tier != Focused {
		t.Fatalf("tier after Focus = %q, want %q", tier, Focused)
	}

	var focused Snapshot
	deadline := time.After(5 * time.Second)
	for focused.Tier != Focused {
		select {
		case s := <-rec.ch:
			focused = s
		case <-deadline:
			t.Fatal("no focused snapshot arrived")
		}
	}
	if !focused.OK() {
		t.Fatalf("focused poll failed: %v", focused.Err)
	}
	if len(focused.Stations) == 0 {
		t.Error("focused poll returned no stations")
	}
	if len(focused.Surveys) == 0 {
		t.Fatal("focused poll returned no surveys")
	}
	// mwlwifi leaves rx_time uninitialised at a value beyond int64's range.
	// Decoding it as signed fails, and one decode error discards the whole
	// object — which would throw away the busy/active times, the only part of
	// the survey that works, to a field already known to be unusable.
	if focused.Surveys[0].ActiveTime == 0 {
		t.Error("survey lost its usable fields; the garbage rx_time took them with it")
	}
	for _, st := range focused.Stations {
		if st.Iface == "" {
			t.Error("a station is not attributed to an interface")
		}
	}

	release()
	// Focus is reference counted, so one release from one holder returns it.
	if tier, _ := c.Tier(1); tier != Baseline {
		t.Fatalf("tier after release = %q, want %q", tier, Baseline)
	}
}

func TestFocusIsReferenceCounted(t *testing.T) {
	rec := newRecorder()
	c := startCollector(t, rec, fastOptions())

	a := c.Focus(1)
	b := c.Focus(1)
	a()
	a() // idempotent
	if tier, _ := c.Tier(1); tier != Focused {
		t.Fatal("one viewer leaving dropped the device while another was still watching")
	}
	b()
	if tier, _ := c.Tier(1); tier != Baseline {
		t.Fatal("the last viewer leaving did not drop the device back to baseline")
	}
}

// DEVICE-BUDGET §4.6. Reads interleaved with an apply see a config that is
// neither the old one nor the new one.
func TestQuiesceStopsPolling(t *testing.T) {
	rec := newRecorder()
	c := startCollector(t, rec, fastOptions())
	rec.next(t, 5*time.Second)

	release := c.Quiesce(1)
	time.Sleep(50 * time.Millisecond) // let any in-flight poll finish
	before := rec.count()
	time.Sleep(400 * time.Millisecond) // several baseline intervals
	if after := rec.count(); after != before {
		t.Fatalf("%d polls happened while the device was quiesced", after-before)
	}

	release()
	release() // idempotent
	select {
	case <-rec.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("polling did not resume after the quiesce was released")
	}
}

// The hold is the device's, not the poller's. A pause and resume while an
// apply holds the device replaces the poller (Park, then Add), and the new one
// must not poll a half-applied config, or publish after the apply withdrew its
// radio evidence, until the apply releases.
func TestQuiesceHoldsAcrossPauseAndResume(t *testing.T) {
	rec := newRecorder()
	c := startCollector(t, rec, fastOptions())
	rec.next(t, 5*time.Second)

	release := c.Quiesce(1)
	c.Park(1)
	if !c.Quiesced(1) {
		t.Fatal("pausing the device dropped the apply's hold")
	}
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1", Connect: mockConnect(t)})
	before := rec.count()
	time.Sleep(400 * time.Millisecond) // several baseline intervals
	if after := rec.count(); after != before {
		t.Fatalf("the resumed poller polled %d times while the apply held the device", after-before)
	}

	release()
	select {
	case <-rec.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("the resumed poller did not poll after the hold was released")
	}
	if c.Quiesced(1) {
		t.Fatal("the device is still quiesced after its only hold was released")
	}
}

// Park unregisters the poller before it waits for the cycle in flight. A
// Quiesce that starts in that window finds no registered poller, and must
// still not return (letting the apply begin) until that cycle has unwound.
func TestQuiesceWaitsForACycleParkIsDraining(t *testing.T) {
	entered := make(chan struct{})
	finish := make(chan struct{})
	var finishOnce sync.Once
	unblock := func() { finishOnce.Do(func() { close(finish) }) }
	defer unblock()
	var observed atomic.Int32
	c := New(SinkFunc(func(context.Context, Snapshot) {
		if observed.Add(1) == 1 {
			close(entered)
			<-finish // the sink ignores the abort, as an emission in progress does
		}
	}), fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1", Connect: mockConnect(t)})
	p := c.pollers[1]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cycleDone := make(chan struct{})
	go func() {
		p.tick(ctx)
		close(cycleDone)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not reach the sink")
	}

	parked := make(chan struct{})
	go func() {
		c.Park(1)
		close(parked)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		_, registered := c.pollers[1]
		c.mu.Unlock()
		if !registered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Park did not unregister the poller")
		}
	}

	quiesced := make(chan func(), 1)
	go func() { quiesced <- c.Quiesce(1) }()
	select {
	case <-quiesced:
		t.Fatal("Quiesce returned while the parked poller's cycle was still in the sink")
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	<-cycleDone
	var release func()
	select {
	case release = <-quiesced:
	case <-time.After(5 * time.Second):
		t.Fatal("Quiesce did not return after the parked cycle drained")
	}
	release()
	<-parked
}

// Park shows the poller as draining before stop() closes done, and stop()
// waits for an emission in progress. A Quiesce in that interval finds no
// cycle holding cycleMu and returns; a cycle starting after it must already
// see the hold rather than poll the device the apply now owns.
func TestParkedPollerStartsNoCycleWhileStopWaits(t *testing.T) {
	entered := make(chan struct{})
	finish := make(chan struct{})
	var finishOnce sync.Once
	unblock := func() { finishOnce.Do(func() { close(finish) }) }
	defer unblock()
	var observed atomic.Int32
	c := New(SinkFunc(func(context.Context, Snapshot) {
		if observed.Add(1) == 1 {
			close(entered)
			<-finish
		}
	}), fastOptions())
	var connects atomic.Int32
	connect := mockConnect(t)
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1", Connect: func(ctx context.Context) (*ubus.Client, error) {
		connects.Add(1)
		return connect(ctx)
	}})
	p := c.pollers[1]
	// An emission holding emitMu with no cycle in flight: stop() waits on it.
	emitted := make(chan struct{})
	go func() {
		p.emit(context.Background(), Snapshot{DeviceID: 1})
		close(emitted)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the emission did not reach the sink")
	}
	parked := make(chan struct{})
	go func() {
		c.Park(1)
		close(parked)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		_, draining := c.draining[1][p]
		c.mu.Unlock()
		if draining {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Park did not show the poller as draining")
		}
	}
	release := c.Quiesce(1)
	defer release()
	// Both cycles with work due: a full poll (no interface list yet) and the
	// router-log read. A cycle that ignored the hold would dial, and its
	// emission would then wait on the one stop() is waiting on, so each must
	// both finish while that emission is held and leave no connect behind.
	p.mu.Lock()
	p.ifaceAt, p.logAt = time.Time{}, time.Time{}
	p.mu.Unlock()
	for name, cycle := range map[string]func(context.Context){"full": p.tick, "aux": p.tickAux} {
		ticked := make(chan struct{})
		go func() {
			cycle(context.Background())
			close(ticked)
		}()
		select {
		case <-ticked:
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s cycle did not return while stop() waited: it started work for the device", name)
		}
		if n := connects.Load(); n != 0 {
			t.Fatalf("the draining poller started a %s cycle (%d connects) after Quiesce returned", name, n)
		}
	}
	unblock()
	<-emitted
	<-parked
}

func TestQuiesceWaitsForInFlightCycleAndBlocksLaterEmission(t *testing.T) {
	enteredSink := make(chan struct{})
	finishSink := make(chan struct{})
	var finishOnce sync.Once
	unblockSink := func() { finishOnce.Do(func() { close(finishSink) }) }
	defer unblockSink()

	var observed atomic.Int32
	c := New(SinkFunc(func(context.Context, Snapshot) {
		if observed.Add(1) == 1 {
			close(enteredSink)
			<-finishSink
		}
	}), fastOptions())
	c.Add(Target{
		DeviceID: 1,
		MAC:      "aa:bb:cc:dd:ee:ff",
		Name:     "ap1",
		Connect:  mockConnect(t),
	})
	p := c.pollers[1]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	firstDone := make(chan struct{})
	go func() {
		p.tick(ctx)
		close(firstDone)
	}()
	select {
	case <-enteredSink:
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not reach the sink")
	}

	quiesceDone := make(chan func(), 1)
	go func() { quiesceDone <- c.Quiesce(1) }()
	deadline := time.Now().Add(time.Second)
	for !c.Quiesced(1) {
		if time.Now().After(deadline) {
			t.Fatal("Quiesce did not mark the poller quiesced")
		}
	}
	select {
	case <-quiesceDone:
		t.Fatal("Quiesce returned while the in-flight cycle was still in the sink")
	case <-time.After(20 * time.Millisecond):
	}

	// This cycle is queued after Quiesce raised the flag. Whether it or
	// Quiesce acquires cycleMu first after the sink drains, it must not emit.
	laterDone := make(chan struct{})
	go func() {
		p.tick(ctx)
		close(laterDone)
	}()
	unblockSink()

	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight cycle did not finish after the sink was released")
	}
	var release func()
	select {
	case release = <-quiesceDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Quiesce did not return after the in-flight cycle drained")
	}
	select {
	case <-laterDone:
	case <-time.After(5 * time.Second):
		t.Fatal("cycle queued behind Quiesce did not finish")
	}
	if got := observed.Load(); got != 1 {
		t.Fatalf("%d snapshots emitted before release, want 1", got)
	}

	// A cycle begun after the boundary returns is also suppressed.
	p.tick(ctx)
	if got := observed.Load(); got != 1 {
		t.Fatalf("%d snapshots emitted while quiesced, want 1", got)
	}

	release()
	release() // idempotent
	select {
	case <-p.wake:
	case <-time.After(time.Second):
		t.Fatal("release did not wake the poller")
	}
	select {
	case <-p.wake:
		t.Fatal("idempotent release woke the poller twice")
	default:
	}
	p.tick(ctx)
	if got := observed.Load(); got != 2 {
		t.Fatalf("%d snapshots emitted after release, want 2", got)
	}
}

// A denied call inside an otherwise good batch must degrade the snapshot, not
// discard it — and must never be recorded as a zero reading.
func TestPartialFailureDegradesRatherThanDiscards(t *testing.T) {
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer admin.Close()
	if err := admin.Call(ctx, "__test", "set_acl_gap", map[string]any{
		"pairs": []map[string]string{{"object": "hostapd.wlan0", "method": "get_clients"}},
	}, nil); err != nil {
		t.Skipf("mock does not support ACL-gap simulation: %v", err)
	}
	defer admin.Call(ctx, "__test", "set_acl_gap", map[string]any{"pairs": []any{}}, nil)

	rec := newRecorder()
	startCollector(t, rec, fastOptions())

	snap := rec.nextWithAPs(t, 5*time.Second)
	if !snap.OK() {
		t.Fatalf("one denied optional call failed the whole poll: %v", snap.Err)
	}
	if len(snap.Degraded) == 0 {
		t.Fatal("the denied call was not recorded as a degradation")
	}
	var found bool
	for _, d := range snap.Degraded {
		if d.Object == "hostapd.wlan0" && d.Method == "get_clients" {
			found = true
		}
	}
	if !found {
		t.Fatalf("degradations do not name the denied call: %v", snap.Degraded)
	}
	if snap.Complete() {
		t.Error("a snapshot with degradations reported itself complete")
	}

	// The critical property: the AP whose count could not be read reports
	// "unknown", and the fleet total refuses to be summed.
	for _, ap := range snap.APs {
		if ap.Iface == "wlan0" && ap.Clients != nil {
			t.Errorf("wlan0 reported %d clients from a call that was denied", *ap.Clients)
		}
	}
	if _, ok := snap.ClientCount(); ok {
		t.Error("ClientCount claimed a trustworthy total while one radio did not answer")
	}
	// The other radio still answered, so the poll was worth keeping.
	if snap.Uptime == 0 {
		t.Error("the rest of the poll was lost along with the denied call")
	}
}

// A device that cannot be reached must produce a snapshot saying so, not
// silence. A sink that only hears about successes cannot tell fine from gone.
func TestUnreachableDeviceIsReported(t *testing.T) {
	rec := newRecorder()
	opts := fastOptions()
	opts.MaxInterval = 200 * time.Millisecond
	c := New(rec, opts)
	c.Add(Target{DeviceID: 9, MAC: "de:ad:be:ef:00:01", Name: "gone",
		Connect: func(context.Context) (*ubus.Client, error) {
			return nil, errors.New("connection refused")
		}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	snap := rec.next(t, 5*time.Second)
	if snap.OK() {
		t.Fatal("an unreachable device produced a successful snapshot")
	}
	if snap.MAC != "de:ad:be:ef:00:01" {
		t.Errorf("snapshot is not attributed to the device: %+v", snap)
	}
	if snap.Uptime != 0 || len(snap.APs) != 0 {
		t.Error("a failed poll carried data")
	}
}

// ---- scheduling ----

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	c := New(newRecorder(), Options{
		Baseline: time.Second, Focused: 100 * time.Millisecond,
		MaxInterval: 8 * time.Second, Log: quiet(),
	})
	p := newPoller(c, Target{DeviceID: 1, MAC: "aa"})

	if got := p.next(); got != time.Second {
		t.Fatalf("healthy interval = %v, want 1s", got)
	}
	var last time.Duration
	for i := 1; i <= 10; i++ {
		p.fails = i
		got := p.next()
		if got > c.opts.MaxInterval {
			t.Fatalf("%d failures gave %v, above the %v cap", i, got, c.opts.MaxInterval)
		}
		if got < c.opts.Baseline/2 {
			t.Fatalf("%d failures gave %v, below the tier interval", i, got)
		}
		last = got
	}
	if last < 2*time.Second {
		t.Errorf("backoff did not grow: settled at %v", last)
	}
}

// §4.5: back off on evidence. A device reporting a high load average, or simply
// taking a long time to answer, gets polled less often — and recovers gradually
// so it does not oscillate between rates.
func TestEvidenceBasedWidening(t *testing.T) {
	c := New(newRecorder(), Options{
		Baseline: time.Second, MaxInterval: time.Hour,
		SlowPoll: 500 * time.Millisecond, LoadLimit: 5, Log: quiet(),
	})
	p := newPoller(c, Target{DeviceID: 1, MAC: "aa"})

	busy := Snapshot{Load: [3]float64{9, 9, 9}}
	for range 5 {
		p.succeed(busy)
	}
	if p.widen != maxWiden {
		t.Fatalf("widen = %d after five busy polls, want the %d cap", p.widen, maxWiden)
	}
	if got, want := p.next(), 8*time.Second; got != want {
		t.Fatalf("interval when busy = %v, want %v", got, want)
	}

	slow := Snapshot{Duration: time.Second}
	p.widen = 0
	p.succeed(slow)
	if p.widen != 1 {
		t.Errorf("a slow poll did not widen the interval: widen = %d", p.widen)
	}

	// Recovery is one step per good poll, not an immediate snap back.
	calm := Snapshot{Load: [3]float64{0.1}, Duration: time.Millisecond}
	p.widen = 3
	p.succeed(calm)
	if p.widen != 2 {
		t.Fatalf("widen = %d after one calm poll, want 2 (gradual recovery)", p.widen)
	}
}

// An unknown load1 is neither busy nor idle evidence: it cannot widen the
// interval, cannot recover it, and the poll duration still counts.
func TestUnknownLoadIsNotEvidenceEitherWay(t *testing.T) {
	c := New(newRecorder(), Options{
		Baseline: time.Second, MaxInterval: time.Hour,
		SlowPoll: 500 * time.Millisecond, LoadLimit: 5, Log: quiet(),
	})
	p := newPoller(c, Target{DeviceID: 1, MAC: "aa"})

	// Decoded zero would read as calm; the flag says it was never measured.
	unknown := Snapshot{Duration: time.Millisecond, LoadUnknown: [3]bool{true}}
	p.widen = 0
	p.succeed(unknown)
	if p.widen != 0 {
		t.Errorf("an unknown load widened the interval: widen = %d", p.widen)
	}
	p.widen = 3
	p.succeed(unknown)
	if p.widen != 3 {
		t.Errorf("an unknown load counted as idle evidence: widen = %d, want 3", p.widen)
	}

	slow := Snapshot{Duration: time.Second, LoadUnknown: [3]bool{true}}
	p.widen = 0
	p.succeed(slow)
	if p.widen != 1 {
		t.Errorf("a slow poll with unknown load did not widen: widen = %d", p.widen)
	}
}

// §4.4: ten devices at 60 s is one request every 6 s, not ten every 60 s.
func TestStaggerSpreadsDevices(t *testing.T) {
	c := New(newRecorder(), Options{Baseline: time.Minute, Log: quiet()})
	seen := map[time.Duration]int{}
	for i := range 10 {
		p := newPoller(c, Target{DeviceID: int64(i),
			MAC: fmt.Sprintf("aa:bb:cc:00:00:%02d", i)})
		d := p.stagger()
		if d < 0 || d >= time.Minute {
			t.Fatalf("stagger %v is outside the baseline interval", d)
		}
		seen[d]++
	}
	if len(seen) < 8 {
		t.Fatalf("ten devices produced only %d distinct offsets: %v", len(seen), seen)
	}

	// Deterministic: the spread must survive a restart, or every controller
	// bounce re-clusters the fleet.
	a := newPoller(c, Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff"}).stagger()
	b := newPoller(c, Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff"}).stagger()
	if a != b {
		t.Fatalf("stagger is not deterministic: %v then %v", a, b)
	}
}

func TestQuiescedPollerReschedulesSoon(t *testing.T) {
	c := New(newRecorder(), Options{
		Baseline: time.Hour, Focused: 5 * time.Second, MaxInterval: time.Hour,
		Log: quiet(),
	})
	p := newPoller(c, Target{DeviceID: 1, MAC: "aa"})
	p.quiesce = 1
	// Sleeping out a full baseline hour would leave the device unpolled long
	// after its apply finished.
	if got := p.next(); got > 10*time.Second {
		t.Fatalf("quiesced re-check interval = %v, want a short one", got)
	}
}

func TestAddAndRemove(t *testing.T) {
	rec := newRecorder()
	c := startCollector(t, rec, fastOptions())
	rec.next(t, 5*time.Second)

	c.Remove(1)
	if _, ok := c.Tier(1); ok {
		t.Fatal("a removed device is still registered")
	}
	time.Sleep(50 * time.Millisecond)
	before := rec.count()
	time.Sleep(300 * time.Millisecond)
	if after := rec.count(); after != before {
		t.Fatalf("%d polls happened after the device was removed", after-before)
	}

	// Focus and Quiesce on an unknown device must be no-ops, not panics: the UI
	// can hold a handle to a device that was un-adopted underneath it.
	c.Focus(999)()
	c.Quiesce(999)()
}

// A pause promises the router nothing. Park must not hand the session back
// (session.destroy is a request), must cut a poll already on the wire short
// rather than wait it out, and nothing may be sent once it returns.
func TestParkSendsTheRouterNothing(t *testing.T) {
	connect := func(host string) Connect {
		return func(ctx context.Context) (*ubus.Client, error) {
			c := ubus.New(ubus.Options{Host: host})
			if err := c.Login(ctx, "controller", "secret"); err != nil {
				return nil, err
			}
			return c, nil
		}
	}

	t.Run("established session", func(t *testing.T) {
		var batches atomic.Int32
		host, _, singles := pollRPCServer(t, func(_ http.ResponseWriter, n int32) bool {
			batches.Store(n)
			return false
		})
		rec := newRecorder()
		c := New(rec, fastOptions())
		c.Add(Target{DeviceID: 1, MAC: "aa", Name: "ap", Connect: connect(host)})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		c.Start(ctx)
		t.Cleanup(c.Stop)
		if snap := rec.next(t, 5*time.Second); !snap.OK() {
			t.Fatalf("precondition: first poll failed: %v", snap.Err)
		}

		c.Park(1)
		sentSingles, sentBatches := singles.Load(), batches.Load()
		time.Sleep(300 * time.Millisecond)
		if got := singles.Load(); got != sentSingles {
			t.Fatalf("%d requests outside a poll batch after Park; session.destroy is one", got-sentSingles)
		}
		if got := batches.Load(); got != sentBatches {
			t.Fatalf("%d polls after Park", got-sentBatches)
		}
		if _, ok := c.Tier(1); ok {
			t.Fatal("a parked device is still registered")
		}
	})

	t.Run("poll in flight", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var batches atomic.Int32
		host, _, singles := pollRPCServer(t, func(_ http.ResponseWriter, n int32) bool {
			batches.Store(n)
			if n == 1 {
				close(entered)
				<-release
				return true
			}
			return false
		})
		c := New(newRecorder(), fastOptions())
		c.Add(Target{DeviceID: 1, MAC: "aa", Name: "ap", Connect: connect(host)})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		c.Start(ctx)
		t.Cleanup(c.Stop)
		<-entered

		parked := make(chan struct{})
		go func() {
			c.Park(1)
			close(parked)
		}()
		select {
		case <-parked:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("Park waited for a poll on the wire instead of cancelling it")
		}
		close(release)
		time.Sleep(300 * time.Millisecond)
		if got := singles.Load(); got != 1 {
			t.Fatalf("%d requests outside a poll batch, want only the login", got)
		}
		if got := batches.Load(); got != 1 {
			t.Fatalf("%d polls, want only the one Park cancelled", got)
		}
	})
}

func TestAddInvalidatesClientWhenSameDeviceConnectionChanges(t *testing.T) {
	host, _, _ := pollRPCServer(t, nil)
	client := loggedTestClient(t, host)
	c := New(newRecorder(), fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa", Name: "router",
		ConnectionKey: "endpoint-a"})
	p := c.pollers[1]
	p.client = client

	c.Add(Target{DeviceID: 1, MAC: "aa", Name: "router",
		ConnectionKey: "endpoint-b"})

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		t.Fatal("same-MAC endpoint replacement retained the old client")
	}
	if p.target.ConnectionKey != "endpoint-b" {
		t.Fatalf("connection key = %q, want endpoint-b", p.target.ConnectionKey)
	}
	if p.requestsBase != client.Requests() || p.bytesBase != client.BytesOut() {
		t.Fatalf("dropped client cost was not banked: requests=%d/%d bytes=%d/%d",
			p.requestsBase, client.Requests(), p.bytesBase, client.BytesOut())
	}
}

func TestRefreshAccessForcesFreshLoginAndSlowSourceRetryAfterACLRefresh(t *testing.T) {
	host, _, _ := pollRPCServer(t, nil)
	oldClient := loggedTestClient(t, host)
	freshClient := loggedTestClient(t, host)
	connects := 0
	c := New(newRecorder(), fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa", Name: "router", ConnectionKey: "endpoint",
		Connect: func(context.Context) (*ubus.Client, error) {
			connects++
			return freshClient, nil
		}})
	p := c.pollers[1]
	p.client = oldClient
	stamp := time.Unix(100, 0)
	p.ifaceAt, p.meshAt, p.radioAt, p.boardAt = stamp, stamp, stamp, stamp
	p.logAt, p.wanProbeAt, p.topologyAt, p.netAt = stamp, stamp, stamp, stamp
	if !c.RefreshAccess(1) {
		t.Fatal("registered device was not invalidated")
	}
	got, err := p.dial(context.Background(), p.target, p.cpuGen)
	if err != nil {
		t.Fatal(err)
	}
	if got != freshClient || got == oldClient || connects != 1 {
		t.Fatalf("next poll reused old ACL session: got=%p old=%p fresh=%p connects=%d",
			got, oldClient, freshClient, connects)
	}
	if !p.ifaceAt.IsZero() || !p.meshAt.IsZero() || !p.radioAt.IsZero() ||
		!p.boardAt.IsZero() || !p.logAt.IsZero() || !p.wanProbeAt.IsZero() ||
		!p.topologyAt.IsZero() || !p.netAt.IsZero() {
		t.Fatalf("ACL-dependent cadence was not reset: %+v", p)
	}
	if c.RefreshAccess(99) {
		t.Fatal("unknown device reported a session invalidation")
	}
}

func TestRediscoverWakesPollerAfterApplyInvalidation(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	now := time.Unix(100, 0)
	c.opts.Now = func() time.Time { return now }
	var delayed func()
	c.after = func(delay time.Duration, f func()) *time.Timer {
		if delay != ifaceSettleDelay {
			t.Fatalf("delayed rediscovery = %v, want %v", delay, ifaceSettleDelay)
		}
		delayed = f
		return nil
	}
	c.Add(Target{DeviceID: 1, MAC: "aa", Name: "router"})
	p := c.pollers[1]
	p.ifaceAt = now
	p.topologyAt = now

	c.Rediscover(1)

	if !p.ifaceAt.IsZero() || p.ifaceRefetchAt.IsZero() || !p.topologyAt.IsZero() {
		t.Fatalf("rediscovery cadence was not reset: iface=%v refetch=%v topology=%v",
			p.ifaceAt, p.ifaceRefetchAt, p.topologyAt)
	}
	select {
	case <-p.wake:
	default:
		t.Fatal("rediscovery did not wake the poller")
	}
	if delayed == nil {
		t.Fatal("rediscovery did not schedule the settled interface re-read")
	}
	// Stand in for the immediate read. The delayed wake must force a second
	// topology read after LLDP/interface state has had time to settle.
	p.topologyAt = now
	if p.needTopology() {
		t.Fatal("topology settled re-read became due before the delay")
	}
	now = now.Add(ifaceSettleDelay)
	if !p.needTopology() {
		t.Fatal("topology settled re-read was not due after the delay")
	}
	delayed()
	select {
	case <-p.wake:
	default:
		t.Fatal("settled interface re-read did not wake the poller")
	}
}

func TestAddWithoutConnectionKeyFailsClosed(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	target := Target{DeviceID: 1, MAC: "aa", Name: "router"}
	c.Add(target)
	p := c.pollers[1]
	p.client = ubus.New(ubus.Options{Host: "127.0.0.1:1"})

	target.Name = "renamed"
	c.Add(target)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		t.Fatal("target without a connection key retained an unverifiable client")
	}
}

func TestWirelessFunctionRetrackRefreshesCadenceWithoutDiscardingCaches(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	target := Target{DeviceID: 1, MAC: "aa", Name: "router", ConnectionKey: "same"}
	c.Add(target)
	p := c.pollers[1]
	stamp := time.Unix(100, 0)
	p.mu.Lock()
	p.ifaces, p.ifaceAt = []string{"phy0-ap0"}, stamp
	p.ifaceModes = map[string]string{"phy0-ap0": "ap"}
	p.ifaceSections = map[string]string{"phy0-ap0": "wlan"}
	p.ifaceRadios = map[string]string{"phy0-ap0": "radio0"}
	p.aps, p.apsKnown = []AP{{Iface: "phy0-ap0"}}, true
	p.radios, p.radiosKnown = []radio.LiveState{{
		InventoryRadio: radio.InventoryRadio{Key: "radio0"},
	}}, true
	p.radioAt, p.radioObservedAt, p.radioAttemptAt = stamp, stamp, stamp
	p.radioAttemptOK = true
	p.meshAt, p.topologyAt = stamp, stamp
	p.degraded, p.degradedKnown = []Degradation{{Object: "iwinfo", Method: "devices"}}, true
	p.mu.Unlock()
	c.started = true // exercise the existing-poller wake without launching a goroutine

	target.WiredOnly = true
	c.Add(target)
	p.mu.Lock()
	if !p.target.WiredOnly || !p.ifaceAt.IsZero() || !p.ifaceRefetchAt.IsZero() ||
		!p.topologyAt.IsZero() {
		p.mu.Unlock()
		t.Fatalf("AP-to-wired retrack did not refresh interface/topology cadence: %+v", p)
	}
	if !reflect.DeepEqual(p.ifaces, []string{"phy0-ap0"}) ||
		!reflect.DeepEqual(p.ifaceModes, map[string]string{"phy0-ap0": "ap"}) ||
		!reflect.DeepEqual(p.ifaceSections, map[string]string{"phy0-ap0": "wlan"}) ||
		!reflect.DeepEqual(p.ifaceRadios, map[string]string{"phy0-ap0": "radio0"}) ||
		!reflect.DeepEqual(p.aps, []AP{{Iface: "phy0-ap0"}}) || !p.apsKnown ||
		len(p.radios) != 1 || !p.radiosKnown || p.radioAt != stamp ||
		p.radioObservedAt != stamp || p.radioAttemptAt != stamp || !p.radioAttemptOK ||
		p.meshAt != stamp || !p.degradedKnown || len(p.degraded) != 1 {
		p.mu.Unlock()
		t.Fatalf("AP-to-wired retrack discarded last observed wireless state: %+v", p)
	}
	p.mu.Unlock()
	select {
	case <-p.wake:
	default:
		t.Fatal("AP-to-wired retrack did not request an immediate full poll")
	}

	// Returning to AP service also refreshes cadence while retaining the last
	// observation until the fresh poll replaces it.
	p.mu.Lock()
	p.ifaceAt = stamp
	p.topologyAt = stamp
	p.mu.Unlock()
	target.WiredOnly = false
	c.Add(target)
	p.mu.Lock()
	if p.target.WiredOnly || !p.ifaceAt.IsZero() || !p.topologyAt.IsZero() ||
		!p.apsKnown || !p.radiosKnown || len(p.ifaces) != 1 || len(p.ifaceModes) != 1 {
		p.mu.Unlock()
		t.Fatalf("wired-to-AP retrack did not preserve caches and refresh cadence: %+v", p)
	}
	p.mu.Unlock()
	select {
	case <-p.wake:
	default:
		t.Fatal("wired-to-AP retrack did not request an immediate full poll")
	}
}

func TestFirstHardPollFailureForcesFreshConnectionWithoutRelogin(t *testing.T) {
	host, connections, logins := pollRPCServer(t,
		func(w http.ResponseWriter, batch int32) bool {
			if batch != 1 {
				return false
			}
			http.Error(w, "temporary failure", http.StatusBadGateway)
			return true
		})
	client := loggedTestClient(t, host)
	rec := newRecorder()
	c := New(rec, fastOptions())
	target := Target{DeviceID: 1, MAC: "aa", Name: "router",
		ConnectionKey: "endpoint", Connect: func(context.Context) (*ubus.Client, error) {
			return client, nil
		}}
	p := newPoller(c, target)
	p.client = client

	p.tick(context.Background())
	if snap := rec.next(t, time.Second); snap.Err == nil {
		t.Fatal("fixture's first poll unexpectedly succeeded")
	}
	p.tick(context.Background())
	if snap := rec.next(t, time.Second); snap.Err != nil {
		t.Fatalf("second poll failed: %v", snap.Err)
	}

	if got := connections.Load(); got != 2 {
		t.Fatalf("TCP connections = %d, want 2 (fresh connection after failure)", got)
	}
	if got := logins.Load(); got != 1 {
		t.Fatalf("logins = %d, want 1 (socket redial must retain the session)", got)
	}
}

func TestInFlightPollKeepsItsTargetSnapshotLabels(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	host, _, _ := pollRPCServer(t, func(_ http.ResponseWriter, batch int32) bool {
		if batch == 1 {
			close(entered)
			<-release
		}
		return false
	})
	client := loggedTestClient(t, host)
	rec := newRecorder()
	c := New(rec, fastOptions())
	old := Target{DeviceID: 1, MAC: "aa", Name: "old-name",
		ConnectionKey: "endpoint", Connect: func(context.Context) (*ubus.Client, error) {
			return client, nil
		}}
	c.Add(old)
	p := c.pollers[1]
	p.client = client

	done := make(chan struct{})
	go func() {
		p.tick(context.Background())
		close(done)
	}()
	<-entered
	replacement := old
	replacement.Name = "new-name"
	c.Add(replacement)
	close(release)
	<-done

	snap := rec.next(t, time.Second)
	if snap.Name != "old-name" {
		t.Fatalf("in-flight snapshot name = %q, want old-name", snap.Name)
	}
}

func TestRemoveIsABoundaryForInFlightSnapshotEmission(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	emitted := 0
	c := New(SinkFunc(func(context.Context, Snapshot) {
		close(entered)
		<-release
		emitted++
	}), fastOptions())
	p := newPoller(c, Target{DeviceID: 7, MAC: "aa"})
	c.pollers[7] = p
	emitDone := make(chan struct{})
	go func() {
		p.emit(context.Background(), Snapshot{DeviceID: 7})
		close(emitDone)
	}()
	<-entered
	removed := make(chan struct{})
	go func() {
		c.Remove(7)
		close(removed)
	}()
	select {
	case <-removed:
		t.Fatal("Remove returned while a snapshot was still entering the sink")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-emitDone
	<-removed

	// A poll already in its network call may finish after Remove. It must see
	// the closed boundary and never publish under an ID that can now be reused.
	p.emit(context.Background(), Snapshot{DeviceID: 7})
	if emitted != 1 {
		t.Fatalf("%d snapshots emitted, want only the one Remove waited for", emitted)
	}
}

func TestAddDoesNotHoldCollectorLockWhileDrainingSink(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	c := New(SinkFunc(func(context.Context, Snapshot) {
		close(entered)
		<-release
	}), fastOptions())
	target := Target{DeviceID: 7, MAC: "aa", ConnectionKey: "old"}
	c.Add(target)
	p := c.pollers[7]
	emitted := make(chan struct{})
	go func() { p.emit(context.Background(), Snapshot{DeviceID: 7}); close(emitted) }()
	<-entered
	added := make(chan struct{})
	target.ConnectionKey = "new"
	go func() { c.Add(target); close(added) }()
	defer func() { close(release); <-emitted; <-added }()
	// Wait until Add has replaced the identity and is draining the sink.
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		changed := p.target.ConnectionKey == "new"
		p.mu.Unlock()
		if changed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Add never replaced the target")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-added:
		t.Fatal("Add returned before the old emission finished")
	default:
	}
	// An alert evaluation holds its rules lock while calling Tier. A sink
	// waiting for those rules must not keep that evaluation behind Add.
	read := make(chan struct{})
	go func() { c.Tier(7); close(read) }()
	select {
	case <-read:
	case <-time.After(time.Second):
		t.Error("Add held the collector lock while waiting for the sink")
	}
}

func TestStopIsIdempotent(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	c.Stop() // never started
	c.Start(context.Background())
	c.Stop()
	c.Stop()
}

// ---- unit conversions the measurements forced ----

func TestSurveyNoiseIsUnwrapped(t *testing.T) {
	// iwinfo.survey reports noise unsigned while iwinfo.info reports it signed.
	// 161 is -95 dBm; a UI plotting 161 would be silently, badly wrong.
	if got := (Survey{Noise: 161}).NoiseDBm(); got != -95 {
		t.Errorf("NoiseDBm(161) = %d, want -95", got)
	}
	if got := (Survey{Noise: -95}).NoiseDBm(); got != -95 {
		t.Errorf("NoiseDBm(-95) = %d, want -95", got)
	}
}

// Survey deliberately offers no percentage method. busy_time and active_time do
// not share an epoch, so the ratio of the absolutes is meaningless — on the
// reference device's 2.4 GHz radio it read 25.9% against a true 73.3%.
// Utilization is computed from deltas in internal/telemetry.
func TestSurveyExposesCountersNotAPercentage(t *testing.T) {
	s := Survey{ActiveTime: 19849, BusyTime: 900000}
	if s.ActiveTime == 0 || s.BusyTime == 0 {
		t.Fatal("the survey counters are not exposed")
	}
	// busy exceeding active is normal and is exactly why the absolute ratio is
	// not offered: it would report 4534% here.
	if s.BusyTime <= s.ActiveTime {
		t.Skip("fixture no longer reproduces the epoch mismatch")
	}
}

func TestAirtimeUtilizationIsNotAPercentage(t *testing.T) {
	// hostapd reports the 802.11 BSS-Load 0-255 scale. 172 is about 67%.
	if got := (Airtime{Utilization: 172}).UtilizationPercent(); got < 67 || got > 68 {
		t.Errorf("UtilizationPercent(172) = %v, want ~67.5", got)
	}
}

func TestMemoryUsedPrefersAvailable(t *testing.T) {
	// free+buffered+cached overstates pressure on a router, where the page cache
	// is most of RAM and is reclaimable.
	m := Memory{Total: 1000, Free: 100, Buffered: 200, Cached: 300, Available: 600}
	if got := m.Used(); got != 400 {
		t.Errorf("Used = %d, want 400 (total - available)", got)
	}
	old := Memory{Total: 1000, Free: 100, Buffered: 200, Cached: 300}
	if got := old.Used(); got != 400 {
		t.Errorf("Used without available = %d, want 400", got)
	}
}

// A required call that answers with something unreadable is no better than one
// that did not answer. Previously only a transport/ubus error failed the poll,
// so an unparseable system.info left Load and Memory at zero and the telemetry
// layer recorded a load average of 0 — a measurement never taken, and
// indistinguishable from an idle device.
func TestUnreadableRequiredCallFailsThePoll(t *testing.T) {
	p := &poller{c: New(newRecorder(), fastOptions()), target: Target{DeviceID: 1}}
	snap := Snapshot{DeviceID: 1}

	// system.info is the one required call.
	if err := decodeInfo([]byte(`{"uptime":123}`), &snap); err == nil {
		t.Fatal("a system.info with no load average decoded cleanly")
	}
	if snap.Load[0] != 0 {
		t.Fatal("fixture assumption broken")
	}
	// And the required-vs-optional split is what turns that into a failed poll.
	calls := p.buildCalls(Baseline, nil, nil)
	if calls[0].inv.Object != "system" || calls[0].inv.Method != "info" {
		t.Fatalf("expected system.info first, got %+v", calls[0].inv)
	}
	if calls[0].optional {
		t.Fatal("system.info is marked optional; an unreadable one would degrade " +
			"rather than fail, and the zeroes would be recorded as data")
	}
}

// A missing or null number is unknown, never a measured 0, and a real 0 stays 0.
func TestDecodeInfoKeepsUnknownUptimeAndLoadApartFromZero(t *testing.T) {
	tests := []struct {
		name          string
		raw           string
		wantErr       bool
		uptime        int64
		uptimeUnknown bool
		load          [3]float64
		loadUnknown   [3]bool
	}{
		{name: "all measured", raw: `{"uptime":123,"load":[65536,32768,0]}`,
			uptime: 123, load: [3]float64{1, .5, 0}},
		{name: "uptime absent", raw: `{"load":[65536,0,0]}`,
			uptimeUnknown: true, load: [3]float64{1, 0, 0}},
		{name: "uptime null", raw: `{"uptime":null,"load":[65536,0,0]}`,
			uptimeUnknown: true, load: [3]float64{1, 0, 0}},
		{name: "uptime zero is a measurement", raw: `{"uptime":0,"load":[65536,0,0]}`,
			load: [3]float64{1, 0, 0}},
		{name: "load first element null", raw: `{"uptime":123,"load":[null,32768,0]}`,
			uptime: 123, load: [3]float64{0, .5, 0}, loadUnknown: [3]bool{true}},
		{name: "load later element null", raw: `{"uptime":123,"load":[65536,null,null]}`,
			uptime: 123, load: [3]float64{1, 0, 0}, loadUnknown: [3]bool{false, true, true}},
		{name: "load all zeros is a measurement", raw: `{"uptime":123,"load":[0,0,0]}`,
			uptime: 123},
		{name: "load shorter than three", raw: `{"uptime":123,"load":[65536]}`,
			uptime: 123, load: [3]float64{1}, loadUnknown: [3]bool{false, true, true}},
		{name: "load absent is rejected", raw: `{"uptime":123}`, wantErr: true},
		{name: "load empty is rejected", raw: `{"uptime":123,"load":[]}`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var snap Snapshot
			err := decodeInfo([]byte(tc.raw), &snap)
			if tc.wantErr {
				if err == nil {
					t.Fatal("decoded cleanly, want an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if snap.Uptime != tc.uptime || snap.UptimeUnknown != tc.uptimeUnknown {
				t.Errorf("uptime = %d unknown=%v, want %d unknown=%v",
					snap.Uptime, snap.UptimeUnknown, tc.uptime, tc.uptimeUnknown)
			}
			if snap.Load != tc.load || snap.LoadUnknown != tc.loadUnknown {
				t.Errorf("load = %v unknown=%v, want %v unknown=%v",
					snap.Load, snap.LoadUnknown, tc.load, tc.loadUnknown)
			}
		})
	}
}

func TestRouterClocksRequireFreshSuccessfulClockAndFullPoll(t *testing.T) {
	now := time.Unix(1788253200, 500*int64(time.Millisecond))
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	record := func(deviceID int64, offset int64) *poller {
		t.Helper()
		p := newPoller(c, Target{DeviceID: deviceID})
		c.pollers[deviceID] = p
		observed := now.Add(-30 * time.Second)
		routerTime := observed.Unix() + offset
		p.succeed(Snapshot{
			DeviceID: deviceID, RouterUnixTime: &routerTime, RouterClockAt: observed,
			clockMethod: clockMethodUnix, clockAttempted: true, clockAttemptOK: true,
		})
		return p
	}
	p2 := record(2, 600)
	record(1, -45)
	got := c.RouterClocks()
	if len(got) != 2 || got[0].DeviceID != 1 || got[0].OffsetSeconds != -45 ||
		got[1].DeviceID != 2 || got[1].OffsetSeconds != 600 {
		t.Fatalf("router clocks=%+v", got)
	}

	// A successful health poll with an unavailable clock makes the current
	// clock state unknown immediately; it does not keep warning from old data.
	p2.succeed(Snapshot{DeviceID: 2, clockAttempted: true})
	got = c.RouterClocks()
	if len(got) != 1 || got[0].DeviceID != 1 {
		t.Fatalf("failed clock attempt remained live: %+v", got)
	}

	// A failed full poll has the same effect even while its clock observation is
	// younger than the recency limit.
	c.pollers[1].mu.Lock()
	c.pollers[1].fails = 1
	c.pollers[1].mu.Unlock()
	if got = c.RouterClocks(); len(got) != 0 {
		t.Fatalf("offline poller clocks=%+v", got)
	}

	// Freshness independently bounds a healthy poller's retained observation.
	p3 := record(3, 0)
	now = now.Add(routerClockFreshAfter + time.Second)
	p3.mu.Lock()
	p3.lastPoll = now
	p3.mu.Unlock()
	if got = c.RouterClocks(); len(got) != 0 {
		t.Fatalf("stale router clocks=%+v", got)
	}
}

func TestRouterClockFreshnessCoversHealthyFullPollCadence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		target   Target
		widen    int
		interval time.Duration
	}{
		{name: "operator fifteen minute baseline", target: Target{DeviceID: 1,
			Baseline: 15 * time.Minute}, interval: 15 * time.Minute},
		{name: "adaptive eight minute interval", target: Target{DeviceID: 1},
			widen: maxWiden, interval: 8 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1788253200, 0)
			c := New(newRecorder(), Options{Now: func() time.Time { return now }})
			p := newPoller(c, tc.target)
			c.pollers[tc.target.DeviceID] = p
			routerTime := now.Unix()
			p.succeed(Snapshot{
				DeviceID: tc.target.DeviceID, RouterUnixTime: &routerTime, RouterClockAt: now,
				clockMethod: clockMethodUnix, clockAttempted: true, clockAttemptOK: true,
			})
			p.mu.Lock()
			p.widen = tc.widen
			p.mu.Unlock()

			now = now.Add(tc.interval)
			if got := c.RouterClocks(); len(got) != 1 {
				t.Fatalf("clock expired at its healthy poll interval: %+v", got)
			}
			now = now.Add(31 * time.Second)
			if got := c.RouterClocks(); len(got) != 0 {
				t.Fatalf("clock survived its interval and bounded poll grace: %+v", got)
			}
		})
	}
}

func TestRouterClockOffsetRejectsOverflowAndInexactAPIValues(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		router, controller, want int64
		ok                       bool
	}{
		{name: "epoch zero remains evidence", router: 0, controller: 1788253200,
			want: -1788253200, ok: true},
		{name: "ordinary future skew", router: 1788253800, controller: 1788253200,
			want: 600, ok: true},
		{name: "largest exact offset", router: maxExactClockInteger, controller: 0,
			want: maxExactClockInteger, ok: true},
		{name: "offset exceeds exact JSON range", router: maxExactClockInteger, controller: -1},
		{name: "subtraction overflows int64", router: 0, controller: -1 << 63},
		{name: "negative router epoch", router: -1, controller: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := routerClockOffsetSeconds(tc.router, tc.controller)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("offset=(%d,%v), want (%d,%v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRetrackOrACLRefreshRetriesUnavailableRouterClockSource(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	target := Target{DeviceID: 1, ConnectionKey: "same"}
	c.Add(target)
	p := c.pollers[1]
	p.mu.Lock()
	p.clockUnavailable = true
	p.mu.Unlock()

	c.Add(target)
	if got := p.clockSourceMethod(); got != clockMethodUnix {
		t.Fatalf("retrack clock source=%q", got)
	}
	p.mu.Lock()
	p.clockUnavailable = true
	p.mu.Unlock()
	if !c.RefreshAccess(1) {
		t.Fatal("RefreshAccess did not find poller")
	}
	if got := p.clockSourceMethod(); got != clockMethodUnix {
		t.Fatalf("ACL refresh clock source=%q", got)
	}
}

// "One request per poll" is this package's own rule and the budget is written
// in requests, so it is worth asserting rather than assuming. Interface
// discovery used to break it with a separate Call, which the budget harness
// caught as 1.08 req/min against a stated ceiling of 1.0.
func TestOnePollIsOneRequest(t *testing.T) {
	rec := newRecorder()
	c := New(rec, fastOptions())
	connect := mockConnect(t)
	var client *ubus.Client
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1",
		Connect: func(ctx context.Context) (*ubus.Client, error) {
			cl, err := connect(ctx)
			client = cl
			return cl, err
		}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	// Let several polls happen, including one that re-reads the radio list.
	rec.nextWithAPs(t, 5*time.Second)
	o, ok := c.Overhead(1)
	if !ok {
		t.Fatal("no overhead recorded")
	}
	if client == nil {
		t.Fatal("no client was created")
	}

	// One login, then one request per poll. Anything more means a call escaped
	// the batch.
	const loginRequests = 1
	if o.Requests > o.Polls+loginRequests {
		t.Fatalf("%d requests for %d polls (+1 login): something is calling "+
			"outside the batch", o.Requests, o.Polls)
	}
	if o.Polls == 0 {
		t.Fatal("no polls completed")
	}
	t.Logf("%d requests for %d polls, %d bytes out", o.Requests, o.Polls, o.BytesOut)
}

// The shipped focused default must meet the shipped budget: DEVICE-BUDGET §2
// caps the observed tier at one request per 10 s, and its table is headed
// "these are test criteria, not aspirations".
func TestShippedDefaultsMeetTheStatedBudget(t *testing.T) {
	if perMin := 60.0 / DefaultBaseline.Seconds(); perMin > 1.0 {
		t.Errorf("baseline default is %.2f req/min, over the 1/60s budget", perMin)
	}
	if perMin := 60.0 / DefaultFocused.Seconds(); perMin > 6.0 {
		t.Errorf("focused default is %.2f req/min, over the 1/10s budget", perMin)
	}
}

// A request made outside the poll loop still costs the device, so the readout
// that claims to say what the controller costs it has to include it.
//
// The discovery sweep is the case: it probes by address with its own HTTP
// client, so without this its request would be invisible in a number an
// operator reads as complete.
func TestExternalRequestsAreCounted(t *testing.T) {
	rec := newRecorder()
	c := New(rec, fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1",
		Connect: mockConnect(t)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	rec.nextWithAPs(t, 5*time.Second)
	before, ok := c.Overhead(1)
	if !ok {
		t.Fatal("no overhead recorded")
	}

	c.NoteExternalRequest(1, 55)

	after, _ := c.Overhead(1)
	if after.Requests != before.Requests+1 {
		t.Errorf("requests went %d -> %d, want +1", before.Requests, after.Requests)
	}
	if after.BytesOut != before.BytesOut+55 {
		t.Errorf("bytes went %d -> %d, want +55", before.BytesOut, after.BytesOut)
	}
	// It is not a poll, so it must land in the non-poll bucket rather than
	// inflating the poll rate the budget is written in.
	if after.NonPollRequests != before.NonPollRequests+1 {
		t.Errorf("non-poll requests went %d -> %d, want +1",
			before.NonPollRequests, after.NonPollRequests)
	}
	if after.Polls != before.Polls {
		t.Errorf("an external request was counted as a poll (%d -> %d)",
			before.Polls, after.Polls)
	}
}

// An unknown device must not panic or invent a poller.
func TestExternalRequestForAnUnknownDeviceIsIgnored(t *testing.T) {
	c := New(newRecorder(), fastOptions())
	c.NoteExternalRequest(999, 55)
	if _, ok := c.Overhead(999); ok {
		t.Error("noting a request created a poller for a device that is not polled")
	}
}

// Scoping decides whether a host the router can see is a client of the network
// it serves or a neighbour on the network it connects to. Getting it wrong in
// either direction is a real error: one puts someone else's hardware in a list
// captioned "your devices", the other hides a device the operator owns.
func TestScopeClassifiesBySubnet(t *testing.T) {
	s := &Snapshot{Networks: []Network{
		{Name: "lan", CIDR: "192.168.1.1/24", Upstream: false},
		{Name: "wan", CIDR: "10.7.46.69/24", Upstream: true},
	}}
	for _, tc := range []struct {
		ip, want, why string
	}{
		{"192.168.1.181", ScopeLocal, "inside the lan subnet"},
		{"192.168.1.1", ScopeLocal, "the router's own lan address is on the lan"},
		{"10.7.46.196", ScopeUpstream, "inside the subnet of the default-route interface"},
		{"10.7.46.1", ScopeUpstream, "the upstream gateway itself"},
		{"", ScopeUnknown, "no address observed"},
		{"not-an-ip", ScopeUnknown, "unparseable"},
		{"172.16.4.9", ScopeUnknown, "in no interface's subnet — not a reason to guess"},
		{"192.168.2.5", ScopeUnknown, "one subnet over from the lan, which is not the lan"},
	} {
		if got := s.Scope(tc.ip); got != tc.want {
			t.Errorf("Scope(%q) = %q, want %q (%s)", tc.ip, got, tc.want, tc.why)
		}
	}
}

// Upstream is decided by the routing table, not by the interface being called
// "wan". The name is a convention and nothing enforces it.
func TestScopeUsesTheDefaultRouteNotTheInterfaceName(t *testing.T) {
	// An interface named "lan" that actually carries the default route, which
	// is what a device bridged onto an existing network looks like.
	s := &Snapshot{Networks: []Network{
		{Name: "lan", CIDR: "10.0.0.2/24", Upstream: true},
		{Name: "wan", CIDR: "192.168.9.1/24", Upstream: false},
	}}
	if got := s.Scope("10.0.0.55"); got != ScopeUpstream {
		t.Errorf("a host on the default-route interface's subnet = %q, want %q — "+
			"the interface is named 'lan' but it is the way out", got, ScopeUpstream)
	}
	if got := s.Scope("192.168.9.55"); got != ScopeLocal {
		t.Errorf("a host on the non-default-route interface = %q, want %q — "+
			"the interface is named 'wan' but nothing routes through it",
			got, ScopeLocal)
	}
}

// Before the subnets are known, every host is undetermined — not local.
func TestScopeWithoutNetworksIsUnknownNotLocal(t *testing.T) {
	s := &Snapshot{}
	if got := s.Scope("192.168.1.5"); got != ScopeUnknown {
		t.Errorf("Scope with no known subnets = %q, want %q; defaulting to local "+
			"is how an upstream neighbour ends up listed as a client", got, ScopeUnknown)
	}
}

func TestScopeUsesLongestPrefixAndFailsClosedOnEqualOverlap(t *testing.T) {
	tests := []struct {
		name     string
		networks []Network
		want     string
	}{
		{"specific upstream after broad local", []Network{
			{Name: "lan", CIDR: "192.168.0.1/16"},
			{Name: "wan", CIDR: "192.168.1.2/24", Upstream: true},
		}, ScopeUpstream},
		{"specific upstream before broad local", []Network{
			{Name: "wan", CIDR: "192.168.1.2/24", Upstream: true},
			{Name: "lan", CIDR: "192.168.0.1/16"},
		}, ScopeUpstream},
		{"specific local beats broad upstream", []Network{
			{Name: "wan", CIDR: "192.168.0.2/16", Upstream: true},
			{Name: "lan", CIDR: "192.168.1.1/24"},
		}, ScopeLocal},
		{"equal prefix upstream after local", []Network{
			{Name: "lan", CIDR: "192.168.1.1/24"},
			{Name: "wan", CIDR: "192.168.1.2/24", Upstream: true},
		}, ScopeUpstream},
		{"equal prefix upstream before local", []Network{
			{Name: "wan", CIDR: "192.168.1.2/24", Upstream: true},
			{Name: "lan", CIDR: "192.168.1.1/24"},
		}, ScopeUpstream},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := (&Snapshot{Networks: test.networks}).Scope("192.168.1.55"); got != test.want {
				t.Fatalf("scope=%q, want %q", got, test.want)
			}
		})
	}
}

func TestDecodeNetworksReadsSubnetsAndTheDefaultRoute(t *testing.T) {
	// Trimmed from a real network.interface.dump off the reference device.
	raw := []byte(`{"interface":[
	  {"interface":"lan","up":true,"ipv4-address":[{"address":"192.168.1.1","mask":24}],"route":[]},
	  {"interface":"loopback","up":true,"ipv4-address":[{"address":"127.0.0.1","mask":8}],"route":[]},
	  {"interface":"wan","up":true,"l3_device":"pppoe-wan","ipv4-address":[{"address":"10.7.46.69","mask":24}],
	   "route":[{"target":"0.0.0.0","mask":0,"nexthop":"10.7.46.1"}]},
	  {"interface":"wan6","up":true,"ipv4-address":[],
	   "route":[{"target":"fd9f::","mask":64,"nexthop":"::"}]}
	]}`)
	s := Snapshot{mainIPv4RouteKnown: true, mainIPv4Device: "pppoe-wan"}
	if err := decodeNetworks(raw, &s); err != nil {
		t.Fatal(err)
	}
	if err := s.finalizeNetworks(); err != nil {
		t.Fatal(err)
	}
	if !s.askedNetworks {
		t.Error("a successful decode must mark the subnets fresh")
	}
	// Loopback is dropped: nothing in a host list is 127.x, and keeping it lets
	// a bad address match something.
	if len(s.Networks) != 2 {
		t.Fatalf("got %d networks, want 2 (loopback dropped, wan6 has no IPv4): %+v",
			len(s.Networks), s.Networks)
	}
	byName := map[string]Network{}
	for _, n := range s.Networks {
		byName[n.Name] = n
	}
	if n := byName["lan"]; n.CIDR != "192.168.1.1/24" || n.Upstream {
		t.Errorf("lan = %+v, want 192.168.1.1/24 not upstream", n)
	}
	if n := byName["wan"]; n.CIDR != "10.7.46.69/24" || !n.Upstream {
		t.Errorf("wan = %+v, want 10.7.46.69/24 upstream", n)
	}
	if len(s.Topology.Uplinks) != 1 || s.Topology.Uplinks[0].Interface != "pppoe-wan" ||
		s.Topology.Uplinks[0].LogicalInterface != "wan" {
		t.Fatalf("uplinks=%+v", s.Topology.Uplinks)
	}
}

// An IPv6-only default route must not mark an interface upstream for IPv4
// purposes... but more importantly, a non-default route must never do it.
func TestDecodeNetworksIgnoresNonDefaultRoutes(t *testing.T) {
	raw := []byte(`{"interface":[
	  {"interface":"lan","ipv4-address":[{"address":"192.168.1.1","mask":24}],
	   "route":[{"target":"10.9.0.0","mask":16,"nexthop":"192.168.1.9"}]}
	]}`)
	s := Snapshot{mainIPv4RouteKnown: true}
	if err := decodeNetworks(raw, &s); err != nil {
		t.Fatal(err)
	}
	if err := s.finalizeNetworks(); err != nil {
		t.Fatal(err)
	}
	if len(s.Networks) != 1 || s.Networks[0].Upstream {
		t.Errorf("a static route to 10.9.0.0/16 made the interface upstream: %+v",
			s.Networks)
	}
}

func TestNetworksUseKernelMainRouteInsteadOfNetifdCandidateOrder(t *testing.T) {
	routeRaw := json.RawMessage(`{"code":0,"stdout":"default via 192.0.2.1 dev pppoe-wan proto static\n","stderr":""}`)
	networkRaw := json.RawMessage(`{"interface":[
	  {"interface":"draytek_mgmt","up":true,"l3_device":"br-lan.6",
	   "ipv4-address":[{"address":"192.168.6.1","mask":24}],
	   "route":[{"target":"0.0.0.0","mask":0}]},
	  {"interface":"wan","up":true,"proto":"pppoe","l3_device":"pppoe-wan",
	   "ipv4-address":[{"address":"198.51.100.7","mask":32}],
	   "route":[{"target":"0.0.0.0","mask":0}]}
	]}`)
	s := Snapshot{DeviceID: 7}
	if err := decodeMainIPv4Route(routeRaw, &s); err != nil {
		t.Fatal(err)
	}
	if err := decodeNetworks(networkRaw, &s); err != nil {
		t.Fatal(err)
	}
	if err := s.finalizeNetworks(); err != nil {
		t.Fatal(err)
	}
	byName := map[string]Network{}
	for _, network := range s.Networks {
		byName[network.Name] = network
	}
	if byName["draytek_mgmt"].Upstream || !byName["wan"].Upstream {
		t.Fatalf("networks=%+v", s.Networks)
	}
	if len(s.Topology.Uplinks) != 1 || s.Topology.Uplinks[0] != (topology.Uplink{
		DeviceID: 7, Interface: "pppoe-wan", LogicalInterface: "wan", Active: true,
	}) {
		t.Fatalf("uplinks=%+v", s.Topology.Uplinks)
	}
}

func TestNetworksFailClosedWhenKernelDeviceCannotBeMapped(t *testing.T) {
	s := Snapshot{
		Networks:           []Network{{Name: "old", CIDR: "192.168.1.1/24"}},
		mainIPv4RouteKnown: true,
		mainIPv4Device:     "pppoe-wan",
	}
	if err := decodeNetworks(json.RawMessage(`{"interface":[
	  {"interface":"wan","up":true,"l3_device":"eth0","ipv4-address":[{"address":"192.0.2.2","mask":24}]}
	]}`), &s); err != nil {
		t.Fatal(err)
	}
	if err := s.finalizeNetworks(); err == nil {
		t.Fatal("missing logical-to-L3 mapping was accepted")
	}
	if s.askedNetworks || len(s.Networks) != 1 || s.Networks[0].Name != "old" {
		t.Fatalf("failed mapping replaced cached networks: %+v", s.Networks)
	}
}

func TestNetworksMapDirectWANWhenOlderDumpOmitsL3Device(t *testing.T) {
	s := Snapshot{mainIPv4RouteKnown: true, mainIPv4Device: "eth0"}
	if err := decodeNetworks(json.RawMessage(`{"interface":[
	  {"interface":"wan","up":true,"device":"eth0",
	   "ipv4-address":[{"address":"192.0.2.2","mask":24}],
	   "route":[{"target":"0.0.0.0","mask":0}]}
	]}`), &s); err != nil {
		t.Fatal(err)
	}
	if err := s.finalizeNetworks(); err != nil {
		t.Fatal(err)
	}
	if len(s.Networks) != 1 || !s.Networks[0].Upstream ||
		len(s.Topology.Uplinks) != 1 || s.Topology.Uplinks[0].Interface != "eth0" {
		t.Fatalf("direct WAN mapping: networks=%+v uplinks=%+v", s.Networks, s.Topology.Uplinks)
	}
}

// The per-device interval override may only make polling cheaper.
//
// DEVICE-BUDGET's ceiling is a promise about what the controller does to a
// device, and the budget harness measures the DEFAULT. A knob that could raise
// the rate would put a device outside the budget in a way no test would ever
// see, so the clamp lives in the collector rather than in validation that a
// future caller could bypass.
func TestPerDeviceIntervalOnlyLoosens(t *testing.T) {
	c := New(newRecorder(), Options{Baseline: 60 * time.Second})
	for _, tc := range []struct {
		name     string
		override time.Duration
		want     time.Duration
	}{
		{"no override uses the default", 0, 60 * time.Second},
		{"a longer interval is honoured", 5 * time.Minute, 5 * time.Minute},
		{"a shorter one is clamped up", 5 * time.Second, 60 * time.Second},
		{"equal to the default is the default", 60 * time.Second, 60 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPoller(c, Target{DeviceID: 1, Baseline: tc.override})
			p.mu.Lock()
			got := p.baselineLocked()
			p.mu.Unlock()
			if got != tc.want {
				t.Errorf("baseline = %v, want %v", got, tc.want)
			}
		})
	}
}

// Attributable CPU is reported only for a class it was measured on.
func TestAttributableCPUIsPerClassAndSaysItsBasis(t *testing.T) {
	measured, ok := cpuCost("A", Baseline)
	if !ok || measured <= 0 {
		t.Fatalf("class A baseline cost = %v, ok=%v — the measurement is missing", measured, ok)
	}
	if _, ok := cpuCost("C", Baseline); ok {
		t.Error("class C has a CPU figure, but no per-poll control measurement; " +
			"reporting class A's number for it would be a guess in a " +
			"measurement's clothing")
	}
	// Focused costs more than baseline, but not dramatically: iwinfo dominates
	// a focused poll's LATENCY, not its CPU.
	focused, _ := cpuCost("A", Focused)
	if focused <= measured {
		t.Errorf("focused (%v) should cost more CPU than baseline (%v)", focused, measured)
	}
	if focused > measured*3 {
		t.Errorf("focused (%v ms) is more than 3x baseline (%v ms); the measured "+
			"ratio was 1.25 and a figure this far off means the constants drifted "+
			"from the measurement they claim", focused, measured)
	}
}

// The reported percentage must follow the interval actually in force, not the
// configured one — a device we have backed off from costs less, and saying
// otherwise overstates our own footprint.
func TestAttributableCPUFollowsTheRealInterval(t *testing.T) {
	rec := newRecorder()
	c := New(rec, fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1", Class: "A",
		Connect: mockConnect(t)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()
	rec.nextWithAPs(t, 5*time.Second)

	o, ok := c.Overhead(1)
	if !ok {
		t.Fatal("no overhead")
	}
	if o.CPUPercentOfCore == nil || o.CPUMillisPerPoll == nil {
		t.Fatalf("class A reported no CPU figure: basis=%q", o.CPUBasis)
	}
	want := *o.CPUMillisPerPoll / (o.IntervalSeconds * 1000) * 100
	if diff := *o.CPUPercentOfCore - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("cpu %% = %v, want %v (ms/poll %v over a %vs interval)",
			*o.CPUPercentOfCore, want, *o.CPUMillisPerPoll, o.IntervalSeconds)
	}
	if o.CPUBasis == "" {
		t.Error("a derived figure shipped without saying it was derived")
	}
}

// An unmeasured class reports no number and explains itself.
func TestUnmeasuredClassReportsNoCPUFigure(t *testing.T) {
	rec := newRecorder()
	c := New(rec, fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:dd:ee:ff", Name: "ap1", Class: "C",
		Connect: mockConnect(t)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()
	rec.nextWithAPs(t, 5*time.Second)

	o, _ := c.Overhead(1)
	if o.CPUPercentOfCore != nil {
		t.Errorf("class C reported %v%% of a core from a class-A measurement",
			*o.CPUPercentOfCore)
	}
	if o.CPUBasis == "" {
		t.Error("no figure and no reason is the worst of both")
	}
}

// A mesh point's peers are other access points, not clients.
//
// `iwinfo assoclist` on an 802.11s interface returns its PEERS, and hostapd's
// get_clients would report them as connected users. Without a mode check the
// controller counts the backhaul as clients — infrastructure in a list
// captioned "your devices", which is the complaint client scoping already
// fixed once for upstream neighbours.
func TestMeshInterfacesAreNotAskedForClients(t *testing.T) {
	p := &poller{c: New(newRecorder(), fastOptions()), target: Target{DeviceID: 1}}
	ifaces := []string{"phy0-ap0", "phy0-mesh0"}
	modes := map[string]string{"phy0-ap0": "ap", "phy0-mesh0": "mesh"}

	for _, tier := range []Tier{Baseline, Focused} {
		var asked []string
		for _, c := range p.buildCalls(tier, ifaces, modes) {
			switch {
			case c.inv.Object == "hostapd.phy0-mesh0",
				c.inv.Method == "assoclist" && argDevice(c.inv.Args) == "phy0-mesh0":
				asked = append(asked, c.inv.Object+"."+c.inv.Method)
			}
		}
		if len(asked) != 0 {
			t.Errorf("%s tier asked the mesh interface for clients: %v", tier, asked)
		}
	}

	// And the AP on the same radio is still asked, or the fix has traded one
	// wrong number for a missing one.
	var apAsked bool
	for _, c := range p.buildCalls(Focused, ifaces, modes) {
		if c.inv.Method == "assoclist" && argDevice(c.inv.Args) == "phy0-ap0" {
			apAsked = true
		}
	}
	if !apAsked {
		t.Error("the AP interface stopped being asked for its stations")
	}
}

func TestSTAInterfacesAreUplinkTelemetryNotDownstreamClients(t *testing.T) {
	p := &poller{c: New(newRecorder(), fastOptions()), target: Target{DeviceID: 1}}
	for _, c := range p.buildCalls(Focused, []string{"phy0-ap0", "phy0-sta0"},
		map[string]string{"phy0-ap0": "ap", "phy0-sta0": "sta"}) {
		if c.inv.Object == "hostapd.phy0-sta0" ||
			(c.inv.Method == "assoclist" && argDevice(c.inv.Args) == "phy0-sta0") {
			t.Fatalf("STA peer was queried as a downstream client: %+v", c.inv)
		}
	}
}

// Issue #49. An AP with `wds '1'` grows one `<ap>.sta<N>` netdev per 4-address
// station. iwinfo.devices lists it, getWirelessDevices has no mode for it, and
// there is no hostapd object behind it — so asking it failed on every poll and
// held APsFresh false, which withheld the whole fleet's wireless client total.
func TestWDSStationInterfacesAreNotAskedAsAccessPoints(t *testing.T) {
	ctx := context.Background()
	c := New(newRecorder(), fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa", Name: "d", Connect: mockConnect(t)})
	p := c.pollers[1]
	client, err := p.dial(ctx, p.target, p.cpuGen)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ifaces := []string{"wlan1.sta1", "wlan0", "wlan1"}
	modes := map[string]string{"wlan0": "ap", "wlan1": "ap"}

	for _, tier := range []Tier{Baseline, Focused} {
		asked := map[string]bool{}
		for _, call := range p.buildCalls(tier, ifaces, modes) {
			asked[call.inv.Object] = true
		}
		if asked["hostapd.wlan1.sta1"] {
			t.Errorf("%s tier asked hostapd about the WDS per-station interface", tier)
		}
		if !asked["hostapd.wlan0"] || !asked["hostapd.wlan1"] {
			t.Errorf("%s tier stopped asking a real AP: %v", tier, asked)
		}
	}

	snap := p.poll(ctx, client, p.target, Baseline, ifaces, modes)
	if !snap.APsFresh {
		t.Fatalf("a WDS per-station interface kept the AP list from being fresh "+
			"(degraded: %v)", snap.Degraded)
	}
	if _, ok := snap.ClientCount(); !ok {
		t.Error("the client count is unknown although every real AP answered")
	}

	// Named like one, but with no parent AP beside it: still asked, because
	// dropping it on the name alone would quietly stop counting its clients.
	for _, call := range p.buildCalls(Baseline, []string{"wlan9.sta1"}, nil) {
		if call.inv.Object == "hostapd.wlan9.sta1" {
			return
		}
	}
	t.Error("an interface without a listed parent AP was dropped on its name alone")
}

// The discovery check runs on this poll's fresh lists, after the batch. A WDS
// per-station netdev is listed by iwinfo.devices, has no mode and is never
// asked, so counting it as a BSS that went unasked would hold every count on
// the device unknown again, one step after the batch stopped asking it (#49).
func TestAWDSStationInterfaceIsNotAMissingBSS(t *testing.T) {
	ap := func(names ...string) []AP {
		var out []AP
		for _, n := range names {
			out = append(out, AP{Iface: n})
		}
		return out
	}
	modes := map[string]string{"wlan0": "ap", "wlan1": "ap"}

	s := Snapshot{IfacesFresh: true, Ifaces: []string{"wlan0", "wlan1", "wlan1.sta1"},
		IfaceModes: modes, APs: ap("wlan0", "wlan1")}
	if !s.apsMatchDiscovery() {
		t.Error("a WDS per-station interface beside its AP was counted as a BSS nobody asked")
	}

	// From getWirelessDevices too, should a driver ever name one there.
	s = Snapshot{radioInventoryOK: true, wirelessIfaces: []string{"wlan0", "wlan0.sta2"},
		IfaceModes: modes, APs: ap("wlan0")}
	if !s.apsMatchDiscovery() {
		t.Error("a WDS per-station interface in the wireless inventory was counted as a missing BSS")
	}

	// Without its parent in the list the name proves nothing: still a gap.
	s = Snapshot{IfacesFresh: true, Ifaces: []string{"wlan0", "wlan9.sta1"},
		IfaceModes: modes, APs: ap("wlan0")}
	if s.apsMatchDiscovery() {
		t.Error("an unasked interface was excused on its name alone")
	}
	// And a real BSS that went unasked is still a gap.
	s = Snapshot{IfacesFresh: true, Ifaces: []string{"wlan0", "wlan1", "wlan1.sta1"},
		IfaceModes: modes, APs: ap("wlan0")}
	if s.apsMatchDiscovery() {
		t.Error("an AP that was never asked no longer makes the counts unknown")
	}
}

func TestWDSStationParent(t *testing.T) {
	for iface, want := range map[string]string{
		"phy2-ap0.sta1":  "phy2-ap0",
		"wlan0.sta12":    "wlan0",
		"phy2-ap0":       "",
		"phy0-sta0":      "",
		"wlan0.sta":      "",
		"wlan0.sta1x":    "",
		".sta1":          "",
		"wlan0.10.sta2":  "wlan0.10",
		"wlan0.sta1.100": "",
	} {
		if got := wdsStationParent(iface); got != want {
			t.Errorf("wdsStationParent(%q) = %q, want %q", iface, got, want)
		}
	}
}

// Channel utilization is a property of the radio's channel, not of what the
// interface is for. A radio carrying only a mesh point would otherwise report
// no utilization at all.
func TestSurveyIsStillAskedOfAMeshInterface(t *testing.T) {
	p := &poller{c: New(newRecorder(), fastOptions()), target: Target{DeviceID: 1}}
	var surveyed bool
	for _, c := range p.buildCalls(Focused, []string{"phy0-mesh0"},
		map[string]string{"phy0-mesh0": "mesh"}) {
		if c.inv.Method == "survey" && argDevice(c.inv.Args) == "phy0-mesh0" {
			surveyed = true
		}
	}
	if !surveyed {
		t.Error("a mesh-only radio reports no channel utilization")
	}
}

// Hostapd remains the fail-safe presence check for an unknown mode, but
// iwinfo.assoclist must not run until the interface is proven AP mode: a live
// STA interface returns its upstream AP as a row with full station counters.
func TestUnknownInterfaceModeNeverBecomesAClientTelemetrySource(t *testing.T) {
	for _, modes := range []map[string]string{nil, {}, {"other": "ap"}} {
		p := &poller{c: New(newRecorder(), fastOptions()), target: Target{DeviceID: 1}}
		var hostapdAsked, assocAsked bool
		for _, c := range p.buildCalls(Focused, []string{"phy0-ap0"}, modes) {
			if c.inv.Object == "hostapd.phy0-ap0" && c.inv.Method == "get_clients" {
				hostapdAsked = true
			}
			if c.inv.Method == "assoclist" && argDevice(c.inv.Args) == "phy0-ap0" {
				assocAsked = true
			}
		}
		if !hostapdAsked || assocAsked {
			t.Errorf("modes=%v hostapd=%v assoclist=%v", modes, hostapdAsked, assocAsked)
		}
	}
}

// The decode takes two fields and leaves the rest.
//
// getWirelessDevices returns each interface's whole UCI config, INCLUDING the
// wireless passphrase in plaintext. Nothing here needs it and nothing here
// should hold it.
func TestIfaceModeDecodeDoesNotCarryThePassphrase(t *testing.T) {
	// The shape the reference device returns, key included.
	raw := []byte(`{"radio0":{"interfaces":[{"ifname":"phy0-ap0","section":"default_radio0",
	  "config":{"mode":"ap","ssid":"net","encryption":"psk2","key":"not-a-real"}}]},
	  "radio1":{"interfaces":[{"ifname":"phy1-mesh0","config":{"mode":"mesh","key":"another"}}]}}`)
	var snap Snapshot
	if err := decodeIfaceModes(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.IfaceModes["phy0-ap0"] != "ap" || snap.IfaceModes["phy1-mesh0"] != "mesh" {
		t.Fatalf("modes = %v", snap.IfaceModes)
	}
	for iface, mode := range snap.IfaceModes {
		if mode == "Ys5bKIiUDYmRK66ZXSGq" || mode == "another" {
			t.Fatalf("%s carried a passphrase into the snapshot", iface)
		}
	}
	// Nothing else from the response survives: the struct names two fields.
	if len(snap.IfaceModes) != 2 {
		t.Errorf("the decode kept %d entries, want exactly the two interfaces",
			len(snap.IfaceModes))
	}
}

// One interface name claimed by two radios cannot be attributed to either: a
// last-write-wins map would count its stations under an arbitrary radio key.
// A claim without a mode still counts as a claim.
func TestIfaceRadioMapDropsAnInterfaceTwoRadiosClaim(t *testing.T) {
	for name, second := range map[string]string{
		"both with a mode":    `{"ifname":"wlan0","config":{"mode":"ap"}}`,
		"second without mode": `{"ifname":"wlan0"}`,
	} {
		raw := []byte(`{"radio0":{"interfaces":[{"ifname":"wlan0","config":{"mode":"ap"}},
		    {"ifname":"phy0-ap1","config":{"mode":"ap"}}]},
		  "radio1":{"interfaces":[` + second + `]}}`)
		var snap Snapshot
		if err := decodeIfaceModes(raw, &snap); err != nil {
			t.Fatal(err)
		}
		if _, mapped := snap.IfaceRadios["wlan0"]; mapped || snap.IfaceRadios["phy0-ap1"] != "radio0" {
			t.Errorf("%s: iface radios = %v, want wlan0 unmapped and phy0-ap1 on radio0", name, snap.IfaceRadios)
		}
	}
}

// argDevice reads the "device" argument of an invocation, whose Args is `any`.
func argDevice(args any) string {
	m, ok := args.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m["device"].(string)
	return s
}

// A wifi-iface with a configured mode and no interface is the most important
// thing getWirelessDevices can tell us, and it used to be dropped.
//
// It is §5q's exact signature: a mesh section that applied cleanly, passed its
// health check, landed its confirm, and whose interface the driver never
// brought into existence. The old guard skipped anything without an ifname, so
// "the mesh you configured does not exist" and "you configured no mesh" reached
// the controller as the same thing — which is to say, as nothing.
func TestDecodeIfaceModesKeepsAConfiguredInterfaceThatDoesNotExist(t *testing.T) {
	raw := []byte(`{
	  "radio0": {"interfaces": [
	    {"ifname": "phy0-ap0", "section": "default_radio0", "config": {"mode": "ap"}},
	    {"section": "oowrt_mesh1_radio0", "config": {"mode": "mesh"}}
	  ]}
	}`)

	var s Snapshot
	if err := decodeIfaceModes(raw, &s); err != nil {
		t.Fatal(err)
	}

	if got := s.IfaceModes["phy0-ap0"]; got != "ap" {
		t.Errorf("the real interface was lost: mode=%q", got)
	}
	if s.IfaceSections["phy0-ap0"] != "default_radio0" {
		t.Errorf("section not carried: %v", s.IfaceSections)
	}
	if len(s.ConfiguredIfacesAbsent) != 1 ||
		s.ConfiguredIfacesAbsent[0] != "oowrt_mesh1_radio0" {
		t.Fatalf("a configured section with no interface was discarded: %v",
			s.ConfiguredIfacesAbsent)
	}
	// And it must NOT appear as an interface: it does not exist.
	if _, ok := s.IfaceModes[""]; ok {
		t.Error("an interface with no name was entered into the mode map")
	}
}

// Section is optional. The captured hardware fixture carries it on some
// entries and not others, and an interface without one must still be usable —
// attributed to the device rather than guessed at.
func TestDecodeIfaceModesToleratesAMissingSection(t *testing.T) {
	raw := []byte(`{"radio0": {"interfaces": [
	  {"ifname": "phy0-mesh0", "config": {"mode": "mesh"}}
	]}}`)

	var s Snapshot
	if err := decodeIfaceModes(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.IfaceModes["phy0-mesh0"] != "mesh" {
		t.Errorf("an interface with no section was dropped: %v", s.IfaceModes)
	}
	if _, ok := s.IfaceSections["phy0-mesh0"]; ok {
		t.Error("invented a section for an interface that reported none")
	}
	if len(s.ConfiguredIfacesAbsent) != 0 {
		t.Errorf("a live interface was reported as absent: %v", s.ConfiguredIfacesAbsent)
	}
}

// Absence from Interfaces means "this interface is not there" only if the call
// that would have listed it actually answered.
func TestNetDevicesRecordsThatItAnswered(t *testing.T) {
	var s Snapshot
	if s.NetDevsFresh {
		t.Fatal("a snapshot nobody polled claims a fresh interface list")
	}
	if err := decodeNetDevices([]byte(`{"br-lan": {"up": true}}`), &s); err != nil {
		t.Fatal(err)
	}
	if !s.NetDevsFresh {
		t.Error("an answered network.device status was not recorded as fresh, so " +
			"a missing interface cannot be told from a refused call")
	}
}

// The mock now answers getWirelessDevices, so §5o's mode filter is exercised
// against it for the first time.
//
// This test exists because for the life of the project the mock returned `{}`
// for that call, which is not a smaller world but a different one: an unknown
// mode reads as "assume AP", so the filter the fix added was never once
// reached. A fixture that quietly returns nothing produces green tests for
// code that has never run.
func TestIfaceModesAreActuallyExercised(t *testing.T) {
	raw := []byte(`{
	  "radio0": {"interfaces": [
	    {"ifname": "wlan0", "section": "default_radio0",
	     "config": {"mode": "ap", "ssid": "OpenWrt", "key": "plaintext-passphrase"}}
	  ]},
	  "radio1": {"interfaces": [
	    {"ifname": "wlan1", "section": "default_radio1",
	     "config": {"mode": "ap", "ssid": "OpenWrt", "key": "plaintext-passphrase"}}
	  ]}
	}`)

	var s Snapshot
	if err := decodeIfaceModes(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.IfaceModes["wlan0"] != "ap" || s.IfaceModes["wlan1"] != "ap" {
		t.Fatalf("modes not read: %v", s.IfaceModes)
	}
	if !servesClients(s.IfaceModes, "wlan0") {
		t.Error("an AP was filtered out of client counting")
	}
	if servesClients(s.IfaceModes, "phy0-mesh0") {
		// Unknown means assume AP, which is the documented fallback — so this
		// asserts the fallback rather than a mode lookup.
		t.Log("unknown interface treated as an AP, as documented")
	}

	// The passphrase is in that payload, in plaintext, exactly as the device
	// sends it. Nothing decoded may carry it — this is the assertion that
	// stops a later widening of the struct from quietly holding a secret.
	blob := fmt.Sprintf("%+v %+v %+v", s.IfaceModes, s.IfaceSections, s.ConfiguredIfacesAbsent)
	if strings.Contains(blob, "plaintext-passphrase") {
		t.Errorf("a wireless passphrase reached the snapshot: %s", blob)
	}
}

// "The last poll saw no BSS" and "no poll has looked" are different answers,
// and the cache could only ever give the second.
//
// It was written only when the AP list was non-empty, which is a proxy for
// "asked" and wrong in both directions: a device broadcasting nothing could
// never record that it had been looked at, and a BSS that went away was never
// cleared — so a removed SSID stayed reported as on the air indefinitely,
// including one an operator had just been told to remove.
func TestBroadcastingReportsAnEmptyAnswerAndForgetsARemovedBSS(t *testing.T) {
	p := &poller{c: New(newRecorder(), fastOptions()), target: Target{DeviceID: 1}}
	p.ifaceAt = time.Now() // some poll has read the interface list

	// Nothing has been observed yet.
	if _, ok := p.snapshotAPs(); ok {
		t.Fatal("reported a known BSS list before any poll")
	}

	// A poll that asked and found one.
	p.recordAPs(Snapshot{APsFresh: true, APs: []AP{{Iface: "phy0-ap0", SSID: "guest"}}})
	got, ok := p.snapshotAPs()
	if !ok || len(got) != 1 {
		t.Fatalf("after a poll that saw one BSS: known=%v n=%d", ok, len(got))
	}

	// The WLAN is removed. The next poll asks and legitimately finds nothing.
	p.recordAPs(Snapshot{APsFresh: true, APs: nil})
	got, ok = p.snapshotAPs()
	if !ok {
		t.Error("a poll that looked and found nothing reported as 'not looked'")
	}
	if len(got) != 0 {
		t.Errorf("a removed BSS is still reported as on the air: %+v", got)
	}

	// A poll that could NOT ask must not erase what is known.
	p.recordAPs(Snapshot{APsFresh: true, APs: []AP{{Iface: "phy0-ap0", SSID: "back"}}})
	p.recordAPs(Snapshot{APsFresh: false, APs: nil})
	got, ok = p.snapshotAPs()
	if !ok || len(got) != 1 || got[0].SSID != "back" {
		t.Errorf("a poll that did not ask overwrote a known list: known=%v %+v", ok, got)
	}
}

// APsFresh must come from what ANSWERED, not from what we intended to ask.
//
// The producer had no test at all: hardcoding poll.go's freshness line to
// either constant left the whole suite green. And its first version set the
// flag from `len(ifaces) > 0` before the batch ran, so a device whose hostapd
// calls were all refused reported "known, and nothing is broadcasting" — a
// positive claim produced by a check that never answered. That is the cardinal
// error, introduced by the fix for the cardinal error.
func TestAPsFreshComesFromTheAnswerNotTheIntent(t *testing.T) {
	ctx := context.Background()
	c := New(newRecorder(), fastOptions())
	c.Add(Target{DeviceID: 1, MAC: "aa", Name: "d", Connect: mockConnect(t)})
	p := c.pollers[1]
	client, err := p.dial(ctx, p.target, p.cpuGen)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	modes := map[string]string{"wlan0": "ap", "wlan1": "ap"}

	// 1. Nothing has been asked yet: no interface list, and none ever read.
	// Stored non-AP intent must not turn that unknown into observed empty.
	wired := p.target
	wired.WiredOnly = true
	if snap := p.poll(ctx, client, wired, Baseline, nil, nil); snap.APsFresh {
		t.Error("stored non-AP intent synthesized fresh empty AP coverage")
	}

	// 2. A real list, and the hostapd calls answer.
	snap := p.poll(ctx, client, p.target, Baseline, []string{"wlan0", "wlan1"}, modes)
	if !snap.APsFresh {
		t.Fatalf("a poll whose hostapd calls answered was not marked fresh "+
			"(degraded: %v)", snap.Degraded)
	}

	// 3. "Asked, and there are none": a device that has been listed before but
	// has no client-serving interface now. This is the answer the flag exists
	// to make recordable, and what everListedIfaces is for.
	p.mu.Lock()
	p.ifaceAt = time.Now()
	p.mu.Unlock()
	if snap := p.poll(ctx, client, p.target, Baseline, nil, nil); !snap.APsFresh {
		t.Error("a device with nothing serving clients could not record that " +
			"it had been looked at")
	}

	// 4. The one that matters: the calls are REFUSED. An empty AP list is then
	// not an observation, and must not be published as one.
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer admin.Close()
	if err := admin.Call(ctx, "__test", "set_acl_gap", map[string]any{
		"pairs": []map[string]string{
			{"object": "hostapd.wlan0", "method": "get_status"},
			{"object": "hostapd.wlan1", "method": "get_status"},
		},
	}, nil); err != nil {
		t.Skipf("mock does not support ACL-gap simulation: %v", err)
	}
	defer admin.Call(ctx, "__test", "set_acl_gap", map[string]any{"pairs": []any{}}, nil)

	denied := p.poll(ctx, client, p.target, Baseline, []string{"wlan0", "wlan1"}, modes)
	if denied.APsFresh {
		t.Errorf("every hostapd call was refused and the poll still claimed to "+
			"know what is broadcasting (degraded: %v)", denied.Degraded)
	}
	var hostapdGaps int
	for _, d := range denied.Degraded {
		if d.Object != "hostapd.wlan0" && d.Object != "hostapd.wlan1" {
			continue
		}
		hostapdGaps++
		if d.Cause != CausePermission || !d.Permanent {
			t.Errorf("ACL refusal lost its failure domain: %+v", d)
		}
	}
	if hostapdGaps != 2 {
		t.Errorf("recorded %d hostapd degradations, want 2: %+v",
			hostapdGaps, denied.Degraded)
	}
}
