package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

const wqDevice = int64(7)
const wqBucket = int64(1_787_000_100_000)

// wqPoll is the identity of the bucket's first poll; its polls follow it.
const wqPoll = int64(1_000_001)

// wqRow is an input three of the bucket's polls recorded, in one flush.
func wqRow(kind telemetry.Kind, key string, avg float64) store.ObservabilityRollup {
	return store.ObservabilityRollup{DeviceID: wqDevice, Kind: string(kind), Key: key, TS: wqBucket,
		Avg: avg, Min: avg, Max: avg, Cnt: 3, PollFirst: wqPoll, PollLast: wqPoll + 2}
}

// wqSplit is the bucket's record of its polls: cnt of them, every one with a
// complete per-radio split when min is 1, at least one without when 0.
func wqSplit(cnt int, min float64) store.ObservabilityRollup {
	return store.ObservabilityRollup{DeviceID: wqDevice, Kind: string(telemetry.KindPollRadioSplit), TS: wqBucket,
		Avg: min, Min: min, Max: 1, Cnt: cnt, PollFirst: wqPoll, PollLast: wqPoll + int64(cnt) - 1}
}

// wqPolls sets the span of polls that wrote a row and how many there were.
func wqPolls(row store.ObservabilityRollup, first, last int64) store.ObservabilityRollup {
	row.PollFirst, row.PollLast, row.Cnt = first, last, int(last-first+1)
	return row
}

// wqResplit replaces the bucket's poll record.
func wqResplit(rows []store.ObservabilityRollup, split store.ObservabilityRollup) []store.ObservabilityRollup {
	rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
		return row.Kind == string(telemetry.KindPollRadioSplit)
	})
	return append(rows, split)
}

// wqEdge is an association a complete station read saw before wqBucket began
// and again after it ended.
func wqEdge(mac, port string) model.TopologyEdge {
	device := wqDevice
	return model.TopologyEdge{ChildNode: "client:" + mac, ChildMAC: mac, ParentNode: "device:aa:bb:cc:00:00:07",
		ParentDeviceID: &device, ParentPort: port, Medium: "wireless", Confidence: "measured",
		ValidFrom: wqBucket - 60_000, LastSeen: wqBucket + dashboardWANBucketMS + 60_000}
}

// wqRadio is a radio whose interface names two inventory reads, one before
// and one after wqBucket, agree on.
func wqRadio(key string, ifaces ...string) radio.LiveState {
	state := radio.LiveState{InventoryRadio: radio.InventoryRadio{Key: key},
		InterfacesSince: wqBucket - 600_000, InventoryObservedAt: wqBucket + 900_000}
	for _, iface := range ifaces {
		state.Interfaces = append(state.Interfaces, radio.Interface{Name: iface, Mode: "ap"})
	}
	return state
}

// Two radios, each with one client and every input: the access point is its lower radio.
func wqHealthy() ([]store.ObservabilityRollup, []model.TopologyEdge, wifiInventory) {
	rows := []store.ObservabilityRollup{
		wqRow(telemetry.KindRadioUtilization, "radio0", 40), wqRow(telemetry.KindRadioRetryDelta, "radio0", 10),
		wqRow(telemetry.KindRadioClients, "radio0", 1),
		wqRow(telemetry.KindRadioUtilization, "radio1", 20), wqRow(telemetry.KindRadioRetryDelta, "radio1", 4),
		wqRow(telemetry.KindRadioClients, "radio1", 1),
		wqRow(telemetry.KindStaExperienceWiFiV1, "02:00:00:00:00:01", 80),
		wqRow(telemetry.KindStaExperienceWiFiV1, "02:00:00:00:00:02", 90),
		wqSplit(3, 1),
	}
	edges := []model.TopologyEdge{wqEdge("02:00:00:00:00:01", "phy0-ap0"), wqEdge("02:00:00:00:00:02", "phy1-ap0")}
	inventory := wifiInventory{known: true, states: []radio.LiveState{wqRadio("radio0", "phy0-ap0"), wqRadio("radio1", "phy1-ap0")}}
	return rows, edges, inventory
}

func wqBuild(rows []store.ObservabilityRollup, edges []model.TopologyEdge, edgesOK bool, inventory wifiInventory) wifiQualityAP {
	ap := newWiFiQualityAP(wqDevice, "Hall", "online")
	buildWiFiQuality(&ap, wqBucket, rows, edges, edgesOK, newWiFiInventory(inventory.states, inventory.known, inventory.stale))
	return ap
}

func wqRadioOf(t *testing.T, ap wifiQualityAP, key string) wifiQualityRadio {
	t.Helper()
	for _, r := range ap.Radios {
		if r.RadioKey == key {
			return r
		}
	}
	t.Fatalf("no radio %s in %+v", key, ap.Radios)
	return wifiQualityRadio{}
}

