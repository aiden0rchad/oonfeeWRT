package daemon

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

func TestLivePresenceRetainsProofWithoutRefreshingHints(t *testing.T) {
	d := &Daemon{}
	at := time.Unix(50_000, 0)
	d.recordLivePresence(collector.Snapshot{
		DeviceID: 7,
		At:       at,
		Hosts:    []collector.Host{{MAC: "aa:00:00:00:00:01"}},
		Topology: collector.TopologySnapshot{
			Bridges: []topology.BridgeObservation{{Entries: []topology.FDBEntry{{
				MAC: "aa:00:00:00:00:02", AgeSeconds: 4,
			}}}},
			Sources: []model.TopologySourceObservation{{
				Source: topology.SourceBridgeFDB, State: model.TopologySourceObserved,
			}},
		},
	})

	first, ok := d.livePresence(7)
	if !ok || len(first.Active) != 1 ||
		first.Active["aa:00:00:00:00:02"] != at.Add(-4*time.Second).Unix() {
		t.Fatalf("presence=%v known=%v", first, ok)
	}

	// A later inventory-only poll may update names and leases, but it must not
	// turn that repetition into fresh presence.
	d.recordLivePresence(collector.Snapshot{
		DeviceID: 7, At: at.Add(time.Minute),
		Hosts: []collector.Host{{MAC: "aa:00:00:00:00:01"}},
	})
	second, _ := d.livePresence(7)
	if second.Active["aa:00:00:00:00:02"] != first.Active["aa:00:00:00:00:02"] {
		t.Fatalf("inventory poll refreshed presence: before=%v after=%v", first, second)
	}
	if _, exists := second.Active["aa:00:00:00:00:01"]; exists {
		t.Fatalf("host hint became presence: %v", second)
	}
}

func TestLivePresenceSuccessfulEmptyClearsSourceButKeepsLastSeen(t *testing.T) {
	d := &Daemon{}
	t0 := time.Unix(60_000, 0)
	mac := "aa:00:00:00:00:09"
	signal := -45
	d.recordLivePresence(collector.Snapshot{
		DeviceID: 8, At: t0, APsFresh: true,
		APs: []collector.AP{{Stations: map[string]collector.LiveStation{
			mac: {Iface: "phy0-ap0", Signal: &signal},
		}}},
	})

	// A failed/unasked source emits no observation, so the timestamp is retained
	// for the API freshness window rather than becoming a false negative.
	d.recordLivePresence(collector.Snapshot{DeviceID: 8, At: t0.Add(time.Minute)})
	retained, _ := d.livePresence(8)
	if retained.Active[mac] != t0.Unix() {
		t.Fatalf("unasked source cleared presence: %+v", retained)
	}
	// An offline alert reads the same proofs per source: an association list
	// that answered before and gave no complete list now is a failed read,
	// so it can say neither that the client left nor that it is still there.
	if got, _ := d.clientSightings(8, mac); len(got) != 1 || got[0].Seen != t0.Unix() || got[0].Current != t0.Unix() ||
		got[0].Answered != t0.Unix() || got[0].Failed != t0.Add(time.Minute).Unix() {
		t.Fatalf("sightings after an unanswered poll: %+v", got)
	}

	// A successfully answered empty hostapd set is authoritative negative
	// evidence for that source and clears it immediately.
	d.recordLivePresence(collector.Snapshot{
		DeviceID: 8, At: t0.Add(2 * time.Minute), APsFresh: true,
	})
	cleared, _ := d.livePresence(8)
	if _, online := cleared.Active[mac]; online {
		t.Fatalf("known-empty association retained active client: %+v", cleared)
	}
	if cleared.LastSeen[mac] != t0.Unix() {
		t.Fatalf("known-empty association erased history: %+v", cleared)
	}
	if got, _ := d.clientSightings(8, mac); len(got) != 1 || got[0].Seen != t0.Unix() || got[0].Current != 0 || got[0].Answered != t0.Add(2*time.Minute).Unix() {
		t.Fatalf("sightings after a known-empty answer: %+v", got)
	}
	if _, ok := d.clientSightings(9, mac); ok {
		t.Fatal("a device with no presence state claimed sightings")
	}

	// A poll the device did not answer marks every source it answered before
	// as failed, and keeps what they proved.
	d.recordPresenceFailure(8, t0.Add(3*time.Minute))
	if got, _ := d.clientSightings(8, mac); len(got) != 1 || got[0].Failed != t0.Add(3*time.Minute).Unix() || got[0].Seen != t0.Unix() {
		t.Fatalf("sightings after a failed poll: %+v", got)
	}
	// A neighbour table read that errored is a failed read of that source,
	// and an unasked one is not.
	d.recordLivePresence(collector.Snapshot{DeviceID: 8, At: t0.Add(4 * time.Minute), APsFresh: true,
		Topology: collector.TopologySnapshot{Sources: []model.TopologySourceObservation{
			{Source: topology.SourceNeighbors(4), State: model.TopologySourceError},
		}}})
	d.recordLivePresence(collector.Snapshot{DeviceID: 8, At: t0.Add(5 * time.Minute), APsFresh: true})
	d.mu.Lock()
	failed := maps.Clone(d.lastPresence[8].failed)
	d.mu.Unlock()
	if failed[topology.SourceNeighbors(4)] != t0.Add(4*time.Minute).Unix() || failed[topology.SourceAssociations] != t0.Add(3*time.Minute).Unix() {
		t.Fatalf("failed reads: %+v", failed)
	}
}

