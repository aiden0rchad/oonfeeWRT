package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

func readSignal(t *testing.T, h *harness) SignalMatrixResult {
	t.Helper()
	w := h.do(http.MethodGet, "/api/v1/clients/signal", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var got SignalMatrixResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func signalRow(t *testing.T, res SignalMatrixResult, mac string) SignalClient {
	t.Helper()
	for _, c := range res.Clients {
		if c.MAC == mac {
			return c
		}
	}
	t.Fatalf("no row for %s in %+v", mac, res.Clients)
	return SignalClient{}
}

// A client weak on its AP for longer than the owner's dwell, whose BSS was
// told about another AP of its network that broadcasts now, is flagged
// sticky with every input; one weak on an AP whose network has no other BSS
// is not; an AP that never reported a client has no cell (unknown), not a
// weak one. Nothing asks a router: the answer is stored rollups, the last
// poll held in memory and the last neighbour cycle.
func TestSignalMatrixAndStickyInference(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	now := apTo.Add(90 * time.Second)
	h.srv.Now = func() time.Time { return now }
	hall := seedAccessPoint(t, h, "Hall", now, []string{"ap"})
	study := seedAccessPoint(t, h, "Study", now, []string{"ap"})
	garage := seedAccessPoint(t, h, "Garage", now, []string{"ap"})
	attic := seedAccessPoint(t, h, "Attic", now, []string{"ap"})

	const sticky, alone, strong, back, half = "02:00:00:00:31:01", "02:00:00:00:31:02", "02:00:00:00:31:03", "02:00:00:00:31:04", "02:00:00:00:31:05"
	signal := func(v int) *int { return &v }
	h.fleet.stations = map[int64]collector.LiveStationSet{
		hall.ID:   {sticky: {{Iface: "phy0-ap0", Signal: signal(-82)}}, back: {{Iface: "phy0-ap0", Signal: signal(-80)}}},
		study.ID:  {strong: {{Iface: "phy0-ap0", Signal: signal(-50)}}},
		garage.ID: {alone: {{Iface: "phy0-ap0", Signal: signal(-84)}}},
	}
	// Attic's last poll did not read it whole.
	h.fleet.partialStations = map[int64]collector.LiveStationSet{attic.ID: {half: {{Iface: "phy0-ap0", Signal: signal(-85)}}}}
	broadcast := func() {
		h.fleet.aps = map[int64][]collector.AP{
			hall.ID: {{Iface: "phy0-ap0", SSID: "home", BSSID: "02:00:00:aa:00:01", Freq: 5180},
				{Iface: "phy1-ap0", SSID: "home", BSSID: "02:00:00:aa:00:11", Freq: 2412}},
			study.ID:  {{Iface: "phy0-ap0", SSID: "home", BSSID: "02:00:00:aa:00:02", Freq: 5200}},
			garage.ID: {{Iface: "phy0-ap0", SSID: "iot", BSSID: "02:00:00:aa:00:03", Freq: 5180}},
			attic.ID:  {{Iface: "phy0-ap0", SSID: "home", BSSID: "02:00:00:aa:00:04", Freq: 5180}},
		}
	}
	broadcast()
	newest := apTo.Add(-5 * time.Minute) // the last flushed bucket
	var rows []store.RollupRow
	rssi := func(dev *store.Device, mac string, at time.Time, v float64) {
		rows = append(rows, store.RollupRow{DeviceID: dev.ID, Kind: string(telemetry.KindStaRSSI), Key: mac,
			TS: at.Unix(), Avg: v, Min: v, Max: v, Cnt: 5})
	}
	for i := 0; i < 6; i++ { // 30 minutes below -75
		at := newest.Add(-time.Duration(i) * 5 * time.Minute)
		rssi(hall, sticky, at, -82)
		rssi(hall, back, at, -80)
		rssi(garage, alone, at, -84)
		rssi(study, strong, at, -50)
		rssi(attic, half, at, -85)
	}
	rssi(hall, sticky, newest.Add(-35*time.Minute), -60) // before the run
	rssi(study, sticky, newest.Add(-2*time.Hour), -58)   // last time it was on Study
	rssi(study, back, newest.Add(-15*time.Minute), -60)  // on Study a quarter of an hour ago, then back
	if err := h.db.WriteRollups(ctx, rows); err != nil {
		t.Fatal(err)
	}
	runAt := now.Add(-10 * time.Minute)
	hallList := []NeighbourRef{
		{DeviceID: study.ID, Iface: "phy0-ap0", BSSID: "02:00:00:aa:00:02", SSID: "home"},
		{DeviceID: hall.ID, Iface: "phy1-ap0", BSSID: "02:00:00:aa:00:11", SSID: "home"}, // its own other radio
		{BSSID: "02:00:00:aa:00:99", SSID: "home"},                                       // kept by Union, gone since
		{BSSID: "02:00:00:aa:00:03", SSID: "iot"},                                        // another network
	}
	neighbours := func(at time.Time, fromHall []NeighbourRef) {
		h.srv.LastNeighbours = func() (*NeighbourResult, string, time.Time, bool) {
			return &NeighbourResult{Lists: []NeighbourList{
				{DeviceID: hall.ID, Iface: "phy0-ap0", BSSID: "02:00:00:aa:00:01", SSID: "home", Neighbours: fromHall},
				{DeviceID: study.ID, Iface: "phy0-ap0", BSSID: "02:00:00:aa:00:02", SSID: "home",
					Neighbours: []NeighbourRef{{DeviceID: hall.ID, Iface: "phy0-ap0", BSSID: "02:00:00:aa:00:01", SSID: "home"}}},
				{DeviceID: garage.ID, Iface: "phy0-ap0", BSSID: "02:00:00:aa:00:03", SSID: "iot", Neighbours: []NeighbourRef{}},
			}}, "", at, true
		}
	}
	neighbours(runAt, hallList)

	// Off until an owner sets a threshold: nothing is judged, and the matrix
	// is still served.
	off := readSignal(t, h)
	if off.Setting.RSSIDBm != nil || signalRow(t, off, sticky).Sticky.State != stickyOff || !signalRow(t, off, sticky).Sticky.Inferred {
		t.Fatalf("off = %+v", off)
	}
	// Leaving rssi_dbm out is refused, not taken as "off".
	if w := h.do(http.MethodPut, "/api/v1/clients/sticky-threshold", map[string]any{"dwell_min": 20, "revision": 0}); w.Code != http.StatusBadRequest {
		t.Fatalf("missing rssi_dbm: %d %s", w.Code, w.Body.String())
	}
	w := h.do(http.MethodPut, "/api/v1/clients/sticky-threshold", map[string]any{"rssi_dbm": -75, "dwell_min": 20, "revision": 0})
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, "/api/v1/clients/sticky-threshold", map[string]any{"rssi_dbm": -70, "dwell_min": 20, "revision": 0}); w.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body.String())
	}
	if w := h.do(http.MethodPut, "/api/v1/clients/sticky-threshold", map[string]any{"rssi_dbm": -40, "dwell_min": 20, "revision": 1}); w.Code != http.StatusBadRequest {
		t.Fatalf("out of range: %d %s", w.Code, w.Body.String())
	}

	res := readSignal(t, h)
	if len(res.AccessPoints) != 4 || res.Sources[0].Name != "hostapd" || res.Sources[1].Name != "iwinfo" || res.Sources[2].Used {
		t.Fatalf("columns/sources = %+v %+v", res.AccessPoints, res.Sources)
	}
	got := signalRow(t, res, sticky)
	in := got.Sticky.Inputs
	if got.Sticky.State != "sticky" || !got.Sticky.Inferred || in.DeviceID == nil || *in.DeviceID != hall.ID ||
		in.SSID != "home" || in.DwellS != 30*60 || in.WeakSince == nil || *in.WeakSince != newest.Add(-25*time.Minute).UnixMilli() ||
		in.ThresholdDBm == nil || *in.ThresholdDBm != -75 || in.MinDwellS != 20*60 ||
		in.NeighbourRunAt == nil || *in.NeighbourRunAt != runAt.Unix() || len(in.Candidates) != 4 {
		t.Fatalf("sticky = %+v", got.Sticky)
	}
	// Only Study counts: the own other radio, the BSSID nobody broadcasts and
	// the other network are shown, each with why it was not counted.
	counted := 0
	for _, c := range in.Candidates {
		if c.Counted {
			counted++
			if c.DeviceID == nil || *c.DeviceID != study.ID || c.ReadingDBm == nil || *c.ReadingDBm != -58 || c.RuledOut {
				t.Fatalf("candidate = %+v", c)
			}
		} else if c.NotCountedWhy == "" {
			t.Fatalf("uncounted without a reason: %+v", c)
		}
	}
	if counted != 1 {
		t.Fatalf("counted %d of %+v", counted, in.Candidates)
	}
	// Hall (live and stored) and Study (stored); Garage never reported it.
	if len(got.Cells) != 2 || got.Cells[0].DeviceID != hall.ID || !got.Cells[0].Live || *got.Cells[0].LiveDBm != -82 ||
		got.Cells[0].Buckets != 7 || got.Cells[1].DeviceID != study.ID || got.Cells[1].Live || *got.Cells[1].LastDBm != -58 {
		t.Fatalf("cells = %+v", got.Cells)
	}
	if s := signalRow(t, res, alone).Sticky; s.State != "weak_no_alternative" || s.Inputs.DwellS != 30*60 || len(s.Inputs.Candidates) != 0 {
		t.Fatalf("alone = %+v", s)
	}
	if s := signalRow(t, res, strong).Sticky; s.State != "not_weak" {
		t.Fatalf("strong = %+v", s)
	}
	// Back from Study: the run counts only the three buckets after its stay there.
	if s := signalRow(t, res, back).Sticky; s.State != "weak_short" || s.Inputs.DwellS != 15*60 || s.Inputs.ElsewhereAt == nil {
		t.Fatalf("back = %+v", s)
	}
	if s := signalRow(t, res, half).Sticky; s.State != stickyIncomplete {
		t.Fatalf("partial read = %+v", s)
	}

	for _, tc := range []struct {
		name  string
		setup func()
		want  string
	}{
		// A list naming only the AP's own other radio and other networks is
		// nowhere better: one dual-band AP is not two access points.
		{"own radio and other networks only", func() { neighbours(runAt, hallList[1:]) }, "weak_no_alternative"},
		{"a cycle older than three automatic ones", func() { neighbours(now.Add(-50*time.Minute), hallList) }, stickyNoNeighbourRun},
		{"the interface broadcasts another BSS since the cycle", func() {
			h.fleet.aps[hall.ID][0].BSSID = "02:00:00:aa:00:21"
		}, stickyBSSUnlisted},
		{"the only candidate stopped broadcasting", func() { delete(h.fleet.aps, study.ID) }, "weak_no_alternative"},
		{"the only candidate is on another band", func() { h.fleet.aps[study.ID][0].Freq = 2437 }, "weak_no_alternative"},
		{"the only candidate's band is unknown", func() { h.fleet.aps[study.ID][0].Freq = 0 }, "weak_no_alternative"},
		{"another AP claims the candidate's BSSID", func() { h.fleet.aps[attic.ID][0].BSSID = "02:00:00:aa:00:02" }, "weak_no_alternative"},
		// Without a neighbour cycle since start, a weak client cannot be said
		// to have had somewhere to go.
		{"no cycle since start", func() {
			h.srv.LastNeighbours = func() (*NeighbourResult, string, time.Time, bool) { return nil, "", time.Time{}, false }
		}, stickyNoNeighbourRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broadcast()
			neighbours(runAt, hallList)
			tc.setup()
			if s := signalRow(t, readSignal(t, h), sticky).Sticky; s.State != tc.want {
				t.Fatalf("got %s (%s), want %s", s.State, s.Reason, tc.want)
			}
		})
	}
	broadcast()
	neighbours(runAt, hallList)

	// The only candidate stopped answering: Broadcasting still holds its last
	// good inventory, but an AP silent past its offline window counts for
	// nothing, and neither do the clients it last listed.
	if err := h.db.SetLastSeen(ctx, study.ID, now.Add(-time.Hour).Unix(), "backoff"); err != nil {
		t.Fatal(err)
	}
	res = readSignal(t, h)
	if s := signalRow(t, res, sticky).Sticky; s.State != "weak_no_alternative" || s.Inputs.Candidates[0].Counted ||
		!strings.Contains(s.Inputs.Candidates[0].NotCountedWhy, "not answered") {
		t.Fatalf("silent candidate = %+v", s)
	}
	if s := signalRow(t, res, strong).Sticky; s.State != stickyNotAssociated {
		t.Fatalf("client of a silent AP = %+v", s)
	}
	// Its latest poll failed a moment ago: last_seen is the failure's time,
	// inside the window, but neither its clients nor its BSSes count.
	if err := h.db.SetLastSeen(ctx, study.ID, now.Add(-10*time.Second).Unix(), "backoff"); err != nil {
		t.Fatal(err)
	}
	res = readSignal(t, h)
	if s := signalRow(t, res, sticky).Sticky; s.State != "weak_no_alternative" || s.Inputs.Candidates[0].Counted ||
		!strings.Contains(s.Inputs.Candidates[0].NotCountedWhy, "latest poll failed") {
		t.Fatalf("candidate after a recent failed poll = %+v", s)
	}
	if s := signalRow(t, res, strong).Sticky; s.State != stickyNotAssociated {
		t.Fatalf("client of an AP whose latest poll failed = %+v", s)
	}
	if err := h.db.SetLastSeen(ctx, study.ID, now.Add(-10*time.Second).Unix(), "ok"); err != nil {
		t.Fatal(err)
	}
	// It answers, but its latest poll did not read what it broadcasts: the
	// cached BSS list is no evidence of now.
	h.fleet.apsStale = map[int64]bool{study.ID: true}
	if s := signalRow(t, readSignal(t, h), sticky).Sticky; s.State != "weak_no_alternative" || s.Inputs.Candidates[0].Counted ||
		!strings.Contains(s.Inputs.Candidates[0].NotCountedWhy, "did not read what it broadcasts") {
		t.Fatalf("candidate with an unread inventory = %+v", s)
	}
	h.fleet.apsStale = nil

	// The clock was set back by more than the six-hour lookback, past a
	// stronger bucket stored later: the older weak buckets are not the
	// newest, so nothing is judged.
	if err := h.db.WriteRollups(ctx, []store.RollupRow{{DeviceID: hall.ID, Kind: string(telemetry.KindStaRSSI), Key: sticky,
		TS: now.Add(6*time.Hour + 5*time.Minute).Unix(), Avg: -55, Min: -55, Max: -55, Cnt: 5}}); err != nil {
		t.Fatal(err)
	}
	if s := signalRow(t, readSignal(t, h), sticky).Sticky; s.State != "no_recent_reading" || !strings.Contains(s.Reason, "clock") {
		t.Fatalf("after a clock rollback = %+v", s)
	}
}