// After a reconfiguration the current inventory can map an interface name to a
// different radio than the bucket was recorded under. Clients associated for
// the whole bucket that the bucket's own per-radio counts do not hold are that
// contradiction: the radio is unavailable, never scored from a moved client.
func TestWiFiQualityRefusesAMappingTheBucketsCountsContradict(t *testing.T) {
	rows, edges, inventory := wqHealthy()
	// Both clients were on phy1-ap0 for the whole bucket; the current inventory
	// maps phy1-ap0 to radio1, but radio1 counted at most one client per poll.
	for i := range edges {
		edges[i].ParentPort = "phy1-ap0"
		edges[i].ValidFrom, edges[i].LastSeen = wqBucket-60_000, wqBucket+dashboardWANBucketMS+60_000
	}
	ap := wqBuild(rows, edges, true, inventory)
	r := wqRadioOf(t, ap, "radio1")
	if r.State != wifiRadioUnavailable || r.Score != nil || ap.Score != nil || !strings.Contains(r.Reason, "may have changed") ||
		ap.ClientsUnattributed != 2 {
		t.Fatalf("radio1 = %+v, score %v", r, deref(ap.Score))
	}

	// The same clients seen only part of the bucket prove nothing about any one
	// poll, so no contradiction; but they may have recorded their experience on
	// another radio, so neither is placed and the radio stays unavailable.
	for i := range edges {
		edges[i].LastSeen = wqBucket + 60_000
	}
	r = wqRadioOf(t, wqBuild(rows, edges, true, inventory), "radio1")
	if r.State != wifiRadioUnavailable || strings.Contains(r.Reason, "may have changed") ||
		r.ClientsCovered != 0 || !strings.Contains(r.Reason, "whole bucket") {
		t.Fatalf("partial presence: %+v", r)
	}
}

// An interface name stored during a bucket names a radio only when inventory
// reads before the bucket began and after it ended gave every radio the same
// interface names. A swap of names between radios with equal client counts is
// invisible to the counts, so outside that span nobody is placed.
func TestWiFiQualityPlacesClientsOnlyInsideAConfirmedMappingSpan(t *testing.T) {
	for name, move := range map[string]func(*radio.LiveState){
		"names changed after the bucket began": func(s *radio.LiveState) { s.InterfacesSince = wqBucket + 60_000 },
		"no read since the bucket ended":       func(s *radio.LiveState) { s.InventoryObservedAt = wqBucket + 60_000 },
		"span not known":                       func(s *radio.LiveState) { s.InterfacesSince = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			rows, edges, inventory := wqHealthy()
			move(&inventory.states[1])
			ap := wqBuild(rows, edges, true, inventory)
			if ap.Score != nil || ap.ClientsCovered != 0 {
				t.Fatalf("score %v covered %d, want nobody placed", deref(ap.Score), ap.ClientsCovered)
			}
			for _, r := range ap.Radios {
				if r.State != wifiRadioUnavailable || r.ClientsAssociated != nil ||
					!strings.Contains(r.Reason, "confirmed which radio each interface") {
					t.Fatalf("%s = %+v", r.RadioKey, r)
				}
			}
		})
	}
}

// A poll without a per-radio split may have seen a client on another radio
// (a roam away and back while the station read was incomplete), so a reading
// is placed only on a radio whose clients every poll in the bucket counted.
func TestWiFiQualityPlacesNoReadingOnARadioSomePollDidNotCount(t *testing.T) {
	rows, edges, inventory := wqHealthy()
	ap := wqBuild(wqResplit(rows, wqSplit(5, 0)), edges, true, inventory)
	if ap.Score != nil || ap.ClientsCovered != 0 || ap.ClientsUnattributed != 2 {
		t.Fatalf("score %v covered %d unattributed %d", deref(ap.Score), ap.ClientsCovered, ap.ClientsUnattributed)
	}
	for _, r := range ap.Radios {
		if r.State != wifiRadioUnavailable || !strings.Contains(r.Reason, "not every poll in the bucket counted its clients") {
			t.Fatalf("%s = %+v", r.RadioKey, r)
		}
	}
}

