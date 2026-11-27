package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// WireGuard peers (Phase 33), read-only. The polls carry the three wg reads
// every collector.WireGuardInterval (collector/wireguard.go); this keeps the
// last read of each device in RAM, reports it judged against the owner's
// per-peer thresholds, and writes a handshake event when a thresholded
// peer's latest handshake crosses its threshold, but only while the device
// has an enabled WireGuard stale-handshake rule. With no rule no peer is
// judged and nothing is written.

// Handshake events: the roadmap's connect and disconnect events, named for
// what is seen. A handshake older than the threshold is not proof the
// tunnel is down, nor is a new one proof it carries traffic.
const (
	wireGuardStaleEvent   = "wireguard.peer.handshake_stale"
	wireGuardResumedEvent = "wireguard.peer.handshake_resumed"
)

type heldWireGuard struct {
	read         *collector.WireGuardRead
	at           time.Time // the poll that carried read
	mac          string    // the router that answered it: an ID can be reused
	pollFailedAt time.Time // the last poll that failed as a whole
	// failure is how that poll failed: the controller never put the question
	// (collector.PollNotMade), the router did not return the batch
	// (PollUnanswered), or it did but a required answer was refused or
	// unreadable (PollAnswered).
	failure collector.PollOutcome
	// stale is, per thresholded peer (series key), whether its handshake
	// was past the threshold at the last read judged with a rule on, and
	// against which threshold revision. A peer gets its first entry, and a
	// changed threshold its new one, silently, so starting, a new threshold
	// or a new rule never writes an event about a state nobody saw change.
	stale map[string]staleMark
}

type wireGuardStore struct {
	mu   sync.Mutex
	byID map[int64]*heldWireGuard
	// ruleGen counts saved changes to a device's WireGuard rules. A read
	// judged under one generation writes no event once it has moved: a rule
	// disabled and re-enabled, edited or deleted between two reads starts
	// from what the next read shows, never from the old baseline.
	ruleGen map[int64]uint64
}

// ruleChanged moves the device's rule generation and drops its baseline.
func (m *wireGuardStore) ruleChanged(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ruleGen == nil {
		m.ruleGen = map[int64]uint64{}
	}
	m.ruleGen[id]++
	if h := m.byID[id]; h != nil {
		h.stale = nil
	}
}

func (m *wireGuardStore) generation(id int64) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ruleGen[id]
}

// put keeps a poll's WireGuard read. A failed poll only marks the held read
// as no longer current. A poll of a different router under the same ID (a
// removed device's ID reused) drops what was held for the old one first.
func (m *wireGuardStore) put(s collector.Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[s.DeviceID]
	if !s.OK() && errors.Is(s.Err, context.Canceled) {
		return
	}
	if !s.OK() || s.WireGuard != nil {
		if h == nil || !strings.EqualFold(h.mac, s.MAC) {
			if m.byID == nil {
				m.byID = map[int64]*heldWireGuard{}
			}
			h = &heldWireGuard{mac: s.MAC}
			m.byID[s.DeviceID] = h
		}
	}
	if !s.OK() {
		// With no read yet this still counts: a first attempt that fails is
		// "unavailable", not "not read yet".
		h.pollFailedAt, h.failure = s.At, s.Outcome()
		return
	}
	if s.WireGuard != nil {
		h.read, h.at = s.WireGuard, s.At
	}
}

func (m *wireGuardStore) get(id int64) (heldWireGuard, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[id]
	if h == nil {
		return heldWireGuard{}, false
	}
	return *h, true
}

func (m *wireGuardStore) forget(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, id)
}

// transitions records each judged peer's stale state and returns the peers
// whose state changed since the last judged read. ruleOn false forgets every
// state, so a rule created later starts from what it first sees; so does a
// rule change since gen was taken, before the rules were read.
func (m *wireGuardStore) transitions(id int64, at time.Time, views []api.WireGuardInterfaceView, ruleOn bool, gen uint64) []wireGuardChange {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[id]
	if h == nil || !h.at.Equal(at) {
		return nil // a newer read, or a forgotten device, since
	}
	if !ruleOn || m.ruleGen[id] != gen {
		h.stale = nil
		return nil
	}
	next := map[string]staleMark{}
	var out []wireGuardChange
	for _, iface := range views {
		for _, p := range iface.Peers {
			var stale bool
			switch p.Judgement {
			case "past", "never":
				stale = true
			case "within":
			default:
				// Off or unknown: not judged, so no state to change from.
				continue
			}
			mark := staleMark{stale: stale, revision: p.SettingRevision}
			next[p.SeriesKey] = mark
			// A changed threshold re-seeds silently: the same handshake
			// judged against a new limit is not a handshake event.
			if was, seen := h.stale[p.SeriesKey]; seen && was.revision == mark.revision && was.stale != stale {
				out = append(out, wireGuardChange{iface: iface.Name, peer: p, stale: stale})
			}
		}
	}
	h.stale = next
	return out
}

