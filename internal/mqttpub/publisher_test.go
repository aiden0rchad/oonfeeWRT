package mqttpub

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

const testPrefix = "home/net"

func testConfig() integrations.MQTTConfig {
	return integrations.MQTTConfig{Host: "broker.example.test", Port: 1883, Username: "publisher",
		Password: "broker-secret", TopicPrefix: testPrefix, ClientID: "oonfeewrt0a1b2c3d4e5f"}
}

func ptr[T any](v T) *T { return &v }

// fixture is a publisher whose saved setting and device states the test
// controls, connected to a fake broker.
type fixture struct {
	broker *fakeBroker
	p      *Publisher

	mu       sync.Mutex
	config   *integrations.MQTTConfig
	enabled  bool
	revision int64
	devices  []Device
	retained []int64

	discovery         bool
	discoveryPrefix   string
	discoveryRecorded string
	discoveryRetained []string
	// failDiscoveryRecord makes every discovery record write fail, as a
	// database error would.
	failDiscoveryRecord bool
}

func newFixture(t *testing.T, enabled bool) *fixture {
	t.Helper()
	f := &fixture{broker: startBroker(t), enabled: enabled, revision: 1, discoveryPrefix: "homeassistant"}
	config := testConfig()
	f.config = &config
	f.devices = []Device{{ID: 1, Role: "ap", Functions: []string{"ap"}, Status: "online", FirmwareVersion: ptr("24.10.0"), DiscoveryToken: "00000000000003e9"}}
	f.p = &Publisher{
		Load: func(context.Context) (Setting, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return Setting{Config: f.config, Enabled: f.enabled, Revision: f.revision, Retained: slices.Clone(f.retained),
				Discovery: f.discovery, DiscoveryPrefix: f.discoveryPrefix, DiscoveryNode: testNode,
				DiscoveryRetainedPrefix: f.discoveryRecorded, DiscoveryRetained: slices.Clone(f.discoveryRetained)}, nil
		},
		Devices: func(_ context.Context, q DeviceQuery) ([]Device, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var out []Device
			for _, d := range f.devices {
				if q.IDs != nil {
					if slices.Contains(q.IDs, d.ID) {
						out = append(out, d)
					}
				} else if d.ID > q.AfterID && len(out) < q.Limit {
					out = append(out, d)
				}
			}
			return out, nil
		},
		Retained: func(_ context.Context, revision int64, ids []int64) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if revision != f.revision {
				return errors.New("the setting moved on")
			}
			f.retained = slices.Clone(ids)
			return nil
		},
		DiscoveryRetained: func(_ context.Context, revision int64, prefix string, ids []string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if revision != f.revision {
				return errors.New("the setting moved on")
			}
			if f.failDiscoveryRecord {
				return errors.New("the database is unavailable")
			}
			f.discoveryRecorded, f.discoveryRetained = prefix, slices.Clone(ids)
			return nil
		},
		Dial:  f.broker.dial,
		Sweep: time.Hour, ReconnectMin: 20 * time.Millisecond, ReconnectMax: 200 * time.Millisecond,
		IOTimeout: 2 * time.Second,
	}
	return f
}

// setEnabled changes the saved setting as the API does: either change
// revokes what the old setting opened.
func (f *fixture) setEnabled(on bool) {
	f.mu.Lock()
	f.enabled = on
	f.revision++
	f.mu.Unlock()
	f.p.Revoke(on)
}

func (f *fixture) setStatus(id int64, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.devices {
		if f.devices[i].ID == id {
			f.devices[i].Status = status
		}
	}
}

// alert hands alerts over as the alert manager does: it takes the sink as an
// evaluation starts and calls it with that evaluation's transitions.
func (f *fixture) alert(items ...Alert) {
	if sink := f.p.AlertSink(); sink != nil {
		sink(items)
	}
}

// run starts the publisher and returns a stop that cancels it and reports
// how long Run took to return.
func (f *fixture) run(t *testing.T) func() time.Duration {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.p.Run(ctx)
	}()
	var once sync.Once
	var took time.Duration
	stop := func() time.Duration {
		once.Do(func() {
			start := time.Now()
			cancel()
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Error("Run did not return after its context ended")
			}
			took = time.Since(start)
		})
		return took
	}
	t.Cleanup(func() { stop() })
	return stop
}