// Each series is recorded only by the polls that read its own source, so the
// counts of other series cannot stand in for the bucket's polls: here one
// poll split the clients per radio and read experience while another did
// neither, and every radio series still counts 1. Only the bucket's own poll
// record can say not every poll split; a bucket without it, or with one that
// does not say which polls wrote it (recorded before either existed), has
// unknown coverage and places nothing.
func TestWiFiQualityCoverageNeedsTheBucketsPollRecord(t *testing.T) {
	sparse := func() ([]store.ObservabilityRollup, []model.TopologyEdge, wifiInventory) {
		rows, edges, inventory := wqHealthy()
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return row.Key == "radio1" || row.Key == "02:00:00:00:00:02" || row.Kind == string(telemetry.KindPollRadioSplit)
		})
		for i := range rows {
			rows[i] = wqPolls(rows[i], wqPoll, wqPoll)
		}
		inventory.states = inventory.states[:1]
		return rows, edges[:1], inventory
	}
	rows, edges, inventory := sparse()
	if ap := wqBuild(append(rows, wqSplit(1, 1)), edges, true, inventory); ap.Score == nil || ap.ClientsCovered != 1 {
		t.Fatalf("control, one poll that split: score %v covered %d (%s)", deref(ap.Score), ap.ClientsCovered, ap.Reason)
	}
	rows, edges, inventory = sparse()
	ap := wqBuild(append(rows, wqSplit(2, 0)), edges, true, inventory)
	if ap.Score != nil || ap.ClientsCovered != 0 || ap.ClientsUnattributed != 1 {
		t.Fatalf("two polls, one split: score %v covered %d unattributed %d", deref(ap.Score), ap.ClientsCovered, ap.ClientsUnattributed)
	}
	rows, edges, inventory = sparse()
	ap = wqBuild(rows, edges, true, inventory)
	r := wqRadioOf(t, ap, "radio0")
	if ap.Score != nil || ap.ClientsCovered != 0 || !strings.Contains(r.Reason, "holds no record") {
		t.Fatalf("no poll record: score %v covered %d radio0 %+v", deref(ap.Score), ap.ClientsCovered, r)
	}
	// Rows written before poll identities were stored: the counts agree, but
	// nothing says the same polls wrote them.
	rows, edges, inventory = sparse()
	legacy := wqSplit(1, 1)
	legacy.PollFirst, legacy.PollLast = 0, 0
	for i := range rows {
		rows[i].PollFirst, rows[i].PollLast = 0, 0
	}
	ap = wqBuild(append(rows, legacy), edges, true, inventory)
	if r := wqRadioOf(t, ap, "radio0"); ap.Score != nil || ap.ClientsCovered != 0 || !strings.Contains(r.Reason, "holds no record") {
		t.Fatalf("record without poll identities: score %v covered %d radio0 %+v", deref(ap.Score), ap.ClientsCovered, r)
	}
}

// The store merges later flushes of a bucket into it (TestWiFiQualityAPI
// covers that path), but the guard does not rely on it: rows written by polls
// the record does not count can still stand beside it (a series no later poll
// touched, a database written by hand). Only the rows the record's own polls
// wrote are read: matching counts from other polls give no reading, and a
// larger count from other polls takes none away.
func TestWiFiQualityReadsOnlyTheRowsTheRecordsPollsWrote(t *testing.T) {
	// One poll, wqPoll, split the clients and counted radio0, with every input.
	bucket := func() ([]store.ObservabilityRollup, []model.TopologyEdge, wifiInventory) {
		rows, edges, inventory := wqHealthy()
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return row.Key == "radio1" || row.Key == "02:00:00:00:00:02"
		})
		for i := range rows {
			rows[i] = wqPolls(rows[i], wqPoll, wqPoll)
		}
		inventory.states = inventory.states[:1]
		return rows, edges[:1], inventory
	}
	rows, edges, inventory := bucket()
	if ap := wqBuild(rows, edges, true, inventory); ap.Score == nil || ap.ClientsCovered != 1 {
		t.Fatalf("control: score %v covered %d (%s)", deref(ap.Score), ap.ClientsCovered, ap.Reason)
	}
	experienceFrom := func(rows []store.ObservabilityRollup, first, last int64) []store.ObservabilityRollup {
		for i := range rows {
			if rows[i].Kind == string(telemetry.KindStaExperienceWiFiV1) {
				rows[i] = wqPolls(rows[i], first, last)
			}
		}
		return rows
	}
	for name, rows := range map[string][]store.ObservabilityRollup{
		// The clock stepped back into a bucket an earlier run had written:
		// the new poll rewrote the record and the radio's count, but read no
		// experience for the client, so the earlier poll's reading survived.
		"a clock step back": experienceFrom(rows, wqPoll-40, wqPoll-40),
		// A poll that began before the bucket ended was observed after the
		// bucket was flushed; its flush rewrote the record and the count,
		// and the reading is the earlier flush's, from another poll.
		"a poll flushed after its bucket": func() []store.ObservabilityRollup {
			rows, _, _ := bucket()
			return experienceFrom(rows, wqPoll-1, wqPoll-1)
		}(),
	} {
		ap := wqBuild(rows, edges, true, inventory)
		if ap.Score != nil || ap.ClientsCovered != 0 || ap.ClientsUnattributed != 0 {
			t.Fatalf("%s: score %v covered %d unattributed %d (%s)", name, deref(ap.Score), ap.ClientsCovered, ap.ClientsUnattributed, ap.Reason)
		}
	}

	// A wholly new bucket beside a reading three earlier polls left for a
	// client that has since gone: the new polls' own rows still score.
	rows, edges, inventory = bucket()
	gone := wqPolls(wqRow(telemetry.KindStaExperienceWiFiV1, "02:00:00:00:00:09", 20), wqPoll-30, wqPoll-28)
	ap := wqBuild(append(rows, gone), edges, true, inventory)
	if ap.Score == nil || ap.ClientsCovered != 1 || ap.ClientsUnattributed != 0 {
		t.Fatalf("retained larger series: score %v covered %d unattributed %d (%s)", deref(ap.Score), ap.ClientsCovered, ap.ClientsUnattributed, ap.Reason)
	}
	// Nor does a row that only partly overlaps the record's polls count.
	rows, edges, inventory = bucket()
	rows = append(wqResplit(rows, wqPolls(wqSplit(1, 1), wqPoll, wqPoll+1)), gone)
	for i := range rows {
		if rows[i].Kind == string(telemetry.KindRadioClients) {
			rows[i] = wqPolls(rows[i], wqPoll, wqPoll+1)
		}
		if rows[i].Kind == string(telemetry.KindStaExperienceWiFiV1) && rows[i].Key != "02:00:00:00:00:09" {
			rows[i] = wqPolls(rows[i], wqPoll+1, wqPoll+2)
		}
	}
	if ap := wqBuild(rows, edges, true, inventory); ap.ClientsCovered != 0 {
		t.Fatalf("partly overlapping reading: covered %d (%s)", ap.ClientsCovered, ap.Reason)
	}
	// A half-recorded span (one end lost, by hand) vouches for nothing,
	// neither as the record nor as an input.
	for _, kind := range []telemetry.Kind{telemetry.KindPollRadioSplit, telemetry.KindStaExperienceWiFiV1} {
		rows, edges, inventory = bucket()
		for i := range rows {
			if rows[i].Kind == string(kind) {
				rows[i].PollFirst, rows[i].PollLast = wqPoll, 0
			}
		}
		if ap := wqBuild(rows, edges, true, inventory); ap.Score != nil || ap.ClientsCovered != 0 {
			t.Fatalf("half-recorded %s span: score %v covered %d (%s)", kind, deref(ap.Score), ap.ClientsCovered, ap.Reason)
		}
	}
}

