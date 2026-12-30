package mqttpub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testNode = "0a1b2c3d4e5f"

// setDiscovery changes discovery as the API does: a new revision, and the
// old setting's connections reloaded.
func (f *fixture) setDiscovery(on bool, prefix string) {
	f.mu.Lock()
	f.discovery, f.discoveryPrefix = on, prefix
	f.revision++
	enabled := f.enabled
	f.mu.Unlock()
	f.p.Reload(enabled)
}

func (f *fixture) setDevices(devices ...Device) {
	f.mu.Lock()
	f.devices = devices
	f.mu.Unlock()
}

func (f *fixture) records() (retained []int64, discoveryPrefix string, discovery []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.retained), f.discoveryRecorded, slices.Clone(f.discoveryRetained)
}

func router(id int64) Device {
	return Device{ID: id, Role: "ap", Functions: []string{"ap"}, Status: "online", FirmwareVersion: ptr("24.10.0"), DiscoveryToken: fmt.Sprintf("%016x", 1000+id)}
}

func keyOf(d Device) string { return routerKey(d.ID, d.DiscoveryToken) }

func routerTopic(prefix string, d Device) string { return DiscoveryTopic(prefix, testNode, keyOf(d)) }

func controllerTopic(prefix string) string { return DiscoveryTopic(prefix, testNode, controllerKey) }

// recordOf is the discovery record expected with the controller and devices
// announced.
func recordOf(devices ...Device) []string {
	out := []string{controllerKey}
	for _, d := range devices {
		out = append(out, keyOf(d))
	}
	slices.Sort(out)
	return out
}

// discoveryMessages are the messages the broker received on any topic
// under prefix.
func discoveryMessages(b *fakeBroker, prefix string) []message {
	_, _, messages, _ := b.snapshot()
	var out []message
	for _, m := range messages {
		if strings.HasPrefix(m.topic, prefix+"/") {
			out = append(out, m)
		}
	}
	return out
}

func indexOf(messages []message, topic string, empty bool) int {
	for i, m := range messages {
		if m.topic == topic && (len(m.payload) == 0) == empty {
			return i
		}
	}
	return -1
}

// With discovery off, the default even while publishing is on, nothing is
// sent under the discovery prefix: not on connect, not on a sweep, not after
// a reconnect, not for a new router.
func TestDiscoveryOffPublishesNoDiscoveryTopic(t *testing.T) {
	f := newFixture(t, true)
	f.setDevices(router(1), router(2))
	f.run(t)
	waitFor(t, "both device states", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(deviceTopic(testPrefix, 2))) == 1
	})
	f.broker.dropAll()
	waitFor(t, "the second connection", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(deviceTopic(testPrefix, 1))) == 2
	})
	f.setDevices(router(1), router(2), router(3))
	f.p.Refresh()
	waitFor(t, "the new router's state", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(deviceTopic(testPrefix, 3))) == 1
	})
	f.alert(sampleAlert(1))
	waitFor(t, "the alert", 5*time.Second, func() bool { return len(f.broker.topicMessages(testPrefix+"/alerts")) == 1 })
	_, _, messages, _ := f.broker.snapshot()
	for _, m := range messages {
		if strings.HasPrefix(m.topic, "homeassistant/") || strings.HasSuffix(m.topic, "/config") {
			t.Fatalf("a discovery topic was published with discovery off: %s", m.topic)
		}
	}
	if _, recorded, discovery := f.records(); recorded != "" || len(discovery) != 0 {
		t.Fatalf("discovery recorded with discovery off: %q %v", recorded, discovery)
	}
}