func sampleAlert(id int64) Alert {
	return Alert{Event: "firing", IncidentID: id, RuleID: 3, Subject: "device", DeviceID: ptr(int64(1)),
		Condition: "device_offline", Category: "device", Urgency: "critical", StartedAt: 100, At: time.Now().Unix()}
}

// Nothing reaches the broker while publishing is off: no connection at all,
// whatever the poll loop and the alert manager report meanwhile. Turning it
// on publishes from then on only; turning it off cuts the connection, the
// broker publishes the "offline" will, and nothing more is sent.
func TestPublishesOnlyWhileOnAndNothingFromBefore(t *testing.T) {
	f := newFixture(t, false)
	f.run(t)
	f.p.DevicePolled(1)
	f.alert(sampleAlert(1))
	time.Sleep(200 * time.Millisecond)
	if accepted, _, _, _ := f.broker.snapshot(); accepted != 0 {
		t.Fatalf("the broker was contacted %d times while publishing was off", accepted)
	}
	if s := f.p.Status(); s.State != "off" || s.QueuedAlerts != 0 {
		t.Fatalf("status while off: %+v", s)
	}

	f.setEnabled(true)
	device := testPrefix + "/devices/1/state"
	waitFor(t, "the first device state", 5*time.Second, func() bool { return len(f.broker.topicMessages(device)) == 1 })
	_, connects, _, _ := f.broker.snapshot()
	c := connects[0]
	if c.clientID != testConfig().ClientID || c.username != "publisher" || c.password != "broker-secret" ||
		!c.cleanSession || c.keepAlive != 60 || c.willTopic != testPrefix+"/status" ||
		string(c.willMessage) != "offline" || !c.willRetain || c.willQoS != 0 {
		t.Fatalf("CONNECT: %+v", c)
	}
	if status := f.broker.topicMessages(testPrefix + "/status"); len(status) != 1 || string(status[0].payload) != "online" || !status[0].retain {
		t.Fatalf("status messages: %+v", status)
	}
	state := f.broker.topicMessages(device)[0]
	var got map[string]any
	if err := json.Unmarshal(state.payload, &got); err != nil || !state.retain || got["status"] != "online" ||
		got["firmware_version"] != "24.10.0" {
		t.Fatalf("device state %s retained=%v: %v", state.payload, state.retain, err)
	}
	for _, key := range []string{"name", "mac", "host", "address"} {
		if _, ok := got[key]; ok {
			t.Fatalf("device state carries %q: %s", key, state.payload)
		}
	}
	if alerts := f.broker.topicMessages(testPrefix + "/alerts"); len(alerts) != 0 {
		t.Fatalf("an alert from before publishing was turned on was sent: %+v", alerts)
	}

	f.alert(sampleAlert(2))
	waitFor(t, "the alert", 5*time.Second, func() bool { return len(f.broker.topicMessages(testPrefix+"/alerts")) == 1 })
	alert := f.broker.topicMessages(testPrefix + "/alerts")[0]
	var gotAlert Alert
	if err := json.Unmarshal(alert.payload, &gotAlert); err != nil || alert.retain || gotAlert.IncidentID != 2 {
		t.Fatalf("alert %s retained=%v: %v", alert.payload, alert.retain, err)
	}

	// A poll that changed nothing sends nothing; a changed state is sent.
	f.p.DevicePolled(1)
	time.Sleep(100 * time.Millisecond)
	if n := len(f.broker.topicMessages(device)); n != 1 {
		t.Fatalf("an unchanged state was sent again: %d messages", n)
	}
	f.setStatus(1, "offline")
	f.p.DevicePolled(1)
	waitFor(t, "the changed state", 5*time.Second, func() bool { return len(f.broker.topicMessages(device)) == 2 })

	f.setEnabled(false)
	waitFor(t, "the will", 5*time.Second, func() bool { return len(f.broker.topicMessages(testPrefix+"/status")) == 2 })
	if status := f.broker.topicMessages(testPrefix + "/status"); string(status[1].payload) != "offline" || !status[1].retain || !status[1].will {
		t.Fatalf("status messages after turning off: %+v", status)
	}
	f.setStatus(1, "online")
	f.p.DevicePolled(1)
	f.alert(sampleAlert(3))
	time.Sleep(200 * time.Millisecond)
	if accepted, _, messages, _ := f.broker.snapshot(); accepted != 1 || len(messages) != 5 {
		t.Fatalf("after turning off: %d connections, %d messages", accepted, len(messages))
	}
}