// radioEvidenceSnapshot is one successful poll of an AP with one 5 GHz client.
func radioEvidenceSnapshot(dev *store.Device, mac string, at time.Time) collector.Snapshot {
	one := 1
	return collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: at,
		Uptime: 60, APsFresh: true, RadiosKnown: true,
		IfaceRadios: map[string]string{"phy1-ap0": "radio1"},
		Radios: []radio.LiveState{{InventoryRadio: radio.InventoryRadio{Key: "radio1", Band: "5g"},
			InventoryObservedAt: at.UnixMilli()}},
		APs: []collector.AP{{Iface: "phy1-ap0", Clients: &one,
			Stations: map[string]collector.LiveStation{mac: {Iface: "phy1-ap0"}}}}}
}

// requireRadioEvidence fails unless the device's client total, split and the
// client's band are all current (want) or all withdrawn with the association
// kept.
func requireRadioEvidence(t *testing.T, d *Daemon, dev *store.Device, mac string, want bool, when string) {
	t.Helper()
	v, _ := d.liveVitals(dev.ID)
	set, _ := d.liveStations(dev.ID)
	if len(set[mac]) != 1 {
		t.Fatalf("%s: association = %+v, want it kept", when, set[mac])
	}
	current := set[mac][0].Band == "5g" && time.Now().Before(set[mac][0].BandUntil)
	if want && (v.Clients == nil || *v.Clients != 1 || v.RadioClients == nil || !current) {
		t.Fatalf("%s: total=%v split=%v station=%+v, want all current", when, v.Clients, v.RadioClients, set[mac][0])
	}
	if !want && (v.Clients != nil || v.RadioClients != nil || current || set[mac][0].Band != "5g") {
		t.Fatalf("%s: total=%v split=%v station=%+v, want all withdrawn", when, v.Clients, v.RadioClients, set[mac][0])
	}
}

// A failed poll does not replace the station cache or the vitals, so the sink
// must withdraw their radio claims: the band keeps its value with its expiry
// ended (the API says "expired"), and the per-radio split goes. A pause drops
// both. Driven through the production sink and Park.
func TestRadioEvidenceIsWithdrawnOnFailedPollAndPause(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	dev := &store.Device{MAC: "02:00:00:00:64:02", Host: "192.0.2.64", Name: "ap", Role: "ap", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	mac := "02:00:00:ab:64:01"
	sink := d.sink()

	// Each poll in its own second, so the recovery is ordered after the
	// failure and only Park can make the list unreadable again.
	t0 := time.Now().Add(-time.Minute)
	sink.Observe(ctx, radioEvidenceSnapshot(dev, mac, t0))
	requireRadioEvidence(t, d, dev, mac, true, "after a good poll")
	held, _ := d.liveStations(dev.ID)

	sink.Observe(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline,
		At: t0.Add(10 * time.Second), Err: errors.New("connection refused")})
	requireRadioEvidence(t, d, dev, mac, false, "after a failed poll")
	if held[mac][0].BandUntil.IsZero() {
		t.Fatal("withdrawal edited the map a reader already held")
	}

	sink.Observe(ctx, radioEvidenceSnapshot(dev, mac, t0.Add(20*time.Second)))
	requireRadioEvidence(t, d, dev, mac, true, "after recovery")
	if known, _ := d.clientSightings(dev.ID, mac); len(known) == 0 || known[0].Answered <= known[0].Failed {
		t.Fatalf("the recovered list is not readable before the pause: %+v", known)
	}
	fleet := collector.New(sink, collector.Options{Log: quietLogger()})
	fleet.Add(d.target(dev))
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()
	d.Park(dev.ID)
	if v, _ := d.liveVitals(dev.ID); v.Clients != nil || v.RadioClients != nil {
		t.Fatalf("a paused device kept its client total %v or per-radio split %v", v.Clients, v.RadioClients)
	}
	if set, _ := d.liveStations(dev.ID); set != nil {
		t.Fatalf("a paused device kept its stations: %+v", set)
	}
	// Its presence proof is kept but vouches for nothing until a resumed poll
	// reads the association list again.
	known, _ := d.clientSightings(dev.ID, mac)
	if len(known) == 0 || known[0].Seen == 0 || known[0].Failed < known[0].Answered {
		t.Fatalf("a paused device's presence proof: %+v", known)
	}
	sink.Observe(ctx, radioEvidenceSnapshot(dev, mac, time.Now().Add(time.Second)))
	if known, _ = d.clientSightings(dev.ID, mac); known[0].Answered <= known[0].Failed {
		t.Fatalf("a resumed poll did not make the list readable again: %+v", known)
	}
}

