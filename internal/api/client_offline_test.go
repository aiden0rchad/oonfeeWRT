package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// A client rule exists only once an owner opts a client in, follows its MAC
// in the stored form, and refuses a randomised MAC with the reason.
func TestClientOfflineRuleIsOptInByGloballyUniqueMAC(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if list, err := h.srv.Alerts.List(context.Background()); err != nil || len(list.Rules) != 0 {
		t.Fatalf("rules before any opt-in: %+v %v", list.Rules, err)
	}
	rule := func(mac string) map[string]any {
		return map[string]any{"name": "Camera offline", "condition": alerts.ClientOffline, "device_id": 0, "mac": mac,
			"hold_seconds": alerts.ClientOfflineDefaultHold, "cooldown_seconds": 3600, "urgency": "warning", "enabled": true}
	}
	refused := h.do(http.MethodPost, "/api/v1/alerts/rules", rule("DA:A1:19:00:00:01"))
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "randomised") {
		t.Fatalf("randomised MAC: %d %s", refused.Code, refused.Body.String())
	}
	if zero := h.do(http.MethodPost, "/api/v1/alerts/rules", rule("00-00-00-00-00-00")); zero.Code != http.StatusBadRequest || !strings.Contains(zero.Body.String(), "all zeros") {
		t.Fatalf("all-zero MAC: %d %s", zero.Code, zero.Body.String())
	}
	created := h.do(http.MethodPost, "/api/v1/alerts/rules", rule("00:11:32:AA:BB:01"))
	if created.Code != http.StatusCreated {
		t.Fatalf("camera rule: %d %s", created.Code, created.Body.String())
	}
	list, _ := h.srv.Alerts.List(context.Background())
	if len(list.Rules) != 1 || list.Rules[0].MAC != "00:11:32:aa:bb:01" || list.Rules[0].Category != alerts.CategoryClient {
		t.Fatalf("stored rule: %+v", list.Rules)
	}
	if again := h.do(http.MethodPost, "/api/v1/alerts/rules", rule("00-11-32-aa-bb-01")); again.Code != http.StatusConflict {
		t.Fatalf("second rule for the same client: %d %s", again.Code, again.Body.String())
	}
}