// A change to the setting cuts the connection at once and drops what was
// queued under it; the new session sends only what happens after the change,
// an alert evaluation that started before the change sends nothing, and a
// test started before the change contacts nobody.
func TestRevokeCutsAndDropsWhatWasQueued(t *testing.T) {
	f := newFixture(t, true)
	stalled := &atomic.Bool{}
	f.p.Dial = func(ctx context.Context, config integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error) {
		conn, err := f.broker.dial(ctx, config, hold)
		if err != nil {
			return nil, err
		}
		return &stallConn{Conn: conn, stalled: stalled, blocked: make(chan struct{}, 1), closed: make(chan struct{})}, nil
	}
	f.run(t)
	device := testPrefix + "/devices/1/state"
	waitFor(t, "the first device state", 5*time.Second, func() bool { return len(f.broker.topicMessages(device)) == 1 })
	staleGen := f.p.Generation()

	// The broker stops reading; an alert is stuck behind it.
	stalled.Store(true)
	f.alert(sampleAlert(10))
	// An evaluation that has started, and finishes after the change.
	late := f.p.AlertSink()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	f.p.Revoke(true)
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Fatalf("Revoke waited %v", took)
	}
	stalled.Store(false)
	waitFor(t, "the new session", 5*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) == 2 && f.p.Status().State == "connected"
	})
	late([]Alert{sampleAlert(12)})
	f.alert(sampleAlert(11))
	waitFor(t, "the new alert", 5*time.Second, func() bool { return len(f.broker.topicMessages(testPrefix+"/alerts")) == 1 })
	time.Sleep(100 * time.Millisecond)
	sent := f.broker.topicMessages(testPrefix + "/alerts")
	var gotAlert Alert
	if err := json.Unmarshal(sent[0].payload, &gotAlert); err != nil || gotAlert.IncidentID != 11 || len(sent) != 1 {
		t.Fatalf("after the change the broker got %d alerts, first %+v (%v)", len(sent), gotAlert, err)
	}

	accepted, _, _, _ := f.broker.snapshot()
	if result := f.p.Test(context.Background(), staleGen, testConfig(), true); result.State != "failed" {
		t.Fatalf("a test from before the change: %+v", result)
	}
	if now, _, _, _ := f.broker.snapshot(); now != accepted {
		t.Fatal("a test from before the change contacted the broker")
	}
}

// A device recorded as retained but no longer adopted (removed while the
// broker was unreachable, or while the controller was stopped) is cleared
// with an empty retained message, and the record follows what is retained.
func TestClearsRetainedStateOfRemovedDevices(t *testing.T) {
	f := newFixture(t, true)
	f.retained = []int64{1, 7}
	f.devices = append(f.devices, Device{ID: 2, Role: "ap", Status: "online"})
	f.p.Sweep = 50 * time.Millisecond
	f.run(t)
	gone := testPrefix + "/devices/7/state"
	waitFor(t, "the clearing of device 7", 5*time.Second, func() bool { return len(f.broker.topicMessages(gone)) == 1 })
	if m := f.broker.topicMessages(gone)[0]; len(m.payload) != 0 || !m.retain {
		t.Fatalf("clearing message: %+v", m)
	}
	waitFor(t, "the record", 5*time.Second, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Equal(f.retained, []int64{1, 2})
	})

	f.mu.Lock()
	f.devices = f.devices[:1]
	f.mu.Unlock()
	removed := testPrefix + "/devices/2/state"
	waitFor(t, "the clearing of device 2 on a sweep", 5*time.Second, func() bool {
		messages := f.broker.topicMessages(removed)
		return len(messages) == 2 && len(messages[1].payload) == 0
	})
	waitFor(t, "the record after the removal", 5*time.Second, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Equal(f.retained, []int64{1})
	})
}