// An incomplete poll keeps its positive sightings while saying it is
// incomplete, and a record older than the online window is no evidence.
func TestLiveStationCacheKeepsPartialSightingsWithinTheOnlineWindow(t *testing.T) {
	d := &Daemon{}
	dev := &store.Device{ID: 4, MAC: "02:00:00:00:64:04"}
	mac := "02:00:00:ab:64:01"
	snap := radioEvidenceSnapshot(dev, mac, time.Now())
	snap.APs = append(snap.APs, collector.AP{Iface: "phy0-ap0"}) // get_clients failed
	d.recordLiveStations(snap)
	if set, complete := d.liveStations(4); complete || len(set[mac]) != 1 {
		t.Fatalf("incomplete poll = %+v complete=%v, want the sighting marked incomplete", set, complete)
	}

	d.mu.Lock()
	rec := d.lastStations[4]
	rec.at = time.Now().Add(-liveStationMaxAge)
	d.lastStations[4] = rec
	d.mu.Unlock()
	if set, _ := d.liveStations(4); set != nil {
		t.Fatalf("record from the edge of the online window = %+v, want no evidence", set)
	}
}

// A minute auxiliary poll the router did not answer makes its association
// proof unreadable until a full poll reads the list again, even though the
// last full poll still looks fresh. Driven through the production sink.
func TestUnansweredAuxiliaryPollFailsPresenceUntilAFullRead(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	dev := &store.Device{MAC: "02:00:00:00:65:02", Host: "192.0.2.65", Name: "ap", Role: "ap", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	mac := "02:00:00:ab:65:01"
	sink := d.sink()
	at := time.Now().Add(-2 * time.Minute)
	association := func() collector.ClientSighting {
		t.Helper()
		known, _ := d.clientSightings(dev.ID, mac)
		for _, k := range known {
			if k.Source == topology.SourceAssociations {
				return k
			}
		}
		t.Fatalf("no association sighting: %+v", known)
		return collector.ClientSighting{}
	}

	sink.Observe(ctx, radioEvidenceSnapshot(dev, mac, at))
	if k := association(); k.Failed != 0 || k.Answered != at.Unix() {
		t.Fatalf("after a full poll: %+v", k)
	}
	sink.Observe(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, LogOnly: true,
		At: at.Add(time.Minute), Err: errors.New("connection refused")})
	if k := association(); k.Failed < k.Answered {
		t.Fatalf("an unanswered log poll left the association list readable: %+v", k)
	}
	sink.Observe(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, LogOnly: true,
		At: at.Add(90 * time.Second), Err: context.Canceled})
	if k := association(); k.Failed != at.Add(time.Minute).Unix() {
		t.Fatalf("a poll the controller cut short counted as unanswered: %+v", k)
	}
	sink.Observe(ctx, radioEvidenceSnapshot(dev, mac, at.Add(2*time.Minute)))
	if k := association(); k.Answered <= k.Failed || k.Recovered != at.Add(2*time.Minute).Unix() {
		t.Fatalf("a full poll did not make the list readable again: %+v", k)
	}
	// A later answer is no recovery: the hold restarts once per failure.
	sink.Observe(ctx, radioEvidenceSnapshot(dev, mac, at.Add(3*time.Minute)))
	if k := association(); k.Recovered != at.Add(2*time.Minute).Unix() {
		t.Fatalf("an answer with no failure before it counted as a recovery: %+v", k)
	}
	// The clock steps back: an unanswered poll stamped before the last
	// answer still fails the list rather than looking older than it.
	sink.Observe(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, LogOnly: true,
		At: at.Add(time.Minute), Err: errors.New("connection refused")})
	if k := association(); k.Failed < k.Answered {
		t.Fatalf("a failure behind a stepped-back clock left the list readable: %+v", k)
	}
}