// Seeded presence through the alert engine at the default hold: a phone that
// drops off Wi-Fi for 25 minutes while asleep never alerts, a client that
// leaves alerts once the 30-minute hold has passed, and an access point
// outage leaves the rule unknown, so its incident neither fires nor resolves
// until the AP can be read again.
func TestClientOfflineAlertSleepLeaveAndAPOutage(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	h.srv.Alerts.Now = func() time.Time { return now }
	seen := now.Unix()
	ap := h.seedDevice("hall-ap", true, &seen)
	h.fleet.tier[ap.ID] = collector.Baseline
	const mac = "00:11:32:aa:bb:02"
	if err := h.db.UpsertClients(ctx, []store.SeenClient{{MAC: mac, Name: "Pixel phone", Scope: store.ScopeLocal}}, now.Unix()); err != nil {
		t.Fatal(err)
	}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{"name": "Phone offline",
		"condition": alerts.ClientOffline, "mac": mac, "hold_seconds": alerts.ClientOfflineDefaultHold,
		"cooldown_seconds": 3600, "urgency": "warning", "enabled": true}); res.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", res.Code, res.Body.String())
	}
	// The rules list names the client by its stored name, for the Alerts target.
	if res := h.do(http.MethodGet, "/api/v1/alerts", nil); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"client_name":"Pixel phone"`) {
		t.Fatalf("rules list: %d %s", res.Code, res.Body.String())
	}

	// The AP's association list as the daemon keeps it: Seen is the last
	// proof, Current the proof in the set it holds now, Answered its last read.
	assoc := collector.ClientSighting{Source: topology.SourceAssociations}
	associated, apUp, blip := true, true, false
	tick := func() (alerts.RuleView, []alerts.Incident) {
		t.Helper()
		if apUp {
			if err := h.db.SetLastSeen(ctx, ap.ID, now.Add(-10*time.Second).Unix(), "ok"); err != nil {
				t.Fatal(err)
			}
			assoc.Answered, assoc.Current = now.Unix(), 0
			if associated {
				assoc.Seen, assoc.Current = now.Unix(), now.Unix()
			}
			// A focused poll saw it 20 s ago; this answer no longer lists it.
			if blip {
				assoc.Seen = now.Add(-20 * time.Second).Unix()
			}
		}
		h.fleet.mu.Lock()
		h.fleet.sightings[ap.ID] = map[string][]collector.ClientSighting{mac: {assoc}}
		h.fleet.mu.Unlock()
		if err := h.srv.Alerts.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		list, err := h.srv.Alerts.List(ctx)
		if err != nil || len(list.Rules) != 1 {
			t.Fatalf("list=%+v err=%v", list, err)
		}
		return list.Rules[0], list.Incidents
	}
	run := func(minutes int) (alerts.RuleView, []alerts.Incident) {
		t.Helper()
		var rule alerts.RuleView
		var incidents []alerts.Incident
		for range minutes {
			now = now.Add(time.Minute)
			rule, incidents = tick()
		}
		return rule, incidents
	}

	if rule, incidents := tick(); rule.State != "clear" || len(incidents) != 0 || !strings.Contains(rule.Reason, "hall-ap currently sees") {
		t.Fatalf("associated: %+v %+v", rule, incidents)
	}

	// Asleep and off Wi-Fi for 25 minutes: the association list answers
	// without it, so it is offline at once and pending through the hold,
	// then clear on waking without ever opening an incident.
	associated = false
	if rule, incidents := run(25); rule.State != "pending" || len(incidents) != 0 || !strings.Contains(rule.Reason, "hall-ap, which last saw it, can still be read") {
		t.Fatalf("asleep 25 minutes: %+v %+v", rule, incidents)
	}
	associated = true
	if rule, incidents := run(1); rule.State != "clear" || len(incidents) != 0 {
		t.Fatalf("woke: %+v %+v", rule, incidents)
	}

	// It wakes for a background sync and sleeps again between two
	// evaluations: the hold starts again from that sighting.
	associated = false
	run(20)
	blip = true
	run(1)
	blip = false
	if rule, incidents := run(29); rule.State != "pending" || len(incidents) != 0 {
		t.Fatalf("29 minutes after a sighting between evaluations: %+v %+v", rule, incidents)
	}
	associated = true
	if rule, incidents := run(1); rule.State != "clear" || len(incidents) != 0 {
		t.Fatalf("woke again: %+v %+v", rule, incidents)
	}

	// Really gone: the incident opens once the 30-minute hold has passed, in
	// the client category, named by client.
	associated = false
	if rule, incidents := run(30); rule.State != "pending" || len(incidents) != 0 {
		t.Fatalf("at the end of the hold: %+v %+v", rule, incidents)
	}
	rule, incidents := run(1)
	if rule.State != "firing" || len(incidents) != 1 || incidents[0].DeviceName != "Pixel phone" ||
		incidents[0].Category != alerts.CategoryClient || incidents[0].Urgency != alerts.UrgencyWarning || incidents[0].DeviceID != 0 {
		t.Fatalf("left: %+v %+v", rule, incidents)
	}

	// The AP stops answering, and the phone comes back where nobody can see
	// it: unknown, the incident stays open, nothing new opens.
	apUp = false
	if rule, incidents := run(3); rule.State != "unknown" || incidents[0].State != "firing" || len(incidents) != 1 ||
		!strings.Contains(rule.Reason, "hall-ap, which last saw this client, cannot be reached") {
		t.Fatalf("AP outage: %+v %+v", rule, incidents)
	}
	// The AP answers again and sees the phone: only now does it resolve.
	apUp, associated = true, true
	if rule, incidents := run(1); rule.State != "clear" || incidents[0].State != "resolved" {
		t.Fatalf("AP back with the phone: %+v %+v", rule, incidents)
	}

	// An hour of AP outage after the phone was last seen opens nothing: its
	// retained proof counts for the online window, then the rule is unknown.
	apUp = false
	if rule, incidents := run(60); rule.State != "unknown" || len(incidents) != 1 {
		t.Fatalf("outage with no proof: %+v %+v", rule, incidents)
	}
}

// A witness that answers but has not re-read the source that saw the client
// cannot say it left; a neighbour-table proof keeps the slower topology
// cadence.
func TestClientOfflineEvidenceNeedsAFreshReadFromEachWitness(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	recent := now.Add(-10 * time.Second).Unix()
	ap := h.seedDevice("attic-ap", true, &recent)
	gw := h.seedDevice("gw", true, &recent)
	h.fleet.tier[ap.ID], h.fleet.tier[gw.ID] = collector.Baseline, collector.Baseline
	devices := []*store.Device{ap, gw}
	const mac = "00:11:32:aa:bb:03"
	gone := now.Add(-20 * time.Minute).Unix()
	decide := func(byDevice map[int64][]collector.ClientSighting) alerts.Evidence {
		h.srv.clientWitnesses = witnessMemory{}
		h.fleet.sightings = map[int64]map[string][]collector.ClientSighting{}
		for id, s := range byDevice {
			h.fleet.sightings[id] = map[string][]collector.ClientSighting{mac: s}
		}
		return h.srv.clientOfflineEvidence(mac, "", devices, now)
	}
	if e := decide(nil); e.Known {
		t.Fatalf("never seen since start: %+v", e)
	}
	stale := collector.ClientSighting{Source: topology.SourceAssociations, Seen: gone, Answered: gone}
	if e := decide(map[int64][]collector.ClientSighting{ap.ID: {stale}}); e.Known || !strings.Contains(e.Reason, "Wi-Fi association list") {
		t.Fatalf("association list not read since: %+v", e)
	}
	answered := stale
	answered.Answered = now.Add(-time.Minute).Unix()
	arp := collector.ClientSighting{Source: topology.SourceNeighbors(4), Seen: gone, Answered: now.Add(-14 * time.Minute).Unix()}
	if e := decide(map[int64][]collector.ClientSighting{ap.ID: {answered}, gw.ID: {arp}}); !e.Known || e.Value != 1 || e.HoldFrom != gone ||
		!strings.Contains(e.Reason, "attic-ap") || !strings.Contains(e.Reason, "gw") || e.DeviceName != mac {
		t.Fatalf("both witnesses read since: %+v", e)
	}
	arp.Answered = gone
	if e := decide(map[int64][]collector.ClientSighting{ap.ID: {answered}, gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "gw has not read its IPv4 neighbour table") {
		t.Fatalf("neighbour table not read since: %+v", e)
	}
	// A current proof from a witness that can be read is presence, whatever
	// another witness says.
	arp.Seen, arp.Current, arp.Answered = now.Add(-2*time.Minute).Unix(), now.Add(-2*time.Minute).Unix(), now.Add(-2*time.Minute).Unix()
	if e := decide(map[int64][]collector.ClientSighting{ap.ID: {stale}, gw.ID: {arp}}); !e.Known || e.Value != 0 {
		t.Fatalf("current neighbour proof: %+v", e)
	}
	h.fleet.quiesced[ap.ID] = true
	if e := decide(map[int64][]collector.ClientSighting{ap.ID: {answered}}); e.Known || !strings.Contains(e.Reason, "not being polled") {
		t.Fatalf("quiesced witness: %+v", e)
	}
}

// A witness that cannot be read says nothing either way: a failed read just
// before the hold ends opens nothing, and a cached proof from an access point
// that stopped answering resolves nothing. A removed witness, a clock behind
// the evidence, and many witnesses with long names each stay within what the
// engine can store.
func TestClientOfflineEvidenceRefusesWhatAWitnessCannotSay(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	recent := now.Add(-10 * time.Second).Unix()
	ap := h.seedDevice("hall-ap", true, &recent)
	gw := h.seedDevice("gateway-router", true, &recent) // seedDevice derives the MAC from the name's length
	h.fleet.tier[ap.ID], h.fleet.tier[gw.ID] = collector.Baseline, collector.Baseline
	const mac = "00:11:32:aa:bb:04"
	seen := now.Add(-5 * time.Minute).Unix()
	read := now.Add(-30 * time.Second).Unix()
	assoc := collector.ClientSighting{Source: topology.SourceAssociations, Seen: seen, Answered: read}
	arp := collector.ClientSighting{Source: topology.SourceNeighbors(4), Seen: seen - 60, Answered: read}
	decide := func(devices []*store.Device, byDevice map[int64][]collector.ClientSighting) alerts.Evidence {
		h.fleet.mu.Lock()
		h.fleet.sightings = map[int64]map[string][]collector.ClientSighting{}
		for id, s := range byDevice {
			h.fleet.sightings[id] = map[string][]collector.ClientSighting{mac: s}
		}
		h.fleet.mu.Unlock()
		return h.srv.clientOfflineEvidence(mac, "Camera", devices, now)
	}
	both := []*store.Device{ap, gw}
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {assoc}, gw.ID: {arp}}); !e.Known || e.Value != 1 {
		t.Fatalf("both witnesses read since: %+v", e)
	}
	// The association list's next read fails: offline is no longer known.
	failed := assoc
	failed.Failed = now.Add(-5 * time.Second).Unix()
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {failed}, gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "could not read its Wi-Fi association list") {
		t.Fatalf("failed association read: %+v", e)
	}
	// The whole poll fails: the device is recorded in backoff.
	ap.PollState = "backoff"
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {assoc}, gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "hall-ap, which last saw this client, cannot be reached") {
		t.Fatalf("access point in backoff: %+v", e)
	}
	// Its last answer still lists the client: that proof resolves nothing.
	present := assoc
	present.Seen, present.Current, present.Answered = read, read, read
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {present}, gw.ID: {arp}}); e.Known {
		t.Fatalf("a cached proof from an access point in backoff counted: %+v", e)
	}
	ap.PollState = "baseline"
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {present}, gw.ID: {arp}}); !e.Known || e.Value != 0 {
		t.Fatalf("access point answering with the client: %+v", e)
	}

	// The access point is deleted or unadopted: the gateway's empty table
	// alone cannot say the client left.
	if e := decide([]*store.Device{gw}, map[int64][]collector.ClientSighting{gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "hall-ap, which last saw this client, is no longer managed") {
		t.Fatalf("removed witness: %+v", e)
	}
	// Added again under a new ID, it no longer holds what it saw.
	readded := *ap
	readded.ID = 99
	h.fleet.tier[readded.ID] = collector.Baseline
	if e := decide([]*store.Device{&readded, gw}, map[int64][]collector.ClientSighting{gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "added again") {
		t.Fatalf("re-added witness: %+v", e)
	}

	// A clock stepped back behind the evidence is not a reading.
	ahead := assoc
	ahead.Answered = now.Add(time.Hour).Unix()
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {ahead}, gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "later than the controller's clock") {
		t.Fatalf("future answer: %+v", e)
	}

	// The failed read recovers before the hold ends (a fresh evaluation
	// memory, as the earlier answered proof is newer): offline again, with
	// the hold restarted from the first answer after the failure.
	h.srv.clientWitnesses = witnessMemory{}
	recovered := failed
	recovered.Answered, recovered.Recovered = now.Unix(), now.Add(-2*time.Second).Unix()
	if e := decide(both, map[int64][]collector.ClientSighting{ap.ID: {recovered}, gw.ID: {arp}}); !e.Known || e.Value != 1 || e.HoldFrom != recovered.Recovered {
		t.Fatalf("recovered read: %+v", e)
	}

	// The client is opted in, the access point sees it, and the access point
	// is deleted before any evaluation: what it saw is handed over, so the
	// gateway's older proof alone cannot call the client gone.
	h.setup()
	h.srv.clientWitnesses = witnessMemory{}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", map[string]any{"name": "Camera offline",
		"condition": alerts.ClientOffline, "mac": mac, "hold_seconds": alerts.ClientOfflineDefaultHold,
		"cooldown_seconds": 3600, "urgency": "warning", "enabled": true}); res.Code != http.StatusCreated {
		t.Fatalf("rule: %d %s", res.Code, res.Body.String())
	}
	h.srv.RememberRemovedWitness(ap, map[string]collector.ClientPresence{topology.SourceAssociations: {mac: seen}})
	if e := decide([]*store.Device{gw}, map[int64][]collector.ClientSighting{gw.ID: {arp}}); e.Known || !strings.Contains(e.Reason, "hall-ap, which last saw this client, is no longer managed") {
		t.Fatalf("deleted witness handed over: %+v", e)
	}
	// Once no rule follows the client, nothing about it is kept.
	h.srv.clientWitnesses.keep(nil)
	h.srv.RememberRemovedWitness(ap, map[string]collector.ClientPresence{topology.SourceAssociations: {mac: seen}})
	if len(h.srv.clientWitnesses.byClient) != 0 {
		t.Fatalf("kept proofs for a client no rule follows: %+v", h.srv.clientWitnesses.byClient)
	}
}

// Five witnesses with long names, one longer than rename allows (adoption
// stores the name it was given): the reason still fits the 512 bytes the
// engine stores, gone or present, so one client rule never stops the state,
// and every other rule in it, from being saved.
func TestClientOfflineReasonFitsTheStoredLimit(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	h.srv.Alerts.Now = func() time.Time { return now }
	recent := now.Add(-10 * time.Second).Unix()
	const mac = "00:11:32:aa:bb:05"
	gone := now.Add(-5 * time.Minute).Unix()
	var longest *store.Device
	var witnesses []*store.Device
	for _, n := range []int{117, 118, 119, 120, 500} {
		longest = h.seedDevice(strings.Repeat("a", n), true, &recent)
		witnesses = append(witnesses, longest)
		h.fleet.mu.Lock()
		h.fleet.tier[longest.ID] = collector.Baseline
		h.fleet.sightings[longest.ID] = map[string][]collector.ClientSighting{mac: {{Source: topology.SourceAssociations, Seen: gone, Answered: recent}}}
		h.fleet.mu.Unlock()
	}
	for _, rule := range []map[string]any{
		{"name": "Camera offline", "condition": alerts.ClientOffline, "mac": mac, "hold_seconds": alerts.ClientOfflineDefaultHold,
			"cooldown_seconds": 3600, "urgency": "warning", "enabled": true},
		{"name": "Below plan", "condition": "speed_below_plan", "device_id": 0, "threshold": 80, "hold_seconds": 0,
			"cooldown_seconds": 600, "urgency": "warning", "enabled": true},
	} {
		if res := h.do(http.MethodPost, "/api/v1/alerts/rules", rule); res.Code != http.StatusCreated {
			t.Fatalf("rule: %d %s", res.Code, res.Body.String())
		}
	}
	if err := h.srv.Alerts.Tick(ctx); err != nil {
		t.Fatalf("tick with five long-named witnesses: %v", err)
	}
	list, err := h.srv.Alerts.List(ctx)
	if err != nil || list.Rules[0].State != "pending" || len(list.Rules[0].Reason) > 512 || !strings.Contains(list.Rules[0].Reason, " other devices, ") ||
		list.Rules[1].State == "" {
		t.Fatalf("rules after the tick: %+v %v", list.Rules, err)
	}
	// The 500-byte-named access point sees the client again.
	h.fleet.mu.Lock()
	h.fleet.sightings[longest.ID] = map[string][]collector.ClientSighting{mac: {{Source: topology.SourceAssociations, Seen: recent, Current: recent, Answered: recent}}}
	h.fleet.mu.Unlock()
	now = now.Add(time.Minute)
	if err := h.srv.Alerts.Tick(ctx); err != nil {
		t.Fatalf("tick with a 500-byte witness name: %v", err)
	}
	if list, err = h.srv.Alerts.List(ctx); err != nil || list.Rules[0].State != "clear" || !strings.HasSuffix(list.Rules[0].Reason, "a currently sees this client") {
		t.Fatalf("present through a 500-byte witness name: %+v %v", list.Rules, err)
	}

	// The client's stored name, set by a host hint, is far longer than an
	// incident keeps: the client leaves, and the firing transition and the
	// other rule's state are still saved.
	if err := h.db.UpsertClients(ctx, []store.SeenClient{{MAC: mac, Name: strings.Repeat("c", 2000), Scope: store.ScopeLocal}}, now.Unix()); err != nil {
		t.Fatal(err)
	}
	left := now.Unix()
	for range alerts.ClientOfflineDefaultHold/60 + 2 {
		now = now.Add(time.Minute)
		h.fleet.mu.Lock()
		for _, d := range witnesses {
			if err := h.db.SetLastSeen(ctx, d.ID, now.Add(-10*time.Second).Unix(), "ok"); err != nil {
				t.Fatal(err)
			}
			h.fleet.sightings[d.ID] = map[string][]collector.ClientSighting{mac: {{Source: topology.SourceAssociations, Seen: left, Answered: now.Unix()}}}
		}
		h.fleet.mu.Unlock()
		if err := h.srv.Alerts.Tick(ctx); err != nil {
			t.Fatalf("tick with a 2,000-byte client name: %v", err)
		}
	}
	if list, err = h.srv.Alerts.List(ctx); err != nil || list.Rules[0].State != "firing" || len(list.Incidents) != 1 ||
		len(list.Incidents[0].DeviceName) > 120 || list.Rules[1].State == "" {
		t.Fatalf("firing with a 2,000-byte client name: %+v %+v %v", list.Rules, list.Incidents, err)
	}
}

// A client rule keeps its condition and its client: another client is opted
// in from its own panel, and no other rule becomes a client rule.
func TestClientOfflineRuleKeepsItsClient(t *testing.T) {
	h := newHarness(t)
	h.setup()
	recent := time.Now().Unix()
	dev := h.seedDevice("hall-ap", true, &recent)
	client := map[string]any{"name": "Camera offline", "condition": alerts.ClientOffline, "mac": "00:11:32:aa:bb:06",
		"hold_seconds": alerts.ClientOfflineDefaultHold, "cooldown_seconds": 3600, "urgency": "warning", "enabled": true}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", client); res.Code != http.StatusCreated {
		t.Fatalf("client rule: %d %s", res.Code, res.Body.String())
	}
	device := map[string]any{"name": "AP offline", "condition": "device_offline", "device_id": dev.ID,
		"hold_seconds": 120, "cooldown_seconds": 3600, "urgency": "critical", "enabled": true}
	if res := h.do(http.MethodPost, "/api/v1/alerts/rules", device); res.Code != http.StatusCreated {
		t.Fatalf("device rule: %d %s", res.Code, res.Body.String())
	}
	client["mac"] = "00:11:32:aa:bb:07"
	if res := h.do(http.MethodPut, "/api/v1/alerts/rules/1", client); res.Code != http.StatusConflict {
		t.Fatalf("retargeted client rule: %d %s", res.Code, res.Body.String())
	}
	if res := h.do(http.MethodPut, "/api/v1/alerts/rules/2", client); res.Code != http.StatusConflict {
		t.Fatalf("device rule turned into a client rule: %d %s", res.Code, res.Body.String())
	}
	device["device_id"], device["name"] = dev.ID, "Camera AP offline"
	if res := h.do(http.MethodPut, "/api/v1/alerts/rules/1", device); res.Code != http.StatusConflict {
		t.Fatalf("client rule turned into a device rule: %d %s", res.Code, res.Body.String())
	}
	client["mac"], client["hold_seconds"] = "00:11:32:aa:bb:06", 3600
	if res := h.do(http.MethodPut, "/api/v1/alerts/rules/1", client); res.Code != http.StatusOK {
		t.Fatalf("client rule's own hold: %d %s", res.Code, res.Body.String())
	}
}