// With discovery on, the controller and every adopted router are announced,
// retained, on every connection, under identifiers made from the controller's
// node and the router's adoption. A router no longer adopted has its
// discovery message cleared, before its state, and a newly adopted one is
// announced.
func TestDiscoveryAnnouncesOnConnectAndClearsAnUnadoptedRouter(t *testing.T) {
	f := newFixture(t, true)
	f.discovery = true
	f.setDevices(router(1), router(2))
	f.run(t)
	controller := controllerTopic("homeassistant")
	r1, r2 := routerTopic("homeassistant", router(1)), routerTopic("homeassistant", router(2))
	waitFor(t, "the discovery messages", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(controller)) == 1 && len(f.broker.topicMessages(r2)) == 1 &&
			len(f.broker.topicMessages(deviceTopic(testPrefix, 2))) == 1
	})

	for _, c := range []struct {
		topic, id, stateTopic string
		components            []string
	}{
		{controller, "oonfeewrt_" + testNode + "_controller", "", []string{"internet", "latency", "loss", "download", "upload", "alerts"}},
		{r1, "oonfeewrt_" + testNode + "_" + keyOf(router(1)), deviceTopic(testPrefix, 1), []string{"status", "wireless_clients", "firmware"}},
	} {
		m := f.broker.topicMessages(c.topic)[0]
		var got struct {
			Dev struct {
				IDs  []string `json:"ids"`
				Name string   `json:"name"`
			} `json:"dev"`
			O     map[string]string         `json:"o"`
			Avty  string                    `json:"avty_t"`
			State string                    `json:"stat_t"`
			Cmps  map[string]map[string]any `json:"cmps"`
		}
		if err := json.Unmarshal(m.payload, &got); err != nil || !m.retain {
			t.Fatalf("%s: %s retained=%v: %v", c.topic, m.payload, m.retain, err)
		}
		if !slices.Equal(got.Dev.IDs, []string{c.id}) || got.O["name"] == "" || got.Avty != testPrefix+"/status" || got.State != c.stateTopic {
			t.Fatalf("%s: %s", c.topic, m.payload)
		}
		keys := make([]string, 0, len(got.Cmps))
		for key, component := range got.Cmps {
			keys = append(keys, key)
			if component["p"] == "" || component["uniq_id"] != c.id+"_"+key {
				t.Fatalf("%s component %s: %v", c.topic, key, component)
			}
		}
		slices.Sort(keys)
		want := slices.Clone(c.components)
		slices.Sort(want)
		if !slices.Equal(keys, want) {
			t.Fatalf("%s components %v, want %v", c.topic, keys, want)
		}
	}
	if _, recorded, discovery := f.records(); recorded != "homeassistant" || !slices.Equal(discovery, recordOf(router(1), router(2))) {
		t.Fatalf("discovery record: %q %v", recorded, discovery)
	}

	// Retained and sent again on the next connection.
	f.broker.dropAll()
	waitFor(t, "the discovery messages again", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(controller)) == 2 && len(f.broker.topicMessages(r1)) == 2 &&
			len(f.broker.topicMessages(r2)) == 2
	})

	// Router 2 is un-adopted.
	f.setDevices(router(1))
	f.p.Refresh()
	waitFor(t, "router 2 cleared", 5*time.Second, func() bool {
		retained, _, discovery := f.records()
		return slices.Equal(discovery, recordOf(router(1))) && slices.Equal(retained, []int64{1})
	})
	_, _, messages, _ := f.broker.snapshot()
	clearDiscovery, clearState := indexOf(messages, r2, true), indexOf(messages, deviceTopic(testPrefix, 2), true)
	if clearDiscovery < 0 || clearState < 0 || clearDiscovery > clearState || !messages[clearDiscovery].retain {
		t.Fatalf("router 2 clears: discovery at %d, state at %d", clearDiscovery, clearState)
	}
	if n := len(f.broker.topicMessages(controller)); n != 2 || indexOf(messages, controller, true) >= 0 || indexOf(messages, r1, true) >= 0 {
		t.Fatalf("the controller or router 1 was cleared or announced again (%d controller messages)", n)
	}

	// Router 3 is adopted.
	f.setDevices(router(1), router(3))
	f.p.Refresh()
	waitFor(t, "router 3 announced", 5*time.Second, func() bool { return len(f.broker.topicMessages(routerTopic("homeassistant", router(3)))) == 1 })
	if _, _, discovery := f.records(); !slices.Equal(discovery, recordOf(router(1), router(3))) {
		t.Fatalf("discovery record after adoption: %v", discovery)
	}
}

// replacementOf is a different router given old's number, as SQLite does
// after an un-adopt, with a state of its own. Its adoption has its own token
// even when it was adopted in the same second (the store's test).
func replacementOf(old Device) Device {
	r := old
	r.DiscoveryToken = "fedcba9876543210"
	r.FirmwareVersion = ptr("23.05.5")
	return r
}