// A radio is left out as empty or off only when every client of the access
// point is accounted for on one radio. A reading that could not be placed,
// or an association on an interface no current radio has (a radio removed
// since), may belong to the radio that would be left out.
func TestWiFiQualityLeavesNoRadioOutWhileAClientIsUnaccounted(t *testing.T) {
	idle := func() ([]store.ObservabilityRollup, []model.TopologyEdge, wifiInventory) {
		rows, edges, inventory := wqHealthy()
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return row.Key == "radio1" && row.Kind != string(telemetry.KindRadioUtilization) ||
				row.Key == "02:00:00:00:00:02"
		})
		rows = append(rows, wqRow(telemetry.KindRadioClients, "radio1", 0))
		return rows, edges[:1], inventory
	}
	rows, edges, inventory := idle()
	ap := wqBuild(rows, edges, true, inventory)
	if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioNoClients || ap.Score == nil {
		t.Fatalf("control: radio1 %+v, score %v", r, deref(ap.Score))
	}

	rows, edges, inventory = idle()
	rows = append(rows, wqRow(telemetry.KindStaExperienceWiFiV1, "02:00:00:00:00:02", 90))
	ap = wqBuild(rows, edges, true, inventory)
	if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioUnavailable || ap.Score != nil ||
		!strings.Contains(r.Reason, "could not be placed on one radio") || ap.ClientsUnattributed != 1 {
		t.Fatalf("stray reading: radio1 %+v, score %v", r, deref(ap.Score))
	}

	rows, edges, inventory = idle()
	edges = append(edges, wqEdge("02:00:00:00:00:03", "phy2-ap0"))
	ap = wqBuild(rows, edges, true, inventory)
	if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioUnavailable || ap.Score != nil ||
		!strings.Contains(ap.Reason, "no current radio has") {
		t.Fatalf("unresolved interface: radio1 %+v, AP %v %q", r, deref(ap.Score), ap.Reason)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestWiFiQualityIsTheLowestMeasuredRadioWithItsComponents(t *testing.T) {
	rows, edges, inventory := wqHealthy()
	ap := wqBuild(rows, edges, true, inventory)
	// radio0: .5*80 + .25*60 + .25*90 = 77.5; radio1: .5*90 + .25*80 + .25*96 = 89.
	if ap.Score == nil || !near(*ap.Score, 77.5) || ap.Reason != "" {
		t.Fatalf("score = %v reason %q, want 77.5", deref(ap.Score), ap.Reason)
	}
	r0 := wqRadioOf(t, ap, "radio0")
	if r0.State != wifiRadioMeasured || !near(*r0.ClientExperience, 80) || !near(*r0.UtilizationPct, 40) ||
		!near(*r0.RetryPct, 10) || r0.ClientsCovered != 1 || *r0.ClientsAssociated != 1 {
		t.Fatalf("radio0 = %+v", r0)
	}
	if r1 := wqRadioOf(t, ap, "radio1"); r1.Score == nil || !near(*r1.Score, 89) {
		t.Fatalf("radio1 = %+v", r1)
	}
	if ap.ClientsCovered != 2 || ap.ClientsAssociated == nil || *ap.ClientsAssociated != 2 || ap.ClientsUnattributed != 0 {
		t.Fatalf("coverage %d of %v, unattributed %d", ap.ClientsCovered, ap.ClientsAssociated, ap.ClientsUnattributed)
	}
}

// The wifi-v1 rule: a missing input is a null, never a score from what is left.
func TestWiFiQualityIsNullWhenAnyInputIsMissing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		drop    telemetry.Kind
		key     string
		missing string
	}{
		{"utilisation", telemetry.KindRadioUtilization, "radio1", wifiInputUtilization},
		{"retry", telemetry.KindRadioRetryDelta, "radio1", wifiInputRetry},
		{"client experience", telemetry.KindStaExperienceWiFiV1, "02:00:00:00:00:02", wifiInputExperience},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, edges, inventory := wqHealthy()
			kept := rows[:0]
			for _, row := range rows {
				if row.Kind != string(tc.drop) || row.Key != tc.key {
					kept = append(kept, row)
				}
			}
			ap := wqBuild(kept, edges, true, inventory)
			if ap.Score != nil {
				t.Fatalf("score = %v, want null: radio1 is missing %s", *ap.Score, tc.missing)
			}
			r1 := wqRadioOf(t, ap, "radio1")
			if r1.State != wifiRadioUnavailable || r1.Score != nil || len(r1.Missing) != 1 || r1.Missing[0] != tc.missing {
				t.Fatalf("radio1 = %+v", r1)
			}
			if !strings.Contains(ap.Reason, "radio1") {
				t.Fatalf("reason %q does not name the radio", ap.Reason)
			}
			// The radio that has every input keeps its own score, shown beside the null.
			if r0 := wqRadioOf(t, ap, "radio0"); r0.Score == nil || !near(*r0.Score, 77.5) {
				t.Fatalf("radio0 = %+v", r0)
			}
		})
	}
}

