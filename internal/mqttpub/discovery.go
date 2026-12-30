package mqttpub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/pascaldekloe/mqtt"
)

// Home Assistant MQTT discovery (D31, Phase 20). Each adopted router, and
// the controller, is one Home Assistant device announced by one retained
// device discovery message, as described at
// https://www.home-assistant.io/integrations/mqtt/#discovery-messages:
// the topic is <discovery_prefix>/device/<object_id>/config, the payload
// holds the device ("dev"), origin ("o") and components ("cmps") mappings,
// every component has a platform ("p") and a unique_id, and an empty
// retained payload on the topic removes the device's components. The
// messages describe only the topics publishing already sends: a router's
// state, the internet state and the alert transitions. They carry no name
// the owner gave: a router is "oonfeeWRT router <number>".
//
// Home Assistant's own advice is to send discovery again on its birth
// message, which would need a subscription; the publisher never subscribes,
// so it uses the documented alternative of retaining the discovery messages.

// controllerKey is the controller's entry in the retained discovery record.
const controllerKey = integrations.MQTTDiscoveryControllerKey

// discoveryOrigin is the "o" mapping, required in a device discovery message.
var discoveryOrigin = map[string]string{"name": "oonfeeWRT"}

// discoveryEntry is one Home Assistant device: the controller (id 0), or one
// adoption of the router id.
type discoveryEntry struct {
	id  int64
	key string
}

// routerKey is the discovery key of one adoption of a router: its number and
// the random token written when it was adopted. A rename keeps it, so every
// entity stays where it was. SQLite gives a removed router's number to the
// next router added, even in the same second, but that adoption has its own
// token: it never inherits the removed router's entities.
func routerKey(id int64, token string) string {
	return "router_" + strconv.FormatInt(id, 10) + "_" + token
}

// discoveryObjectID is the object_id of key's discovery topic, and its
// device identifier. Both parts stay within the [a-zA-Z0-9_-] Home
// Assistant allows.
func discoveryObjectID(node, key string) string {
	return "oonfeewrt_" + node + "_" + key
}

// DiscoveryTopic is the device discovery topic of key under prefix.
func DiscoveryTopic(prefix, node, key string) string {
	return prefix + "/device/" + discoveryObjectID(node, key) + "/config"
}

// Templates turn the published JSON into what each platform reads. "None"
// sets the entity to unknown: a router state other than online or offline,
// and an internet measurement that is not fresh, which publishing still
// sends with its last observed value and time.
const (
	routerStatusTemplate = "{% if value_json.status == 'online' %}ON{% elif value_json.status == 'offline' %}OFF{% else %}None{% endif %}"
	reachableTemplate    = "{% if value_json.reachable.status != 'fresh' or value_json.reachable.value is none %}None" +
		"{% elif value_json.reachable.value > 0 %}ON{% else %}OFF{% endif %}"
	alertTemplate = "{{ {'event_type': value_json.event, 'condition': value_json.condition, 'urgency': value_json.urgency} | to_json }}"
)

// freshTemplate reads field's value only while it is fresh.
func freshTemplate(field string) string {
	return "{% if value_json." + field + ".status == 'fresh' and value_json." + field + ".value is not none %}{{ value_json." +
		field + ".value }}{% else %}None{% endif %}"
}

type discoveryDevice struct {
	IDs  []string `json:"ids"`
	Name string   `json:"name"`
}

type discoveryComponent struct {
	Platform    string   `json:"p"`
	Name        string   `json:"name"`
	UniqueID    string   `json:"uniq_id"`
	StateTopic  string   `json:"stat_t,omitempty"`
	Template    string   `json:"val_tpl"`
	DeviceClass string   `json:"dev_cla,omitempty"`
	StateClass  string   `json:"stat_cla,omitempty"`
	Unit        string   `json:"unit_of_meas,omitempty"`
	Category    string   `json:"ent_cat,omitempty"`
	EventTypes  []string `json:"evt_typ,omitempty"`
}

type discoveryMessage struct {
	Device       discoveryDevice               `json:"dev"`
	Origin       map[string]string             `json:"o"`
	Availability string                        `json:"avty_t"`
	StateTopic   string                        `json:"stat_t,omitempty"`
	Components   map[string]discoveryComponent `json:"cmps"`
}