// A dead or stalled broker never slows the callers. The hooks the poll loop
// and the alert manager call return at once while the publisher's write is
// stuck on a broker that stopped reading, the queue stays bounded, and
// shutting down does not wait for the broker either.
func TestStalledBrokerNeverDelaysPollingOrShutdown(t *testing.T) {
	for _, tc := range []struct {
		name string
		// dialHangs makes the connect itself never complete.
		dialHangs bool
	}{
		{name: "writes stall after connecting"},
		{name: "connect never completes", dialHangs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, true)
			// Long enough that only cutting the connection, not the
			// client's own timeout, can end a stalled write in time.
			f.p.IOTimeout = 30 * time.Second
			var stalled atomic.Bool
			blocked := make(chan struct{}, 1)
			f.p.Dial = func(ctx context.Context, config integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error) {
				if tc.dialHangs {
					select {
					case blocked <- struct{}{}:
					default:
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}
				conn, err := f.broker.dial(ctx, config, hold)
				if err != nil {
					return nil, err
				}
				return &stallConn{Conn: conn, stalled: &stalled, blocked: blocked, closed: make(chan struct{})}, nil
			}
			stop := f.run(t)
			if !tc.dialHangs {
				waitFor(t, "the first device state", 5*time.Second, func() bool {
					return len(f.broker.topicMessages(testPrefix+"/devices/1/state")) == 1
				})
				stalled.Store(true)
				f.setStatus(1, "offline")
				f.p.DevicePolled(1)
			}
			select {
			case <-blocked:
			case <-time.After(5 * time.Second):
				t.Fatal("the publisher never reached the stalled broker")
			}
			if tc.dialHangs {
				// Hooks are taken only once the session is live.
				waitFor(t, "the session", 5*time.Second, func() bool { return f.p.Status().State == "connecting" })
			}

			const calls = 10000
			var slowest time.Duration
			start := time.Now()
			for i := range calls {
				began := time.Now()
				f.p.DevicePolled(int64(i % 5000))
				f.alert(sampleAlert(int64(i)))
				_ = f.p.Status()
				slowest = max(slowest, time.Since(began))
			}
			total := time.Since(start)
			// A hook waiting on the broker would take the 30-second
			// timeout; these bounds leave room for a loaded test machine.
			if slowest > 250*time.Millisecond || total > 5*time.Second {
				t.Fatalf("hooks waited on the broker: slowest call %v, %d calls in %v", slowest, calls, total)
			}
			s := f.p.Status()
			if s.QueuedAlerts != AlertQueueLimit || s.DroppedAlerts != calls-AlertQueueLimit {
				t.Fatalf("queue not bounded: %d queued, %d dropped", s.QueuedAlerts, s.DroppedAlerts)
			}
			if took := stop(); took > 8*time.Second {
				t.Fatalf("shutdown waited %v on the broker", took)
			}
		})
	}
}

// A broker that refuses the account is retried only after the longest
// backoff; one that drops the connection is reconnected to, and the device
// states are sent again on the new connection.
func TestReconnectsWithBackoff(t *testing.T) {
	f := newFixture(t, true)
	f.broker.refuse.Store(5) // not authorised
	f.run(t)
	time.Sleep(time.Second)
	_, connects, messages, _ := f.broker.snapshot()
	// One attempt, then one per ReconnectMax (200 ms): about five a second.
	if len(connects) < 2 || len(connects) > 8 || len(messages) != 0 {
		t.Fatalf("refused: %d attempts and %d messages in a second", len(connects), len(messages))
	}
	if s := f.p.Status(); s.State != "retrying" || !strings.Contains(s.LastError, "not authorized") {
		t.Fatalf("status while refused: %+v", s)
	}

	f.broker.refuse.Store(0)
	device := testPrefix + "/devices/1/state"
	waitFor(t, "the accepted connection", 5*time.Second, func() bool { return len(f.broker.topicMessages(device)) == 1 })
	if s := f.p.Status(); s.State != "connected" {
		t.Fatalf("status once accepted: %+v", s)
	}
	_, before, _, _ := f.broker.snapshot()

	f.broker.dropAll()
	waitFor(t, "the state again after the reconnect", 5*time.Second, func() bool { return len(f.broker.topicMessages(device)) == 2 })
	_, after, _, _ := f.broker.snapshot()
	if len(after) != len(before)+1 {
		t.Fatalf("connections: %d before the drop, %d after", len(before), len(after))
	}
	// Saving the settings again starts a new session, which must not show
	// the refusal or the drop from before.
	_, beforeRevoke, _, _ := f.broker.snapshot()
	f.p.Revoke(true)
	waitFor(t, "the session after the change", 5*time.Second, func() bool {
		_, c, _, _ := f.broker.snapshot()
		return len(c) > len(beforeRevoke) && f.p.Status().State == "connected"
	})
	if s := f.p.Status(); s.LastError != "" || s.LastErrorAt != nil {
		t.Fatalf("a new session shows the old session's error: %+v", s)
	}
}