func TestWiFiQualityLeavesOutRadiosWithNoClientsOrSwitchedOff(t *testing.T) {
	rows, edges, inventory := wqHealthy()
	kept := []store.ObservabilityRollup{}
	for _, row := range rows {
		if row.Key == "radio1" || row.Key == "02:00:00:00:00:02" {
			continue
		}
		kept = append(kept, row)
	}
	// radio1: measured airtime, every poll counted zero clients, no retry (no station to count).
	kept = append(kept, wqRow(telemetry.KindRadioUtilization, "radio1", 12), wqRow(telemetry.KindRadioClients, "radio1", 0))
	edges = edges[:1]
	disabled := true
	off := wqRadio("radio2", "phy2-ap0")
	off.Disabled = &disabled
	inventory.states = append(inventory.states, off)

	ap := wqBuild(kept, edges, true, inventory)
	if ap.Score == nil || !near(*ap.Score, 77.5) {
		t.Fatalf("score = %v (%s), want radio0's 77.5", deref(ap.Score), ap.Reason)
	}
	if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioNoClients || r.Score != nil {
		t.Fatalf("radio1 = %+v", r)
	}
	if r := wqRadioOf(t, ap, "radio2"); r.State != wifiRadioOff || r.Score != nil {
		t.Fatalf("radio2 = %+v", r)
	}

	// Every radio idle: nothing to score, and the reason says so.
	idle := []store.ObservabilityRollup{wqRow(telemetry.KindRadioUtilization, "radio0", 5), wqRow(telemetry.KindRadioClients, "radio0", 0), wqSplit(3, 1)}
	ap = wqBuild(idle, nil, true, wifiInventory{known: true, states: []radio.LiveState{wqRadio("radio0", "phy0-ap0")}})
	if ap.Score != nil || !strings.Contains(ap.Reason, "No client") {
		t.Fatalf("idle: score %v reason %q", deref(ap.Score), ap.Reason)
	}
}