// discoveryPayload is entry's device discovery message for a publisher
// whose topics are under prefix. Availability follows the status topic:
// "online" once connected, "offline" from the broker's will.
func discoveryPayload(prefix, node string, entry discoveryEntry) ([]byte, error) {
	id := discoveryObjectID(node, entry.key)
	topics := Topics(prefix)
	msg := discoveryMessage{Origin: discoveryOrigin, Availability: topics.Status}
	component := func(key string, c discoveryComponent) {
		c.UniqueID = id + "_" + key
		msg.Components[key] = c
	}
	msg.Components = map[string]discoveryComponent{}
	if entry.key == controllerKey {
		msg.Device = discoveryDevice{IDs: []string{id}, Name: "oonfeeWRT controller"}
		metric := func(key, name, field, class, unit string) {
			component(key, discoveryComponent{Platform: "sensor", Name: name, StateTopic: topics.WAN,
				Template: freshTemplate(field), DeviceClass: class, StateClass: "measurement", Unit: unit})
		}
		component("internet", discoveryComponent{Platform: "binary_sensor", Name: "Internet", StateTopic: topics.WAN,
			Template: reachableTemplate, DeviceClass: "connectivity"})
		metric("latency", "Internet latency", "latency_ms", "duration", "ms")
		metric("loss", "Packet loss", "loss_pct", "", "%")
		metric("download", "Download", "download_bps", "data_rate", "B/s")
		metric("upload", "Upload", "upload_bps", "data_rate", "B/s")
		// Alerts are not retained, and Home Assistant discards replayed
		// retained events anyway.
		component("alerts", discoveryComponent{Platform: "event", Name: "Alerts", StateTopic: topics.Alerts,
			Template: alertTemplate, EventTypes: []string{"firing", "resolved"}})
	} else {
		msg.Device = discoveryDevice{IDs: []string{id}, Name: "oonfeeWRT router " + strconv.FormatInt(entry.id, 10)}
		msg.StateTopic = deviceTopic(prefix, entry.id)
		component("status", discoveryComponent{Platform: "binary_sensor", Name: "Status", Template: routerStatusTemplate,
			DeviceClass: "connectivity"})
		component("wireless_clients", discoveryComponent{Platform: "sensor", Name: "Wireless clients",
			Template: "{{ value_json.wireless_clients }}", StateClass: "measurement"})
		component("firmware", discoveryComponent{Platform: "sensor", Name: "Firmware",
			Template: "{{ value_json.firmware_version }}", Category: "diagnostic"})
	}
	return json.Marshal(msg)
}

// discoveryActive reports whether discovery messages are sent: discovery is
// on and nothing is recorded under another prefix still to be cleared.
func (d *destination) discoveryActive() bool {
	return d.discovery && d.discoveryRecorded == d.discoveryPrefix
}

// discoveryEntries is the discovery entry of each router in page that has a
// valid adoption token. The store writes one with every adoption; a row
// without one has no identifier that could not be inherited, so it is left
// unannounced rather than given one.
func (d *destination) discoveryEntries(page []Device) []discoveryEntry {
	out := make([]discoveryEntry, 0, len(page))
	for _, dev := range page {
		key := routerKey(dev.ID, dev.DiscoveryToken)
		if integrations.ValidMQTTDiscoveryKey(key) {
			out = append(out, discoveryEntry{id: dev.ID, key: key})
		}
	}
	return out
}

// withState keeps the entries whose router's state was sent on this
// connection (sent is reset on every connection). A router whose state could
// not be recorded, with the state record full, is not announced: Home
// Assistant would otherwise read a removed router's state kept under the same
// number.
func withState(entries []discoveryEntry, sent map[int64][32]byte) []discoveryEntry {
	return slices.DeleteFunc(entries, func(e discoveryEntry) bool {
		_, ok := sent[e.id]
		return !ok
	})
}

// sendDiscovery publishes, retained, the discovery message of each entry
// whose message changed since this connection last sent it. As with device
// states, an entry is recorded before its message is first sent.
func (p *Publisher) sendDiscovery(ctx context.Context, gen uint64, client *mqtt.Client, dest *destination,
	entries []discoveryEntry, discoverySent map[string][32]byte) error {
	if !dest.discoveryActive() {
		return nil
	}
	type outgoing struct {
		key     string
		payload []byte
		sum     [32]byte
	}
	var out []outgoing
	var added []string
	for _, entry := range entries {
		payload, err := discoveryPayload(dest.prefix, dest.node, entry)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(payload)
		if prev, ok := discoverySent[entry.key]; ok && prev == sum {
			continue
		}
		if _, ok := dest.discoveryRetained[entry.key]; !ok {
			if len(dest.discoveryRetained)+len(added) > DeviceQueueLimit {
				continue
			}
			added = append(added, entry.key)
		}
		out = append(out, outgoing{entry.key, payload, sum})
	}
	if len(added) > 0 {
		next := make(map[string]struct{}, len(dest.discoveryRetained)+len(added))
		for key := range dest.discoveryRetained {
			next[key] = struct{}{}
		}
		for _, key := range added {
			next[key] = struct{}{}
		}
		if err := p.recordDiscovery(ctx, gen, dest, dest.discoveryPrefix, next); err != nil {
			return fmt.Errorf("%w: %w", errNotRecorded, err)
		}
	}
	for _, o := range out {
		if err := p.publish(ctx, gen, client, DiscoveryTopic(dest.discoveryPrefix, dest.node, o.key), o.payload, true); err != nil {
			return err
		}
		discoverySent[o.key] = o.sum
	}
	return nil
}