// The publisher subscribes to nothing. A message the broker pushes anyway
// ends that connection, unacknowledged and unread; the publisher connects
// again and keeps publishing as before.
func TestDropsAConnectionOnWhichTheBrokerSends(t *testing.T) {
	for _, tc := range []struct {
		name   string
		packet []byte
	}{
		// QoS 0 to "cmd/reboot", payload "now".
		{"PUBLISH", []byte{0x30, 15, 0x00, 0x0a, 'c', 'm', 'd', '/', 'r', 'e', 'b', 'o', 'o', 't', 'n', 'o', 'w'}},
		// The library would answer this with PUBCOMP, which the fake
		// broker records as a violation.
		{"PUBREL", []byte{0x62, 0x02, 0x00, 0x01}},
		// A PINGRESP nobody asked for could otherwise pass for the answer
		// to the next PINGREQ, the one that confirms a retained clear.
		{"unasked PINGRESP", []byte{0xd0, 0x00}},
	} {
		t.Run(tc.name, func(t *testing.T) { testDropsAConnectionOnWhichTheBrokerSends(t, tc.packet) })
	}
}

func testDropsAConnectionOnWhichTheBrokerSends(t *testing.T, packet []byte) {
	f := newFixture(t, true)
	f.broker.push.Store(&packet)
	f.run(t)
	device := testPrefix + "/devices/1/state"
	waitFor(t, "the second connection", 5*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) == 2
	})
	waitFor(t, "the device state on it", 5*time.Second, func() bool { return len(f.broker.topicMessages(device)) >= 1 })
	f.setStatus(1, "offline")
	f.p.DevicePolled(1)
	waitFor(t, "the changed state", 5*time.Second, func() bool {
		messages := f.broker.topicMessages(device)
		return len(messages) > 0 && strings.Contains(string(messages[len(messages)-1].payload), `"offline"`)
	})
	if _, connects, _, _ := f.broker.snapshot(); len(connects) != 2 {
		t.Fatalf("connections: %d", len(connects))
	}
}

// Only the OpenWrt release number leaves the controller. The build revision
// after it is dropped, so a router-supplied suffix shaped like a MAC address
// never reaches the broker, and any other description sends nothing.
func TestFirmwareVersionSendsTheReleaseNumberOnly(t *testing.T) {
	for release, want := range map[string]string{
		"OpenWrt 24.10.0 r28427-6df0e3d02a":   "24.10.0",
		"OpenWrt 23.05.5 r24106-aabbccddeeff": "23.05.5",
		"OpenWrt SNAPSHOT r28000-0123456789":  "SNAPSHOT",
		"OpenWrt 24.10.0-rc4":                 "24.10.0-rc4",
		"OpenWrt 24.10.0 aa:bb:cc:dd:ee:ff":   "",
		"OpenWrt 24.10.0 r1-aabbccddeeff00":   "",
		"Alice's router 1.0":                  "",
		"":                                    "",
	} {
		got := FirmwareVersion(release)
		if (want == "") != (got == nil) || (got != nil && *got != want) {
			t.Errorf("FirmwareVersion(%q) = %v, want %q", release, got, want)
		}
	}
}