// checkReplacement waits for replacement to be announced in place of old,
// and checks the order the broker received: old's discovery message
// cleared, then replacement's own state retained under the shared number,
// then replacement's discovery message. Home Assistant, subscribing to the
// state topic once it reads the new message, never reads old's state.
func checkReplacement(t *testing.T, f *fixture, old, replacement Device) {
	t.Helper()
	oldTopic, newTopic := routerTopic("homeassistant", old), routerTopic("homeassistant", replacement)
	if newTopic == oldTopic {
		t.Fatal("the replacement has the removed router's discovery topic")
	}
	waitFor(t, "the replacement announced and the old one cleared", 5*time.Second, func() bool {
		_, _, discovery := f.records()
		return len(f.broker.topicMessages(newTopic)) == 1 && slices.Equal(discovery, recordOf(replacement))
	})
	_, _, messages, _ := f.broker.snapshot()
	cleared, announced := indexOf(messages, oldTopic, true), indexOf(messages, newTopic, false)
	ownState := -1
	for i, m := range messages {
		if m.topic == deviceTopic(testPrefix, replacement.ID) && bytes.Contains(m.payload, []byte(`"23.05.5"`)) {
			ownState = i
			break
		}
	}
	if cleared < 0 || !messages[cleared].retain || ownState < 0 || !messages[ownState].retain || cleared > ownState || ownState > announced {
		t.Fatalf("old discovery cleared at %d, replacement state at %d, replacement announced at %d", cleared, ownState, announced)
	}
}

// SQLite gives a removed router's number to the next router added. A router
// removed and replaced while nothing was connected has its discovery message
// cleared on the next connection, and the replacement gets its own
// identifiers, announced only after its own state.
func TestDiscoveryReplacementWhileOffGetsNewIdentifiers(t *testing.T) {
	f := newFixture(t, true)
	f.discovery = true
	old := router(1)
	f.setDevices(old)
	f.run(t)
	waitFor(t, "the old router announced", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(routerTopic("homeassistant", old))) == 1
	})

	f.setEnabled(false)
	waitFor(t, "publishing off", 5*time.Second, func() bool { return f.p.Status().State == "off" })
	replacement := replacementOf(old)
	f.setDevices(replacement)
	f.setEnabled(true)
	checkReplacement(t, f, old, replacement)
}

// The same while connected, through a poll of the replacement rather than
// a sweep.
func TestDiscoveryReplacementWhileConnectedGetsNewIdentifiers(t *testing.T) {
	f := newFixture(t, true)
	f.discovery = true
	old := router(1)
	f.setDevices(old)
	f.run(t)
	waitFor(t, "the old router announced", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(routerTopic("homeassistant", old))) == 1
	})
	replacement := replacementOf(old)
	f.setDevices(replacement)
	f.p.DevicePolled(replacement.ID)
	checkReplacement(t, f, old, replacement)
}

// With the state record full of routers since removed, a new router's state
// cannot be recorded, so it is not sent, and then it is not announced either:
// Home Assistant would otherwise read a removed router's state under its
// number. Once the sweep has cleared the removed routers, the next poll sends
// its state and only then its discovery message.
func TestDiscoveryWaitsForAStateTheRecordHadNoRoomFor(t *testing.T) {
	f := newFixture(t, true)
	f.discovery = true
	for id := int64(1); id <= DeviceQueueLimit; id++ {
		f.retained = append(f.retained, id)
	}
	added := router(DeviceQueueLimit + 1)
	f.setDevices(added)
	f.run(t)
	waitFor(t, "the removed routers cleared", 10*time.Second, func() bool {
		retained, _, _ := f.records()
		return len(retained) == 0
	})
	if n := len(f.broker.topicMessages(routerTopic("homeassistant", added))); n != 0 {
		t.Fatalf("announced %d times without its state", n)
	}
	if n := len(f.broker.topicMessages(deviceTopic(testPrefix, added.ID))); n != 0 {
		t.Fatalf("its state sent %d times without being recorded", n)
	}
	f.p.DevicePolled(added.ID)
	waitFor(t, "announced after the poll", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(routerTopic("homeassistant", added))) == 1
	})
	_, _, messages, _ := f.broker.snapshot()
	state, announced := indexOf(messages, deviceTopic(testPrefix, added.ID), false), indexOf(messages, routerTopic("homeassistant", added), false)
	if state < 0 || state > announced {
		t.Fatalf("state at %d, announced at %d", state, announced)
	}
}