// clearReplaced clears the discovery message of every recorded earlier
// adoption of a router in page, before that router's own message and state
// are sent: a router added under a removed router's number then never feeds
// the removed router's entities, even when the removal happened while the
// broker was away.
func (p *Publisher) clearReplaced(ctx context.Context, gen uint64, l *link, client *mqtt.Client, dest *destination,
	page []Device, discoverySent map[string][32]byte) error {
	if !dest.discoveryActive() || len(page) == 0 {
		return nil
	}
	current := make(map[int64]string, len(page))
	for _, e := range dest.discoveryEntries(page) {
		current[e.id] = e.key
	}
	var stale []string
	for key := range dest.discoveryRetained {
		if id, ok := integrations.MQTTDiscoveryKeyDevice(key); ok {
			if now, polled := current[id]; polled && now != key {
				stale = append(stale, key)
			}
		}
	}
	return p.clearDiscoveryKeys(ctx, gen, l, client, dest, stale, discoverySent)
}

// clearDiscoveryKeys empties the discovery topic of each key under the
// recorded prefix, so Home Assistant removes those devices, and drops them
// from the record once the broker answered a PING sent after the clears;
// until then they stay recorded and are cleared again at the next sweep.
func (p *Publisher) clearDiscoveryKeys(ctx context.Context, gen uint64, l *link, client *mqtt.Client, dest *destination,
	keys []string, discoverySent map[string][32]byte) error {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	for _, key := range keys {
		if err := p.publish(ctx, gen, client, DiscoveryTopic(dest.discoveryRecorded, dest.node, key), nil, true); err != nil {
			p.markAll(gen)
			return err
		}
		delete(discoverySent, key)
	}
	if err := p.ping(ctx, l, client, true); err != nil {
		p.markAll(gen)
		return err
	}
	kept := make(map[string]struct{}, len(dest.discoveryRetained))
	for key := range dest.discoveryRetained {
		if !slices.Contains(keys, key) {
			kept[key] = struct{}{}
		}
	}
	if err := p.recordDiscovery(ctx, gen, dest, dest.discoveryRecorded, kept); err != nil {
		if p.revoked(gen) || ctx.Err() != nil {
			return errRevoked
		}
		if p.Log != nil {
			p.Log.Warn("MQTT retained discovery messages could not be recorded", "err", err)
		}
	}
	return nil
}

// clearDiscovery empties, with empty retained messages, every recorded
// discovery topic once discovery is off or its prefix changed, so Home
// Assistant removes those devices. The record is emptied only after the
// broker answered a PING sent after the clears; until then nothing new is
// announced, and the clears are sent again at the next sweep.
func (p *Publisher) clearDiscovery(ctx context.Context, gen uint64, l *link, client *mqtt.Client, dest *destination,
	discoverySent map[string][32]byte) error {
	if !dest.discovery && len(dest.discoveryRetained) == 0 || dest.discoveryActive() {
		return nil
	}
	next := ""
	if dest.discovery {
		next = dest.discoveryPrefix
	}
	if len(dest.discoveryRetained) > 0 {
		keys := make([]string, 0, len(dest.discoveryRetained))
		for key := range dest.discoveryRetained {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			if err := p.publish(ctx, gen, client, DiscoveryTopic(dest.discoveryRecorded, dest.node, key), nil, true); err != nil {
				p.markAll(gen)
				return err
			}
		}
		if err := p.ping(ctx, l, client, true); err != nil {
			p.markAll(gen)
			return err
		}
	}
	clear(discoverySent)
	if err := p.recordDiscovery(ctx, gen, dest, next, map[string]struct{}{}); err != nil {
		if p.revoked(gen) || ctx.Err() != nil {
			return errRevoked
		}
		if p.Log != nil {
			p.Log.Warn("MQTT retained discovery messages could not be recorded", "err", err)
		}
	}
	return nil
}

// recordDiscovery saves which keys have a discovery message retained under
// prefix, and on success makes it the destination's record. It fails once
// gen is revoked or the stored setting has moved on.
func (p *Publisher) recordDiscovery(ctx context.Context, gen uint64, dest *destination, prefix string,
	retained map[string]struct{}) error {
	if p.revoked(gen) {
		return errRevoked
	}
	if p.DiscoveryRetained != nil {
		keys := make([]string, 0, len(retained))
		for key := range retained {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		rctx, cancel := context.WithTimeout(ctx, p.IOTimeout)
		err := p.DiscoveryRetained(rctx, dest.revision, prefix, keys)
		cancel()
		if err != nil {
			return err
		}
	}
	dest.discoveryRecorded, dest.discoveryRetained = prefix, retained
	return nil
}