// staleMark is a judged peer's state and the threshold revision it was
// judged against.
type staleMark struct {
	stale    bool
	revision int64
}

type wireGuardChange struct {
	iface string
	peer  api.WireGuardPeerView
	stale bool
}

// recordWireGuard keeps a poll's WireGuard read and writes the handshake
// events it shows. Runs on the sink goroutine; only a poll that carried
// the reads touches the store. Whether a rule is on, the peers' change and
// the events are decided and written under the alert manager's lock, so a
// rule disabled or deleted is either seen before this read is judged or
// takes effect after its events are written, never in between.
func (d *Daemon) recordWireGuard(ctx context.Context, s collector.Snapshot) {
	d.wireGuard.put(s)
	if !s.OK() || s.WireGuard == nil || s.WireGuard.State == collector.WireGuardUnavailable {
		// An unavailable read changes no peer's state: the next good read
		// is compared with the last good one.
		return
	}
	err := d.withAlertRules(ctx, func(rules []alerts.RuleRecord) error {
		gen := d.wireGuard.generation(s.DeviceID)
		ruleOn := wireGuardRuleOn(rules, s.DeviceID, s.MAC)
		var views []api.WireGuardInterfaceView
		if ruleOn {
			settings, err := d.Store.WireGuardPeerSettings(ctx, s.DeviceID)
			if err != nil {
				return fmt.Errorf("read WireGuard peer thresholds: %w", err)
			}
			views = api.WireGuardPeerViews(s.WireGuard, s.At.Unix(), settings)
		}
		id := s.DeviceID
		for _, c := range d.wireGuard.transitions(id, s.At, views, ruleOn, gen) {
			e := store.Event{TS: s.At.Unix(), DeviceID: &id, Category: "device", Severity: "info", Event: wireGuardResumedEvent,
				Detail: map[string]any{"interface": c.iface, "public_key": c.peer.PublicKey,
					"stale_after_min": *c.peer.StaleAfterMin, "handshake_age_s": c.peer.HandshakeAgeS,
					"summary": "The peer's latest handshake is within its threshold again. A handshake is not proof the tunnel carries traffic."}}
			if c.stale {
				e.Severity, e.Event = "warning", wireGuardStaleEvent
				e.Detail.(map[string]any)["summary"] = c.peer.JudgementReason +
					". This is not proof the tunnel is down: a peer with no traffic does not handshake."
			}
			if err := d.Store.LogEvent(ctx, e); err != nil {
				d.Log.Error("could not persist WireGuard handshake event", "device", s.MAC, "err", err)
			}
		}
		return nil
	})
	if err != nil {
		d.Log.Warn("could not judge WireGuard handshake events", "device", s.MAC, "err", err)
	}
}

// withAlertRules runs fn with the stored alert rules, under the alert
// manager's lock when there is one (there is none before the API is built,
// and then nothing can change a rule).
func (d *Daemon) withAlertRules(ctx context.Context, fn func([]alerts.RuleRecord) error) error {
	if d.api != nil && d.api.Alerts != nil {
		return d.api.Alerts.WithRules(ctx, fn)
	}
	state, err := d.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	return fn(state.Rules)
}

// wireGuardRuleOn reports an enabled wireguard_stale rule saved for this
// device: its ID and the MAC it was saved for, so a rule left by a removed
// device never opts in the device that reuses its ID.
func wireGuardRuleOn(rules []alerts.RuleRecord, deviceID int64, mac string) bool {
	for _, r := range rules {
		if r.Condition == alerts.WireGuardStale && r.DeviceID == deviceID && r.Enabled && strings.EqualFold(r.TargetIdentity, mac) {
			return true
		}
	}
	return false
}