// The connection test uses its own client identifier, so a running session
// is not displaced, and sends nothing at all unless publishing is on.
func TestConnectionTestSendsNothingWhileOff(t *testing.T) {
	f := newFixture(t, false)
	result := f.p.Test(context.Background(), f.p.Generation(), testConfig(), false)
	if result.State != "connected" || result.Error != "" {
		t.Fatalf("test while off: %+v", result)
	}
	_, connects, messages, _ := f.broker.snapshot()
	if len(connects) != 1 || connects[0].clientID == testConfig().ClientID || len(connects[0].clientID) > 23 ||
		connects[0].willTopic != "" || len(messages) != 0 {
		t.Fatalf("test while off: connects %+v, %d messages", connects, len(messages))
	}

	result = f.p.Test(context.Background(), f.p.Generation(), testConfig(), true)
	if result.State != "published" || result.Topic != testPrefix+"/test" {
		t.Fatalf("test while on: %+v", result)
	}
	waitFor(t, "the test message", 5*time.Second, func() bool { return len(f.broker.topicMessages(testPrefix+"/test")) == 1 })

	f.broker.refuse.Store(4) // bad user name or password
	if result := f.p.Test(context.Background(), f.p.Generation(), testConfig(), true); result.State != "failed" || result.Error == "" {
		t.Fatalf("refused test: %+v", result)
	}
}

// A connection test stuck on a broker that never answers CONNECT ends as
// soon as the controller closes (Close, from CloseAdmission), far inside the
// HTTP drain, and no test can start after that.
func TestCloseCutsAStalledConnectionTest(t *testing.T) {
	f := newFixture(t, false)
	f.p.IOTimeout = 30 * time.Second
	dialled := make(chan struct{})
	f.p.Dial = func(context.Context, integrations.MQTTConfig, func(net.Conn) error) (net.Conn, error) {
		client, server := net.Pipe()
		t.Cleanup(func() { server.Close() })
		go func() { _, _ = io.Copy(io.Discard, server) }() // reads CONNECT, never answers
		close(dialled)
		return client, nil
	}
	done := make(chan TestResult, 1)
	go func() { done <- f.p.Test(context.Background(), f.p.Generation(), testConfig(), true) }()
	<-dialled
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	f.p.Close()
	select {
	case result := <-done:
		if result.State != "failed" {
			t.Fatalf("test after Close: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close left the connection test waiting on the broker")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Close took %v to end the test", took)
	}
	if result := f.p.Test(context.Background(), f.p.Generation(), testConfig(), true); result.State != "failed" {
		t.Fatalf("a test started after Close: %+v", result)
	}
}

// A broker that stops answering PINGREQ costs the connection: the publisher
// closes it after its I/O timeout and connects again with a clean session,
// rather than publishing into a connection nobody answers.
func TestUnansweredPingEndsTheConnection(t *testing.T) {
	f := newFixture(t, true)
	f.broker.silentPing.Store(true)
	f.p.PingEvery, f.p.IOTimeout = 100*time.Millisecond, 300*time.Millisecond
	f.run(t)
	waitFor(t, "a ping", 5*time.Second, func() bool {
		f.broker.mu.Lock()
		defer f.broker.mu.Unlock()
		return f.broker.pings > 0
	})
	waitFor(t, "the reconnect", 5*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) >= 2
	})
	_, connects, _, _ := f.broker.snapshot()
	for i, c := range connects {
		if !c.cleanSession {
			t.Fatalf("connection %d resumed a session: %+v", i, c)
		}
	}
	if status := f.broker.topicMessages(testPrefix + "/status"); len(status) < 2 || !status[1].will {
		t.Fatalf("the dropped connection did not end in the will: %+v", status)
	}
}

func TestUnansweredPingEndsConnectionWhilePublishing(t *testing.T) {
	f := newFixture(t, true)
	f.broker.silentPing.Store(true)
	f.p.PingEvery, f.p.IOTimeout = 200*time.Millisecond, 100*time.Millisecond
	// Keep publish timestamps exact so the old last-publish shortcut always skips.
	f.p.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	f.run(t)
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-ticker.C:
				f.setStatus(1, []string{"online", "offline"}[i%2])
				f.p.DevicePolled(1)
			}
		}
	}()
	defer func() { close(done); <-stopped }()
	waitFor(t, "reconnect during steady publishes", 3*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) >= 2
	})
	if got := len(f.broker.topicMessages(testPrefix + "/devices/1/state")); got < 2 {
		t.Fatalf("steady traffic sent %d state messages", got)
	}
}