// Leaving a radio out needs the bucket's own evidence; anything less, or
// anything contradicting it, is a missing input and nulls the access point.
func TestWiFiQualityLeavesARadioOutOnlyOnTheBucketsEvidence(t *testing.T) {
	t.Run("off now, but it recorded utilisation in the bucket", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		disabled := true
		inventory.states[1].Disabled = &disabled
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return row.Key == "radio1" && row.Kind == string(telemetry.KindRadioRetryDelta)
		})
		ap := wqBuild(rows, edges, true, inventory)
		if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioUnavailable || ap.Score != nil {
			t.Fatalf("radio1 = %+v, score %v", r, deref(ap.Score))
		}
	})
	t.Run("zero clients, but not every poll counted them", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return row.Key == "radio1" || row.Key == "02:00:00:00:00:02"
		})
		counted := wqRow(telemetry.KindRadioClients, "radio1", 0)
		counted.Cnt = 2 // radio0's series counted three polls
		rows = append(rows, wqRow(telemetry.KindRadioUtilization, "radio1", 12), counted)
		ap := wqBuild(rows, edges[:1], true, inventory)
		r := wqRadioOf(t, ap, "radio1")
		if r.State != wifiRadioUnavailable || ap.Score != nil || !strings.Contains(r.Reason, "not every poll") {
			t.Fatalf("radio1 = %+v, score %v", r, deref(ap.Score))
		}
	})
	t.Run("every poll counted zero, yet an association places a client there", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		for i, row := range rows {
			if row.Key == "radio1" && row.Kind == string(telemetry.KindRadioClients) {
				rows[i].Avg, rows[i].Max = 0, 0
			}
		}
		ap := wqBuild(rows, edges, true, inventory)
		r := wqRadioOf(t, ap, "radio1")
		if r.State != wifiRadioUnavailable || r.ClientExperience != nil || ap.Score != nil || !strings.Contains(r.Reason, "may have changed") {
			t.Fatalf("radio1 = %+v, score %v", r, deref(ap.Score))
		}
	})
	// A poll whose station read failed records no radio series, and its poll
	// record says it produced no split: the zero count then is not every poll's.
	t.Run("zero clients in every radio series, but a poll counted no radio at all", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return row.Key == "radio1" || row.Key == "02:00:00:00:00:02"
		})
		rows = append(rows, wqRow(telemetry.KindRadioUtilization, "radio1", 12), wqRow(telemetry.KindRadioClients, "radio1", 0))
		rows = wqResplit(rows, wqSplit(4, 0))
		ap := wqBuild(rows, edges[:1], true, inventory)
		if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioUnavailable || ap.Score != nil {
			t.Fatalf("radio1 = %+v, score %v", r, deref(ap.Score))
		}
	})
	t.Run("every poll counted zero, yet a retry rate needs station counters", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		rows = slices.DeleteFunc(rows, func(row store.ObservabilityRollup) bool {
			return (row.Key == "radio1" && row.Kind == string(telemetry.KindRadioClients)) || row.Key == "02:00:00:00:00:02"
		})
		rows = append(rows, wqRow(telemetry.KindRadioClients, "radio1", 0))
		ap := wqBuild(rows, edges[:1], true, inventory)
		if r := wqRadioOf(t, ap, "radio1"); r.State != wifiRadioUnavailable || ap.Score != nil {
			t.Fatalf("radio1 = %+v, score %v", r, deref(ap.Score))
		}
	})
	t.Run("off now and silent, but not every poll produced a per-radio split", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		disabled := true
		off := wqRadio("radio2", "phy2-ap0")
		off.Disabled = &disabled
		inventory.states = append(inventory.states, off)
		ap := wqBuild(wqResplit(rows, wqSplit(4, 0)), edges, true, inventory)
		if r := wqRadioOf(t, ap, "radio2"); r.State != wifiRadioUnavailable || ap.Score != nil {
			t.Fatalf("radio2 = %+v, score %v", r, deref(ap.Score))
		}
	})
}

// A radio in the inventory that recorded nothing is a missing input, not a
// radio to skip: scoring the others alone would renormalise across radios.
func TestWiFiQualityCountsASilentInventoryRadioAsMissing(t *testing.T) {
	rows, edges, inventory := wqHealthy()
	inventory.states = append(inventory.states, wqRadio("radio2", "phy2-ap0"))
	ap := wqBuild(rows, edges, true, inventory)
	if ap.Score != nil {
		t.Fatalf("score = %v, want null while radio2 has no inputs", *ap.Score)
	}
	r := wqRadioOf(t, ap, "radio2")
	if r.State != wifiRadioUnavailable || len(r.Missing) != 3 || !strings.Contains(ap.Reason, "radio2 has no client experience, utilisation, retry rate") {
		t.Fatalf("radio2 = %+v, reason %q", r, ap.Reason)
	}
}

// Coverage counts one population: distinct clients in the bucket, those with
// a reading placed on a radio out of those the associations show there.
func TestWiFiQualityCoverageNeverExceedsTheClientsAssociated(t *testing.T) {
	rows, edges, inventory := wqHealthy()
	// A third client on radio0 earlier in the bucket, with no wifi-v1 reading;
	// radio0's per-poll peak stays 1.
	late := wqEdge("02:00:00:00:00:03", "phy0-ap0")
	late.ValidFrom, late.LastSeen = wqBucket+60_000, wqBucket+120_000
	ap := wqBuild(rows, append(edges, late), true, inventory)
	r0 := wqRadioOf(t, ap, "radio0")
	if r0.ClientsCovered != 1 || r0.ClientsAssociated == nil || *r0.ClientsAssociated != 2 {
		t.Fatalf("radio0 coverage %d of %v", r0.ClientsCovered, r0.ClientsAssociated)
	}
	if ap.ClientsCovered != 2 || ap.ClientsAssociated == nil || *ap.ClientsAssociated != 3 {
		t.Fatalf("coverage %d of %v", ap.ClientsCovered, ap.ClientsAssociated)
	}
}