// wireGuardRuleActive is wireGuardRuleOn for the report. It reads the
// stored rules directly, never through the alert manager, whose evaluation
// holds its lock while it asks WireGuardPeersReport for evidence.
func (d *Daemon) wireGuardRuleActive(ctx context.Context, deviceID int64, mac string) (bool, error) {
	state, err := d.Store.LoadAlertState(ctx)
	if err != nil {
		return false, err
	}
	return wireGuardRuleOn(state.Rules, deviceID, mac), nil
}

// wireGuardStaleAfter is how old a read may be and still be shown and
// judged.
const wireGuardStaleAfter = collector.WireGuardStaleAfter

// WireGuardPeersReport is GET /api/v1/devices/{id}/wireguard: the last read,
// from memory. It contacts no router.
func (d *Daemon) WireGuardPeersReport(ctx context.Context, deviceID int64) (*api.WireGuardPeersResult, error) {
	dev, err := d.Store.DeviceByID(ctx, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, api.ErrNoSuchDevice
	}
	if err != nil {
		return nil, err
	}
	out := &api.WireGuardPeersResult{
		DeviceID: dev.ID, DeviceName: dev.Name, DeviceMAC: dev.MAC, Paused: dev.Paused(),
		IntervalSeconds:   int(collector.WireGuardInterval / time.Second),
		StaleAfterSeconds: int(wireGuardStaleAfter / time.Second),
		Interfaces:        []api.WireGuardInterfaceView{},
	}
	if out.RuleActive, err = d.wireGuardRuleActive(ctx, dev.ID, dev.MAC); err != nil {
		return nil, err
	}
	interval := fmt.Sprintf("%d minutes", int(collector.WireGuardInterval/time.Minute))
	h, held := d.wireGuard.get(dev.ID)
	// What is held was read from the router this row names, or it is not
	// this device's: an ID freed by a removal and reused before the old
	// router's read was forgotten never shows one router's peers on another.
	held = held && strings.EqualFold(h.mac, dev.MAC)
	switch {
	case !dev.Adopted():
		out.State, out.Reason = "not_read", "This device is not adopted, so the controller does not read it."
		return out, nil
	case dev.Paused():
		out.State, out.Reason = "not_read", "Polling of this device is paused, so WireGuard is not read."
		return out, nil
	case !held:
		out.State, out.Reason = "not_read", "The controller has not read WireGuard on this router since it started. "+
			"It reads it every "+interval+" with a poll."
		return out, nil
	case h.read == nil:
		// Only failed polls so far.
		out.State, out.Reason = "unavailable", wireGuardPollFailure(h.failure, "there is no WireGuard read yet")+
			" It tries again every "+interval+"."
		return out, nil
	}
	at := h.at.Unix()
	out.ReadAt = &at
	switch {
	case h.pollFailedAt.After(h.at):
		out.State, out.Reason = "unavailable", wireGuardPollFailure(h.failure, "the last WireGuard read is not current")
		return out, nil
	case time.Since(h.at) > wireGuardStaleAfter:
		out.State, out.Reason = "unavailable", fmt.Sprintf("The last WireGuard read is more than %d minutes old.",
			int(wireGuardStaleAfter/time.Minute))
		return out, nil
	}
	out.State, out.Reason = string(h.read.State), sentence(h.read.Reason)
	if h.read.State == collector.WireGuardUnavailable {
		return out, nil
	}
	out.FreshForSeconds = int((wireGuardStaleAfter - time.Since(h.at)) / time.Second)
	settings, err := d.Store.WireGuardPeerSettings(ctx, dev.ID)
	if err != nil {
		return nil, err
	}
	out.Interfaces = api.WireGuardPeerViews(h.read, at, settings)
	return out, nil
}

// sentence capitalises a collector reason and ends it with a full stop.
func sentence(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	if r[len(r)-1] != '.' {
		r = append(r, '.')
	}
	return string(r)
}

// wireGuardPollFailure says why the last poll gave no WireGuard read, then
// what follows from it.
func wireGuardPollFailure(how collector.PollOutcome, so string) string {
	switch how {
	case collector.PollNotMade:
		return "The controller could not make its last poll of this router, so " + so + "."
	case collector.PollAnswered:
		return "The router answered the last poll, but an answer the poll needs was refused or could not be read, so " + so + "."
	}
	return "The router did not answer the last poll, so " + so + "."
}