// Each PINGREQ allows one PINGRESP: a broker that answers twice loses the
// connection, and the publisher connects again.
func TestASecondPingAnswerEndsTheConnection(t *testing.T) {
	f := newFixture(t, true)
	f.broker.doublePong.Store(true)
	f.p.PingEvery = 50 * time.Millisecond
	f.run(t)
	waitFor(t, "the reconnect", 5*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) >= 2
	})
}

// A retained clear counts as done only when the broker has answered the
// PINGREQ sent after it. A connection lost before that answer leaves the
// device recorded, and the next connection clears it again.
func TestAClearWithoutAPingAnswerIsKept(t *testing.T) {
	f := newFixture(t, true)
	f.retained = []int64{1, 7}
	f.broker.silentPing.Store(true)
	f.p.IOTimeout = 300 * time.Millisecond
	f.run(t)
	gone := testPrefix + "/devices/7/state"
	waitFor(t, "a clear and its lost connection", 5*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(f.broker.topicMessages(gone)) >= 1 && len(connects) >= 2
	})
	f.mu.Lock()
	kept := slices.Contains(f.retained, 7)
	f.mu.Unlock()
	if !kept {
		t.Fatal("the clear was recorded without the broker's answer")
	}
	f.broker.silentPing.Store(false)
	waitFor(t, "the record after an answered clear", 5*time.Second, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !slices.Contains(f.retained, 7)
	})
}

// A change cuts a connection stuck in its TLS handshake at once: the TCP
// connection is closed before Revoke returns, not whenever the cancelled
// handshake gets round to it, and nothing is written after the ClientHello.
func TestRevokeClosesAPausedTLSHandshake(t *testing.T) {
	f := newFixture(t, true)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			accepted <- conn
		}
	}()
	f.p.Dial = func(ctx context.Context, config integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error) {
		var d net.Dialer
		raw, err := d.DialContext(ctx, "tcp", ln.Addr().String())
		if err != nil {
			return nil, err
		}
		if err := hold(raw); err != nil {
			raw.Close()
			return nil, err
		}
		secure := tls.Client(raw, &tls.Config{ServerName: "broker.example.test"})
		// Waits for a ServerHello that never comes, until it is cut.
		if err := secure.HandshakeContext(context.WithoutCancel(ctx)); err != nil {
			return nil, err
		}
		return secure, nil
	}
	f.run(t)
	server := <-accepted
	defer server.Close()
	r := bufio.NewReader(server)
	if first, err := r.ReadByte(); err != nil || first != 0x16 { // a TLS handshake record
		t.Fatalf("first byte %#x, %v", first, err)
	}
	_ = server.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	for {
		if _, err := r.ReadByte(); err != nil {
			break // the ClientHello is read; nothing follows it
		}
	}
	f.setEnabled(false)
	// Closed before Revoke returned: the read sees the end at once.
	_ = server.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := r.ReadByte(); !errors.Is(err, io.EOF) && !isReset(err) {
		t.Fatalf("the handshake's connection was still open after Revoke: %v", err)
	}
}

func isReset(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && !op.Timeout()
}

// A change ends the old connection's wait on an unanswered PING at once, so
// the new setting's connection starts without waiting out the I/O timeout.
func TestRevokeEndsAPendingPing(t *testing.T) {
	f := newFixture(t, true)
	f.broker.silentPing.Store(true)
	f.p.PingEvery, f.p.IOTimeout = 50*time.Millisecond, 30*time.Second
	f.run(t)
	waitFor(t, "a ping", 5*time.Second, func() bool {
		f.broker.mu.Lock()
		defer f.broker.mu.Unlock()
		return f.broker.pings > 0
	})
	f.broker.silentPing.Store(false)
	f.mu.Lock()
	f.revision++
	f.mu.Unlock()
	f.p.Revoke(true)
	waitFor(t, "the new setting's connection", 2*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) >= 2 && f.p.Status().State == "connected"
	})
}