func TestWiFiQualityPlacesClientsOnlyOnOneKnownRadio(t *testing.T) {
	t.Run("a client on two radios in the bucket is placed nowhere", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		edges = append(edges, wqEdge("02:00:00:00:00:02", "phy0-ap0"))
		ap := wqBuild(rows, edges, true, inventory)
		if ap.ClientsUnattributed != 1 || ap.Score != nil {
			t.Fatalf("unattributed %d score %v", ap.ClientsUnattributed, deref(ap.Score))
		}
		if r := wqRadioOf(t, ap, "radio0"); r.ClientsCovered != 1 || !near(*r.ClientExperience, 80) {
			t.Fatalf("radio0 took the roaming client: %+v", r)
		}
	})
	// Station reads that fail part-way leave the old association open without
	// seeing it again; the client may meanwhile have roamed and recorded its
	// experience on another radio. Not seen after the bucket: not placed.
	t.Run("an open association not seen again after the bucket places nobody", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		edges[1].LastSeen = wqBucket + 30_000
		ap := wqBuild(rows, edges, true, inventory)
		r := wqRadioOf(t, ap, "radio1")
		if r.ClientExperience != nil || r.ClientsCovered != 0 || ap.Score != nil || ap.ClientsUnattributed != 1 {
			t.Fatalf("radio1 = %+v, unattributed %d, score %v", r, ap.ClientsUnattributed, deref(ap.Score))
		}
	})
	t.Run("an interface the inventory does not name places nobody", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		edges[1].ParentPort = "phy9-ap0"
		ap := wqBuild(rows, edges, true, inventory)
		if ap.ClientsUnattributed != 1 || wqRadioOf(t, ap, "radio1").ClientExperience != nil {
			t.Fatalf("%+v", ap)
		}
	})
	t.Run("another access point's association does not count", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		other := int64(99)
		edges[1].ParentDeviceID = &other
		ap := wqBuild(rows, edges, true, inventory)
		if ap.ClientsUnattributed != 1 {
			t.Fatalf("%+v", ap)
		}
	})
	t.Run("a truncated association history places nobody", func(t *testing.T) {
		rows, edges, inventory := wqHealthy()
		ap := wqBuild(rows, edges, false, inventory)
		if ap.ClientsUnattributed != 2 || ap.Score != nil || ap.ClientsCovered != 0 {
			t.Fatalf("%+v", ap)
		}
		if r := wqRadioOf(t, ap, "radio0"); !strings.Contains(r.Reason, "association history") {
			t.Fatalf("reason %q", r.Reason)
		}
	})
	t.Run("no current inventory: no score, the radios still shown", func(t *testing.T) {
		rows, edges, _ := wqHealthy()
		ap := wqBuild(rows, edges, true, wifiInventory{})
		if ap.Score != nil || len(ap.Radios) != 2 || !strings.Contains(ap.Reason, "radio inventory") {
			t.Fatalf("%+v", ap)
		}
	})
}