// While discovery is on, alert transitions wait until the controller's
// discovery message, which holds their Alerts entity, is sent. A failed
// record write keeps it unsent; device states and the internet state still
// go out, and once the record can be written the next sweep announces the
// controller before the waiting transition.
func TestDiscoveryRecordFailureHoldsAlertsUntilTheControllerIsAnnounced(t *testing.T) {
	f := newFixture(t, true)
	f.discovery = true
	f.failDiscoveryRecord = true
	f.p.WAN = func(context.Context) (WAN, error) { return WAN{Freshness: "fresh"}, nil }
	f.run(t)
	waitFor(t, "the device and internet states", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(deviceTopic(testPrefix, 1))) == 1 && len(f.broker.topicMessages(Topics(testPrefix).WAN)) == 1
	})
	f.alert(sampleAlert(1))
	time.Sleep(200 * time.Millisecond)
	alerts := testPrefix + "/alerts"
	if n := len(f.broker.topicMessages(alerts)); n != 0 || f.p.Status().QueuedAlerts != 1 {
		t.Fatalf("%d alerts sent, %d queued, before the controller was announced", n, f.p.Status().QueuedAlerts)
	}
	if n := len(discoveryMessages(f.broker, "homeassistant")); n != 0 {
		t.Fatalf("%d discovery messages sent without a record", n)
	}

	f.mu.Lock()
	f.failDiscoveryRecord = false
	f.mu.Unlock()
	f.p.Refresh()
	waitFor(t, "the alert", 5*time.Second, func() bool { return len(f.broker.topicMessages(alerts)) == 1 })
	_, _, messages, _ := f.broker.snapshot()
	if announced, sent := indexOf(messages, controllerTopic("homeassistant"), false), indexOf(messages, alerts, false); announced < 0 || announced > sent {
		t.Fatalf("controller announced at %d, alert at %d", announced, sent)
	}
}

// Turning discovery on, off or moving its prefix keeps the alert
// transitions waiting for the broker, and the sinks already handed out; on
// the next connection the controller, with its Alerts entity, is announced
// before they are sent.
func TestDiscoveryChangeKeepsQueuedAlertsAndAnnouncesTheControllerFirst(t *testing.T) {
	f := newFixture(t, true)
	f.run(t)
	waitFor(t, "connected", 5*time.Second, func() bool { return f.p.Status().State == "connected" })
	f.broker.refuse.Store(3)
	f.broker.dropAll()
	waitFor(t, "retrying", 5*time.Second, func() bool { return f.p.Status().State == "retrying" })
	f.alert(sampleAlert(1))
	sink := f.p.AlertSink()
	if got := f.p.Status().QueuedAlerts; got != 1 || sink == nil {
		t.Fatalf("queued before the change: %d", got)
	}

	f.setDiscovery(true, "homeassistant")
	sink([]Alert{sampleAlert(2)})
	if got := f.p.Status().QueuedAlerts; got != 2 {
		t.Fatalf("queued after the change: %d, want 2", got)
	}
	f.broker.refuse.Store(0)
	alerts := testPrefix + "/alerts"
	waitFor(t, "both alerts", 5*time.Second, func() bool { return len(f.broker.topicMessages(alerts)) == 2 })
	_, _, messages, _ := f.broker.snapshot()
	if announced, first := indexOf(messages, controllerTopic("homeassistant"), false), indexOf(messages, alerts, false); announced < 0 || announced > first {
		t.Fatalf("controller announced at %d, first alert at %d", announced, first)
	}
}

