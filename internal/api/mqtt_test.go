package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

const mqttPasswordSentinel = "BROKER-PASSWORD-SENTINEL"

func mqttRequest(revision any) map[string]any {
	return map[string]any{"host": "mqtt.home.example", "port": 8883, "tls": true, "username": "publisher",
		"password": mqttPasswordSentinel, "topic_prefix": "home/net", "expected_revision": revision}
}

// The broker is the owner's to set, off until turned on, and each change
// (save, on, off, remove) leaves one audit record that never holds the
// broker password; a request that changes nothing leaves none.
func TestMQTTSettingIsOwnerOnlyOffByDefaultAndAudited(t *testing.T) {
	h := newHarness(t)
	h.setup()
	v := h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil))
	if v["configured"] != false || v["enabled"] != false || len(v["disclosure"].([]any)) == 0 {
		t.Fatalf("default setting: %v", v)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true, "expected_revision": 0}); w.Code != http.StatusConflict {
		t.Fatalf("turned on with no broker: %d %s", w.Code, w.Body)
	}

	w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), mqttPasswordSentinel) {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	v = h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil))
	if v["configured"] != true || v["enabled"] != false || v["has_password"] != true || v["topic_prefix"] != "home/net" {
		t.Fatalf("saved setting: %v", v)
	}
	var blob []byte
	if err := h.db.SQL().QueryRow(`SELECT config_enc FROM controller_mqtt_config WHERE id=1`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte(mqttPasswordSentinel)) || bytes.Contains(blob, []byte("mqtt.home.example")) {
		t.Fatal("the broker settings are stored in the clear")
	}
	clientID := v["client_id"]

	// Saving the same thing again changes nothing and records nothing.
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(v["revision"])); w.Code != http.StatusOK || h.json(w)["changed"] != false {
		t.Fatalf("unchanged save: %d %s", w.Code, w.Body)
	}

	// An edit that keeps the broker may leave the password out and keeps
	// the client identifier; one that changes the broker may not.
	edit := mqttRequest(v["revision"])
	delete(edit, "password")
	edit["topic_prefix"] = "home/routers"
	w = h.do(http.MethodPost, "/api/v1/integrations/mqtt", edit)
	saved := h.json(w)
	if w.Code != http.StatusOK || saved["client_id"] != clientID || saved["changed"] != true {
		t.Fatalf("same-broker edit: %d %s", w.Code, w.Body)
	}
	edit["host"], edit["expected_revision"] = "other.home.example", saved["revision"]
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", edit); w.Code != http.StatusBadRequest {
		t.Fatalf("saved password sent to a different broker: %d %s", w.Code, w.Body)
	}

	revision := saved["revision"]
	for _, enabled := range []bool{true, true, false, false} {
		w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": enabled, "expected_revision": revision})
		if w.Code != http.StatusOK {
			t.Fatalf("set %v: %d %s", enabled, w.Code, w.Body)
		}
		revision = h.json(w)["revision"]
	}
	if w := h.do(http.MethodDelete, "/api/v1/integrations/mqtt", nil); w.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil)); v["configured"] != false || v["enabled"] != false {
		t.Fatalf("after removal: %v", v)
	}
	for event, want := range map[string]int{store.MQTTConfiguredEvent: 2, store.MQTTEnabledEvent: 1,
		store.MQTTDisabledEvent: 1, store.MQTTRemovedEvent: 1} {
		if n := h.auditCount(event); n != want {
			t.Errorf("%s records = %d, want %d", event, n, want)
		}
	}
	var leaked int
	if err := h.db.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM events WHERE detail_json LIKE ?`, "%"+mqttPasswordSentinel+"%").Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("audit rows holding the broker password: %d %v", leaked, err)
	}
}

// A save from a form opened before another change (including turning
// publishing on, or removing the broker) is refused and changes nothing, so
// it cannot silently undo what happened meanwhile.
func TestMQTTSaveFromAnOutdatedFormIsRefused(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", map[string]any{"host": "mqtt.home.example", "port": 1883}); w.Code != http.StatusBadRequest {
		t.Fatalf("save without expected_revision: %d %s", w.Code, w.Body)
	}
	opened := h.json(h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)))["revision"]
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)); w.Code != http.StatusConflict {
		t.Fatalf("a second first save: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true, "expected_revision": opened}); w.Code != http.StatusOK {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	stale := mqttRequest(opened)
	stale["topic_prefix"] = "home/stale"
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", stale); w.Code != http.StatusConflict || h.json(w)["code"] != "stale" {
		t.Fatalf("save from before turning on: %d %s", w.Code, w.Body)
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil)); v["topic_prefix"] != "home/net" || v["enabled"] != true {
		t.Fatalf("the stale save changed the setting: %v", v)
	}
	if n := h.auditCount(store.MQTTConfiguredEvent); n != 1 {
		t.Fatalf("configured records = %d", n)
	}
}

// Turning publishing on, and testing, act on the broker the Owner was shown:
// once another change has saved a different one, both are refused as stale
// before the broker is contacted, and nothing is turned on or recorded.
// Turning off is never refused.
func TestMQTTOnAndTestFromAnOutdatedFormAreRefused(t *testing.T) {
	h := newHarness(t)
	h.setup()
	var dials atomic.Int32
	h.srv.MQTT.Dial = func(context.Context, integrations.MQTTConfig, func(net.Conn) error) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("no broker in this test")
	}
	shown := h.json(h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)))["revision"]
	other := mqttRequest(shown)
	other["host"] = "other.home.example"
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", other); w.Code != http.StatusOK {
		t.Fatalf("save the other broker: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true}); w.Code != http.StatusBadRequest {
		t.Fatalf("on without expected_revision: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true, "expected_revision": shown}); w.Code != http.StatusConflict || h.json(w)["code"] != "stale" {
		t.Fatalf("on from before the other broker was saved: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt/test", map[string]any{"expected_revision": shown}); w.Code != http.StatusConflict || h.json(w)["code"] != "stale" {
		t.Fatalf("test from before the other broker was saved: %d %s", w.Code, w.Body)
	}
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt/test", map[string]any{}); w.Code != http.StatusBadRequest {
		t.Fatalf("test without expected_revision: %d %s", w.Code, w.Body)
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("a refused request dialled the broker %d times", n)
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil)); v["enabled"] != false {
		t.Fatalf("publishing turned on: %v", v)
	}
	if n := h.auditCount(store.MQTTEnabledEvent); n != 0 {
		t.Fatalf("enabled records = %d", n)
	}
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": false, "expected_revision": shown}); w.Code != http.StatusOK {
		t.Fatalf("off from an outdated form: %d %s", w.Code, w.Body)
	}
}

// Turning publishing on needs a password confirmation that still holds when
// the change commits; a stale one changes and records nothing.
func TestMQTTOnNeedsRecentConfirmation(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	h.setup()
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	now = now.Add(reauthValidity + time.Second)
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true, "expected_revision": 1}); w.Code != http.StatusPreconditionRequired {
		t.Fatalf("on with a stale confirmation: %d %s", w.Code, w.Body)
	}
	if n := h.auditCount(store.MQTTEnabledEvent); n != 0 {
		t.Fatalf("enabled records = %d", n)
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil)); v["enabled"] != false {
		t.Fatalf("setting: %v", v)
	}
}

// A change, even one that finds nothing to change, is not answered while an
// earlier change is still between its store write and cutting the old
// connection: otherwise a second "off" could be acknowledged while the first
// one's connection still sends.
func TestMQTTChangesWaitForAnEarlierChangeToCut(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	for _, change := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": false}},
		{http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(-1)},
		{http.MethodDelete, "/api/v1/integrations/mqtt", nil},
	} {
		h.srv.mqttChange <- struct{}{} // an earlier change, not yet cut
		answered := make(chan int, 1)
		go func() { answered <- h.do(change.method, change.path, change.body).Code }()
		select {
		case code := <-answered:
			<-h.srv.mqttChange
			t.Fatalf("%s %s answered %d during an earlier change", change.method, change.path, code)
		case <-time.After(150 * time.Millisecond):
		}
		<-h.srv.mqttChange
		select {
		case <-answered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s %s never answered", change.method, change.path)
		}
	}

	// A request that ends while waiting changes nothing and records nothing.
	h.srv.mqttChange <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	req := h.request(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": false}).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.mux.ServeHTTP(w, req); close(done) }()
	cancel()
	<-done
	<-h.srv.mqttChange
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a request that ended while waiting: %d %s", w.Code, w.Body)
	}
}

// stalledWriter is a client that stops reading: writing the answer blocks.
type stalledWriter struct {
	*httptest.ResponseRecorder
	release chan struct{}
}

func (s stalledWriter) Write(b []byte) (int, error) {
	<-s.release
	return s.ResponseRecorder.Write(b)
}

// A change whose answer cannot be written does not hold up the next change:
// turning off still goes through while an earlier change's client stalls.
func TestMQTTChangeIsNotHeldByASlowResponse(t *testing.T) {
	h := newHarness(t)
	h.setup()
	saved := h.json(h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)))
	stalled := stalledWriter{httptest.NewRecorder(), make(chan struct{})}
	defer close(stalled.release)
	go h.mux.ServeHTTP(stalled, h.request(http.MethodPut, "/api/v1/integrations/mqtt/enabled",
		map[string]any{"enabled": true, "expected_revision": saved["revision"]}))
	deadline := time.Now().Add(5 * time.Second)
	for h.auditCount(store.MQTTEnabledEvent) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("turning on never committed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": false})
	}()
	select {
	case w := <-answered:
		if w.Code != http.StatusOK || h.json(w)["enabled"] != false {
			t.Fatalf("off: %d %s", w.Code, w.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("turning off waited on an earlier change's stalled answer")
	}
}

func TestMQTTRefusesRestrictedBrokers(t *testing.T) {
	h := newHarness(t)
	h.setup()
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "localhost.", "mqtt://broker", "broker:1883", "[::1]"} {
		request := mqttRequest(0)
		request["host"] = host
		if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", request); w.Code != http.StatusBadRequest {
			t.Errorf("broker %q accepted: %d %s", host, w.Code, w.Body)
		}
	}
	request := mqttRequest(0)
	request["topic_prefix"] = "home/#"
	if w := h.do(http.MethodPost, "/api/v1/integrations/mqtt", request); w.Code != http.StatusBadRequest {
		t.Errorf("wildcard prefix accepted: %d", w.Code)
	}
}

// Alerts go out by number: no rule name (the owner's words, which usually
// name the client), no router name, no MAC, and a client alert names no
// device either.
func TestMQTTAlertsCarryNoNames(t *testing.T) {
	value := 1.0
	resolved := int64(200)
	out := mqttAlerts([]alerts.Incident{
		{ID: 1, RuleID: 4, RuleName: "Alice's phone offline", DeviceID: 3, DeviceName: "aa:bb:cc:dd:ee:01", Condition: alerts.ClientOffline,
			Category: "client", Urgency: "info", State: "firing", StartedAt: 100, Value: &value},
		{ID: 2, RuleID: 5, RuleName: "Office AP offline", DeviceID: 3, DeviceName: "office-ap", Condition: "device_offline",
			Category: "device", Urgency: "critical", State: "resolved", StartedAt: 100, ResolvedAt: &resolved},
		{ID: 3, RuleID: 6, RuleName: "Bob's AP offline", DeviceID: 9, DeviceName: "02:00:00:00:00:09", Condition: "device_offline",
			Category: "device", Urgency: "critical", State: "firing", StartedAt: 100},
	}, time.Unix(300, 0))
	blob, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"Alice", "Bob", "Office", "office-ap", "aa:bb:cc:dd:ee:01", "02:00:00:00:00:09"} {
		if strings.Contains(string(blob), leak) {
			t.Fatalf("%q published: %s", leak, blob)
		}
	}
	if out[0].Subject != "client" || out[0].Event != "firing" || out[0].DeviceID != nil {
		t.Fatalf("client alert: %+v", out[0])
	}
	if out[1].Subject != "device" || out[1].Event != "resolved" || out[1].DeviceID == nil || *out[1].DeviceID != 3 {
		t.Fatalf("device alert: %+v", out[1])
	}
}

// Discovery is its own switch: off when publishing is turned on, and each
// change to it (on, off, a new prefix) leaves one audit record; a request
// that changes nothing leaves none. Turning it on needs a saved broker and
// the revision the owner was shown; turning it off is never stale.
func TestMQTTDiscoveryIsOffByDefaultAndAudited(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.MQTT.Dial = func(context.Context, integrations.MQTTConfig, func(net.Conn) error) (net.Conn, error) {
		return nil, errors.New("no broker in this test")
	}
	discovery := func(enabled bool, prefix string, revision any) *httptest.ResponseRecorder {
		return h.do(http.MethodPut, "/api/v1/integrations/mqtt/discovery",
			map[string]any{"enabled": enabled, "prefix": prefix, "expected_revision": revision})
	}
	if w := discovery(true, "", 0); w.Code != http.StatusConflict {
		t.Fatalf("on with no broker: %d %s", w.Code, w.Body)
	}
	saved := h.json(h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)))
	on := h.json(h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true, "expected_revision": saved["revision"]}))
	if d := on["discovery"].(map[string]any); d["enabled"] != false || d["prefix"] != "homeassistant" {
		t.Fatalf("discovery with publishing on: %v", d)
	}
	if w := discovery(true, "", saved["revision"]); w.Code != http.StatusConflict || h.json(w)["code"] != "stale" {
		t.Fatalf("on from before publishing was turned on: %d %s", w.Code, w.Body)
	}
	if w := discovery(true, "home/#", on["revision"]); w.Code != http.StatusBadRequest {
		t.Fatalf("wildcard prefix: %d %s", w.Code, w.Body)
	}
	w := discovery(true, "", on["revision"])
	enabled := h.json(w)
	if w.Code != http.StatusOK || enabled["changed"] != true || enabled["discovery"].(map[string]any)["enabled"] != true {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	if w := discovery(true, "homeassistant", enabled["revision"]); w.Code != http.StatusOK || h.json(w)["changed"] != false {
		t.Fatalf("unchanged: %d %s", w.Code, w.Body)
	}
	w = discovery(true, "ha/test", enabled["revision"])
	moved := h.json(w)
	if w.Code != http.StatusOK || moved["discovery"].(map[string]any)["topic"] != "ha/test/device/+/config" {
		t.Fatalf("new prefix: %d %s", w.Code, w.Body)
	}
	if w := discovery(false, "ha/test", 0); w.Code != http.StatusOK || h.json(w)["discovery"].(map[string]any)["enabled"] != false {
		t.Fatalf("off from an outdated form: %d %s", w.Code, w.Body)
	}
	for event, want := range map[string]int{store.MQTTDiscoveryEnabledEvent: 1, store.MQTTDiscoveryDisabledEvent: 1,
		store.MQTTDiscoveryPrefixEvent: 1} {
		if n := h.auditCount(event); n != want {
			t.Errorf("%s records = %d, want %d", event, n, want)
		}
	}
	if v := h.json(h.do(http.MethodGet, "/api/v1/integrations/mqtt", nil)); v["enabled"] != true {
		t.Fatalf("turning discovery off turned publishing off: %v", v)
	}
}

// pipeBroker accepts the publisher's connections over net.Pipe, answers
// CONNECT and PINGREQ, and records every PUBLISH in order.
type pipeBroker struct {
	mu       sync.Mutex
	messages []pipeMessage
	conns    []net.Conn
}

type pipeMessage struct {
	topic   string
	payload []byte
}

func (b *pipeBroker) dial(_ context.Context, _ integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error) {
	client, server := net.Pipe()
	if err := hold(client); err != nil {
		client.Close()
		server.Close()
		return nil, err
	}
	b.mu.Lock()
	b.conns = append(b.conns, server)
	b.mu.Unlock()
	go b.serve(server)
	return client, nil
}

func (b *pipeBroker) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		first, err := r.ReadByte()
		if err != nil {
			return
		}
		length, shift := 0, 0
		for {
			c, err := r.ReadByte()
			if err != nil {
				return
			}
			length |= int(c&0x7f) << shift
			if c&0x80 == 0 {
				break
			}
			shift += 7
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		switch first >> 4 {
		case 1: // CONNECT
			if _, err := conn.Write([]byte{0x20, 2, 0, 0}); err != nil {
				return
			}
		case 3: // PUBLISH at QoS 0: topic, then payload
			n := int(body[0])<<8 | int(body[1])
			b.mu.Lock()
			b.messages = append(b.messages, pipeMessage{string(body[2 : 2+n]), body[2+n:]})
			b.mu.Unlock()
		case 12: // PINGREQ
			if _, err := conn.Write([]byte{0xd0, 0}); err != nil {
				return
			}
		case 14: // DISCONNECT
			return
		}
	}
}

func (b *pipeBroker) on(topic string) []pipeMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []pipeMessage
	for _, m := range b.messages {
		if m.topic == topic {
			out = append(out, m)
		}
	}
	return out
}

func (b *pipeBroker) dropAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.conns {
		c.Close()
	}
}

// A router renamed through the API keeps its Home Assistant device and
// entities: its discovery topic and message, sent again on the next
// connection, are the same as before, and neither name is ever sent.
func TestMQTTDiscoveryKeepsEntitiesAcrossARename(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("Alice's office AP", true, nil)
	broker := &pipeBroker{}
	h.srv.MQTT.Dial = broker.dial
	h.srv.MQTT.ReconnectMin, h.srv.MQTT.ReconnectMax = 20*time.Millisecond, 200*time.Millisecond
	saved := h.json(h.do(http.MethodPost, "/api/v1/integrations/mqtt", mqttRequest(0)))
	on := h.json(h.do(http.MethodPut, "/api/v1/integrations/mqtt/enabled", map[string]any{"enabled": true, "expected_revision": saved["revision"]}))
	if w := h.do(http.MethodPut, "/api/v1/integrations/mqtt/discovery",
		map[string]any{"enabled": true, "prefix": "", "expected_revision": on["revision"]}); w.Code != http.StatusOK {
		t.Fatalf("discovery on: %d %s", w.Code, w.Body)
	}
	setting, err := h.db.LoadMQTTSetting(context.Background())
	if err != nil || setting.DiscoveryNode == "" {
		t.Fatalf("setting: %+v %v", setting, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.srv.MQTT.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	// The router's discovery topic carries its number and an adoption token.
	routerPrefix := fmt.Sprintf("homeassistant/device/oonfeewrt_%s_router_%d_", setting.DiscoveryNode, dev.ID)
	find := func() string {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		for _, m := range broker.messages {
			if strings.HasPrefix(m.topic, routerPrefix) && strings.HasSuffix(m.topic, "/config") {
				return m.topic
			}
		}
		return ""
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait("the discovery message", func() bool { return find() != "" })
	topic := find()
	object := strings.TrimSuffix(strings.TrimPrefix(topic, "homeassistant/device/"), "/config")
	before := broker.on(topic)[0].payload

	if w := h.do(http.MethodPost, fmt.Sprintf("/api/v1/devices/%d/name", dev.ID), map[string]string{"name": "Bob's den AP"}); w.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", w.Code, w.Body)
	}
	broker.dropAll()
	wait("the discovery message again", func() bool { return len(broker.on(topic)) == 2 })
	if after := broker.on(topic)[1].payload; !bytes.Equal(after, before) {
		t.Fatalf("the discovery message changed with the rename:\n%s\n%s", before, after)
	}
	var got struct {
		Dev struct {
			IDs []string `json:"ids"`
		} `json:"dev"`
	}
	if err := json.Unmarshal(before, &got); err != nil || len(got.Dev.IDs) != 1 || got.Dev.IDs[0] != object {
		t.Fatalf("device identifiers: %s %v", before, err)
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	for _, m := range broker.messages {
		for _, leak := range []string{"Alice", "Bob", dev.MAC, dev.Host} {
			if strings.Contains(string(m.payload), leak) || strings.Contains(m.topic, leak) {
				t.Fatalf("%q published on %s: %s", leak, m.topic, m.payload)
			}
		}
	}
}