func TestWiFiQualityAPI(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	now := apTo.Add(30 * time.Second)
	h.srv.Now = func() time.Time { return now }
	ap := seedAccessPoint(t, h, "Hall", now, []string{"ap"})
	gateway := seedAccessPoint(t, h, "Gateway", now, []string{"gateway"})
	newest := apTo.Add(-telemetry.DefaultWindow) // the last complete bucket
	confirming := wqRadio("radio0", "phy0-ap0")
	confirming.InterfacesSince, confirming.InventoryObservedAt = newest.Add(-time.Hour).UnixMilli(), apTo.UnixMilli()
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{ap.ID: {LastPollOK: true}},
		states:   map[int64][]radio.LiveState{ap.ID: {confirming}}}

	mac := "02:00:00:00:00:31"
	older := newest.Add(-time.Hour)
	var rows []store.RollupRow
	for i, at := range []time.Time{older, newest} {
		util := 30.0
		if at.Equal(older) {
			util = 90 // an older reading must not be the one shown
		}
		// Four polls per bucket, one flush each.
		first := int64(1_000 + 10*i)
		last := first + 3
		for kind, value := range map[telemetry.Kind]float64{
			telemetry.KindRadioUtilization: util, telemetry.KindRadioRetryDelta: 8, telemetry.KindRadioClients: 1,
		} {
			rows = append(rows, store.RollupRow{DeviceID: ap.ID, Kind: string(kind), Key: "radio0", TS: at.Unix(),
				Avg: value, Min: value, Max: value, Cnt: 4, PollFirst: first, PollLast: last})
		}
		rows = append(rows, store.RollupRow{DeviceID: ap.ID, Kind: string(telemetry.KindStaExperienceWiFiV1), Key: mac,
			TS: at.Unix(), Avg: 70, Min: 70, Max: 70, Cnt: 4, PollFirst: first, PollLast: last},
			store.RollupRow{DeviceID: ap.ID, Kind: string(telemetry.KindPollRadioSplit), TS: at.Unix(), Avg: 1, Min: 1, Max: 1, Cnt: 4,
				PollFirst: first, PollLast: last})
	}
	if err := h.db.WriteRollups(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SaveTopologyEdge(ctx, &model.TopologyEdge{ChildNode: "client:" + mac, ChildMAC: mac,
		ParentNode: "device:" + ap.MAC, ParentDeviceID: &ap.ID, ParentPort: "phy0-ap0", Medium: "wireless",
		Confidence: "measured", ValidFrom: older.UnixMilli(), LastSeen: apTo.UnixMilli()}); err != nil {
		t.Fatal(err)
	}

	w := h.do(http.MethodGet, "/api/v1/wifi-quality?device_id="+strconv.FormatInt(ap.ID, 10), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var got wifiQualityResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Formula.Name != "ap-wifi-v1" || got.Formula.ClientFormula != "wifi-v1" || len(got.AccessPoints) != 1 {
		t.Fatalf("response = %+v", got)
	}
	reading := got.AccessPoints[0]
	// .5*70 + .25*70 + .25*92 = 75.5, from the newest bucket only.
	if reading.Score == nil || !near(*reading.Score, 75.5) || reading.Freshness != "fresh" ||
		reading.BucketStart == nil || *reading.BucketStart != newest.UnixMilli() || reading.ClientsCovered != 1 {
		t.Fatalf("reading = %+v (score %v)", reading, deref(reading.Score))
	}

	// The dashboard carries the same reading.
	dash := readDashboard(t, h)
	if len(dash.AccessPoints) != 1 || dash.AccessPoints[0].WiFiQuality.Score == nil ||
		!near(*dash.AccessPoints[0].WiFiQuality.Score, 75.5) {
		t.Fatalf("dashboard access points = %+v", dash.AccessPoints)
	}

	// Later flushes of the newest bucket, from polls that began before it
	// ended, are merged into it rather than replacing it. One that counted the
	// radio's clients but read no utilization, retry or experience keeps the
	// reading the earlier polls made.
	late := func(poll int64, split float64, kinds ...telemetry.Kind) []store.RollupRow {
		out := []store.RollupRow{{DeviceID: ap.ID, Kind: string(telemetry.KindPollRadioSplit), TS: newest.Unix(),
			Avg: split, Min: split, Max: split, Cnt: 1, PollFirst: poll, PollLast: poll}}
		for _, kind := range kinds {
			out = append(out, store.RollupRow{DeviceID: ap.ID, Kind: string(kind), Key: "radio0", TS: newest.Unix(),
				Avg: 1, Min: 1, Max: 1, Cnt: 1, PollFirst: poll, PollLast: poll})
		}
		return out
	}
	score := func() *float64 {
		t.Helper()
		w := h.do(http.MethodGet, "/api/v1/wifi-quality?device_id="+strconv.FormatInt(ap.ID, 10), nil)
		var got wifiQualityResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.AccessPoints) != 1 {
			t.Fatalf("%d %s (%v)", w.Code, w.Body.String(), err)
		}
		return got.AccessPoints[0].Score
	}
	if err := h.db.WriteRollups(ctx, late(1_020, 1, telemetry.KindRadioClients)); err != nil {
		t.Fatal(err)
	}
	if s := score(); s == nil || !near(*s, 75.5) {
		t.Fatalf("after a late poll with the split and no inputs: score %v, want 75.5", deref(s))
	}
	// One whose split failed takes the score away, though every input row
	// it wrote looks complete: not every poll of the bucket placed its
	// clients on a radio.
	if err := h.db.WriteRollups(ctx, late(1_021, 0, telemetry.KindRadioClients, telemetry.KindRadioUtilization,
		telemetry.KindRadioRetryDelta)); err != nil {
		t.Fatal(err)
	}
	if s := score(); s != nil {
		t.Fatalf("after a late poll whose split failed: score %v, want none", *s)
	}

	// Six hours on, nothing newer: no reading at all, never the stale one relabelled.
	later := apTo.Add(dashboardWANWindow + time.Hour)
	h.srv.Now = func() time.Time { return later }
	w = h.do(http.MethodGet, "/api/v1/wifi-quality", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.AccessPoints) != 1 || got.AccessPoints[0].Score != nil || got.AccessPoints[0].Freshness != "unavailable" ||
		got.AccessPoints[0].Reason != wifiQualityNoReading {
		t.Fatalf("later = %+v", got.AccessPoints)
	}

	for path, code := range map[string]int{
		"/api/v1/wifi-quality?device_id=x":                                    http.StatusBadRequest,
		"/api/v1/wifi-quality?device_id=0":                                    http.StatusBadRequest,
		"/api/v1/wifi-quality?device_id=":                                     http.StatusBadRequest,
		"/api/v1/wifi-quality?device_id=1&device_id=1":                        http.StatusBadRequest,
		"/api/v1/wifi-quality?device_id=%ZZ":                                  http.StatusBadRequest,
		"/api/v1/wifi-quality?device_id=1&device_id=%ZZ":                      http.StatusBadRequest,
		"/api/v1/wifi-quality?device_id=999999":                               http.StatusNotFound,
		"/api/v1/wifi-quality?device_id=" + strconv.FormatInt(gateway.ID, 10): http.StatusNotFound,
	} {
		if w := h.do(http.MethodGet, path, nil); w.Code != code {
			t.Errorf("%s: %d, want %d", path, w.Code, code)
		}
	}
}