// A WAN measurement that stops being fresh changes the published state even
// when its value does not, so the discovery templates, which read a value
// only while it is fresh, see the change.
func TestWANStateIsSentAgainWhenAMeasurementStopsBeingFresh(t *testing.T) {
	f := newFixture(t, true)
	var mu sync.Mutex
	value, asOf := 12.5, int64(1000)
	status := "fresh"
	f.p.WAN = func(context.Context) (WAN, error) {
		mu.Lock()
		defer mu.Unlock()
		m := WANMetric{Status: status, Value: &value, AsOf: &asOf}
		return WAN{Freshness: status, AsOf: &asOf, Reachable: m, LatencyMS: m, LossPct: m, DownloadBps: m, UploadBps: m}, nil
	}
	f.run(t)
	topic := Topics(testPrefix).WAN
	waitFor(t, "the fresh state", 5*time.Second, func() bool { return len(f.broker.topicMessages(topic)) == 1 })
	mu.Lock()
	status = "last_observed"
	mu.Unlock()
	f.p.Refresh()
	waitFor(t, "the last-observed state", 5*time.Second, func() bool { return len(f.broker.topicMessages(topic)) == 2 })
	var got WAN
	if err := json.Unmarshal(f.broker.topicMessages(topic)[1].payload, &got); err != nil ||
		got.LatencyMS.Status != "last_observed" || got.LatencyMS.Value == nil || *got.LatencyMS.Value != 12.5 {
		t.Fatalf("second WAN state: %+v %v", got, err)
	}
}

// A new discovery prefix clears every message under the old one and
// announces under the new; turning discovery off clears them all, including
// when it was turned off while publishing was off, as soon as publishing is
// on again. Afterwards nothing more is sent under either prefix.
func TestDiscoveryPrefixChangeAndOffClearWhatWasAnnounced(t *testing.T) {
	f := newFixture(t, true)
	f.discovery = true
	f.run(t)
	dev := f.devices[0]
	oldController, oldRouter := controllerTopic("homeassistant"), routerTopic("homeassistant", dev)
	waitFor(t, "the discovery messages", 5*time.Second, func() bool { return len(f.broker.topicMessages(oldRouter)) == 1 })

	f.setDiscovery(true, "ha/test")
	newController, newRouter := controllerTopic("ha/test"), routerTopic("ha/test", dev)
	waitFor(t, "the messages under the new prefix", 5*time.Second, func() bool {
		return len(f.broker.topicMessages(newController)) == 1 && len(f.broker.topicMessages(newRouter)) == 1
	})
	_, _, messages, _ := f.broker.snapshot()
	for _, topic := range []string{oldController, oldRouter} {
		cleared := indexOf(messages, topic, true)
		if cleared < 0 || !messages[cleared].retain || cleared > indexOf(messages, newController, false) {
			t.Fatalf("%s was not cleared before the new prefix was announced: %d", topic, cleared)
		}
	}
	if _, recorded, discovery := f.records(); recorded != "ha/test" || !slices.Equal(discovery, recordOf(dev)) {
		t.Fatalf("discovery record: %q %v", recorded, discovery)
	}

	// Off while publishing is off: nothing is connected to clear them.
	f.setEnabled(false)
	waitFor(t, "the will", 5*time.Second, func() bool { return f.p.Status().State == "off" })
	f.setDiscovery(false, "ha/test")
	if _, _, discovery := f.records(); len(discovery) != 2 {
		t.Fatalf("the record changed with publishing off: %v", discovery)
	}
	f.setEnabled(true)
	waitFor(t, "the clears", 5*time.Second, func() bool {
		_, recorded, discovery := f.records()
		return recorded == "" && len(discovery) == 0
	})
	for _, topic := range []string{newController, newRouter} {
		if got := f.broker.topicMessages(topic); len(got) != 2 || len(got[1].payload) != 0 || !got[1].retain {
			t.Fatalf("%s: %+v", topic, got)
		}
	}

	before := len(discoveryMessages(f.broker, "ha")) + len(discoveryMessages(f.broker, "homeassistant"))
	f.broker.dropAll()
	waitFor(t, "a later connection", 5*time.Second, func() bool {
		_, connects, _, _ := f.broker.snapshot()
		return len(connects) == 4 && f.p.Status().State == "connected"
	})
	f.p.Refresh()
	time.Sleep(200 * time.Millisecond)
	if after := len(discoveryMessages(f.broker, "ha")) + len(discoveryMessages(f.broker, "homeassistant")); after != before {
		t.Fatalf("%d discovery messages sent after discovery was turned off", after-before)
	}
}
