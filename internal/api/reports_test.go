package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

var reportNow = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

func reportDevice(t *testing.T, h *harness, mac, name string, adopted int64) *store.Device {
	t.Helper()
	d := &store.Device{MAC: mac, Host: "192.0.2.1", Name: name, Role: "ap", AdoptedAt: &adopted}
	if err := h.db.UpsertDevice(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

func getRouterReport(t *testing.T, h *harness, from, to time.Time) routerReport {
	t.Helper()
	w := h.do(http.MethodGet, fmt.Sprintf("/api/v1/reports/routers?from=%d&to=%d", from.Unix(), to.Unix()), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("router report: %d %s", w.Code, w.Body.String())
	}
	var out routerReport
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// polls is one five-minute window of n polls, answered of them answered, as
// telemetry.Store.Flush writes it; the store derives its poll_window_answered
// row.
func polls(dev int64, ts time.Time, n int, answered int) []store.RollupRow {
	avg := float64(answered) / float64(n)
	lo, hi := 0.0, 1.0
	if answered == n {
		lo = 1
	}
	if answered == 0 {
		hi = 0
	}
	return []store.RollupRow{
		{DeviceID: dev, Kind: string(telemetry.KindPollAnswered), TS: ts.Unix(), Avg: avg, Min: lo, Max: hi, Cnt: n},
	}
}

// The main risk: an hour in which the controller made no poll (stopped,
// restarting, the device paused) is a gap. It lowers coverage and leaves
// availability exactly where the polled intervals put it.
func TestRouterReportTreatsUnpolledTimeAsAGapNotAnOutage(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return reportNow }
	from := reportNow.Add(-time.Hour)
	dev := reportDevice(t, h, "02:00:5e:00:00:01", "Gateway", from.Add(-24*time.Hour).Unix())

	var rows []store.RollupRow
	for i := 0; i < 12; i++ {
		ts := from.Add(time.Duration(i) * 5 * time.Minute)
		switch {
		case i < 4: // answered every poll
			rows = append(rows, polls(dev.ID, ts, 5, 5)...)
		case i == 4: // the router stopped answering: polled, unanswered
			rows = append(rows, polls(dev.ID, ts, 3, 0)...)
		case i < 10: // the controller was down: no poll, no row
		default: // back, answering
			rows = append(rows, polls(dev.ID, ts, 5, 5)...)
		}
	}
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}

	r := getRouterReport(t, h, from, reportNow)
	if len(r.Routers) != 1 {
		t.Fatalf("routers = %+v", r.Routers)
	}
	a := r.Routers[0].Availability
	if a.Expected != 12 || a.Observed != 7 || a.Silent == nil || *a.Silent != 1 || a.Polls != 33 || a.Answered != 30 {
		t.Fatalf("availability = %+v, want 7 of 12 intervals observed, 1 silent, 30 of 33 polls", a)
	}
	// Six answering intervals and one silent one: 6/7, not 6/12 and not 30/33.
	if a.Value == nil || *a.Value < 0.857 || *a.Value > 0.858 {
		t.Fatalf("availability value = %v, want 6/7", a.Value)
	}
}

// Before the kind was first recorded nothing could be, so those intervals are
// not expected; and a router adopted mid-period is expected only from then.
func TestRouterReportExpectsNothingBeforeHistoryStartsOrAdoption(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return reportNow }
	from := reportNow.Add(-time.Hour)
	shipped := from.Add(30 * time.Minute)
	old := reportDevice(t, h, "02:00:5e:00:00:01", "Old router", from.Add(-24*time.Hour).Unix())
	late := reportDevice(t, h, "02:00:5e:00:00:02", "New router", from.Add(45*time.Minute+10*time.Second).Unix())

	var rows []store.RollupRow
	for ts := shipped; ts.Before(reportNow); ts = ts.Add(5 * time.Minute) {
		rows = append(rows, polls(old.ID, ts, 5, 5)...)
		// Memory was stored all along; its coverage runs from adoption.
	}
	for ts := from; ts.Before(reportNow); ts = ts.Add(5 * time.Minute) {
		rows = append(rows, store.RollupRow{DeviceID: old.ID, Kind: string(telemetry.KindMemPct), TS: ts.Unix(), Avg: 40, Min: 40, Max: 40, Cnt: 5})
	}
	rows = append(rows, polls(late.ID, from.Add(55*time.Minute), 5, 5)...)
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	// The hourly fold files the first record under 11:00; history still
	// starts at the first five-minute record, not the hour that holds it.
	if err := h.db.FoldHourly(context.Background(), reportNow); err != nil {
		t.Fatal(err)
	}

	r := getRouterReport(t, h, from, reportNow)
	if r.HistoryStart == nil || *r.HistoryStart != shipped.Unix() {
		t.Fatalf("history start = %v, want %d", r.HistoryStart, shipped.Unix())
	}
	byName := map[string]routerReportRow{}
	for _, row := range r.Routers {
		byName[row.Name] = row
	}
	if a := byName["Old router"].Availability; a.Expected != 6 || a.Observed != 6 || a.Value == nil || *a.Value != 1 {
		t.Fatalf("old router availability = %+v, want 6 of 6 since history began", a)
	}
	if m := byName["Old router"].Memory; m.Expected != 12 || m.Observed != 12 {
		t.Fatalf("old router memory coverage = %+v, want 12 of 12", m)
	}
	// Adopted inside the 12:45 interval: that interval and the two after.
	if a := byName["New router"].Availability; a.Expected != 3 || a.Observed != 1 {
		t.Fatalf("new router availability = %+v, want 1 of 3 since adoption", a)
	}
}

func TestRouterReportWithNoPollHistoryHasNoAvailability(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return reportNow }
	reportDevice(t, h, "02:00:5e:00:00:01", "Gateway", 1)
	r := getRouterReport(t, h, reportNow.Add(-time.Hour), reportNow)
	a := r.Routers[0].Availability
	if r.HistoryStart != nil || a.Value != nil || a.Expected != 0 {
		t.Fatalf("history %v, availability %+v; want none expected before the kind is recorded", r.HistoryStart, a)
	}
}

// CPU with no stored point (every poll settling or unavailable) is no figure;
// a router that really was idle is 0 %, observed. The two never merge.
func TestRouterReportCPUNoSamplesIsNotZero(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return reportNow }
	from := reportNow.Add(-time.Hour)
	unread := reportDevice(t, h, "02:00:5e:00:00:01", "Unread", from.Add(-24*time.Hour).Unix())
	idle := reportDevice(t, h, "02:00:5e:00:00:02", "Idle", from.Add(-24*time.Hour).Unix())
	var rows []store.RollupRow
	for ts := from; ts.Before(reportNow); ts = ts.Add(5 * time.Minute) {
		rows = append(rows, polls(unread.ID, ts, 5, 5)...)
		rows = append(rows, polls(idle.ID, ts, 5, 5)...)
		rows = append(rows, store.RollupRow{DeviceID: idle.ID, Kind: string(telemetry.KindCPUPct), TS: ts.Unix(), Cnt: 5})
	}
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	byName := map[string]routerReportRow{}
	for _, row := range getRouterReport(t, h, from, reportNow).Routers {
		byName[row.Name] = row
	}
	if c := byName["Unread"].CPU; c.Average != nil || c.Peak != nil || c.Observed != 0 {
		t.Fatalf("unread CPU = %+v, want no figure and nothing observed", c)
	}
	if c := byName["Idle"].CPU; c.Average == nil || *c.Average != 0 || c.Peak == nil || *c.Peak != 0 || c.Observed != 12 {
		t.Fatalf("idle CPU = %+v, want 0 %% observed in all 12 intervals", c)
	}
}

// Thirty days reads the hourly table, and availability still weights each
// five-minute window once: six windows of five answered polls and five of
// one unanswered poll (backoff) are 6/11 on either grid, not the 30/35 = 86 %
// a poll-weighted hour would say. A window the controller did not poll
// lowers coverage in five-minute windows, inside an hour too.
func TestRouterReportKeepsWindowWeightingInHourlyRollups(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return reportNow }
	dev := reportDevice(t, h, "02:00:5e:00:00:01", "Gateway", 1)
	hour := reportNow.Add(-48 * time.Hour)
	var rows []store.RollupRow
	for i := 0; i < 12; i++ {
		ts := hour.Add(time.Duration(i) * 5 * time.Minute)
		switch {
		case i < 6:
			rows = append(rows, polls(dev.ID, ts, 5, 5)...)
		case i < 11:
			rows = append(rows, polls(dev.ID, ts, 1, 0)...)
		default: // the controller made no poll in the last window
		}
	}
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	if err := h.db.FoldHourly(context.Background(), reportNow); err != nil {
		t.Fatal(err)
	}

	short := getRouterReport(t, h, hour, hour.Add(time.Hour)).Routers[0].Availability
	long := getRouterReport(t, h, reportNow.Add(-30*24*time.Hour), reportNow)
	a := long.Routers[0].Availability
	if long.Resolution != "1h" || short.Value == nil || a.Value == nil {
		t.Fatalf("resolution %s, five-minute %+v, hourly %+v", long.Resolution, short, a)
	}
	// Six answering windows of eleven polled: 6/11 on both grids.
	if math.Abs(*short.Value-6.0/11) > 1e-9 || math.Abs(*a.Value-6.0/11) > 1e-9 {
		t.Fatalf("availability five-minute %v, hourly %v; want 6/11 on both", *short.Value, *a.Value)
	}
	if a.IntervalSeconds != 300 || a.Expected != 48*12 || a.Observed != 11 || a.Polls != 35 || a.Answered != 30 || a.Silent != nil {
		t.Fatalf("hourly availability = %+v; want 11 of 576 five-minute windows, 30 of 35 polls, no silent count", a)
	}
}

// Time past the controller's clock is not expected, and an interface with
// retained history from before the period's end but no row in the period
// still shows, unobserved; one first stored after the period does not.
func TestRouterReportExpectsNothingFutureAndKeepsUnobservedInterfaces(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return reportNow }
	from := reportNow.Add(-time.Hour)
	dev := reportDevice(t, h, "02:00:5e:00:00:01", "Gateway", 1)
	rows := polls(dev.ID, from, 5, 5)
	rows = append(rows,
		store.RollupRow{DeviceID: dev.ID, Kind: string(telemetry.KindIfaceRx), Key: "wan",
			TS: from.Add(-2 * time.Hour).Unix(), Avg: 10, Min: 10, Max: 10, Cnt: 4},
		store.RollupRow{DeviceID: dev.ID, Kind: string(telemetry.KindIfaceRx), Key: "lan",
			TS: from.Add(10 * time.Minute).Unix(), Avg: 10, Min: 10, Max: 10, Cnt: 4})
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	r := getRouterReport(t, h, from, reportNow.Add(time.Hour))
	row := r.Routers[0]
	if a := row.Availability; a.Expected != 12 || a.Observed != 1 {
		t.Fatalf("availability = %+v, want 1 of the 12 windows up to now", a)
	}
	if len(row.Interfaces) != 2 || row.Interfaces[1].Key != "wan" || row.Interfaces[1].RX.Observed != 0 ||
		row.Interfaces[1].RX.Expected != 12 || row.Interfaces[1].RX.Average != nil {
		t.Fatalf("interfaces = %+v, want lan, then wan unobserved, 0 of 12", row.Interfaces)
	}
	earlier := getRouterReport(t, h, from.Add(-90*time.Minute), from.Add(-30*time.Minute)).Routers[0]
	if len(earlier.Interfaces) != 1 || earlier.Interfaces[0].Key != "wan" {
		t.Fatalf("earlier period's interfaces = %+v, want wan alone: lan was first stored after it", earlier.Interfaces)
	}
}

func TestRouterReportRejectsBadRanges(t *testing.T) {
	h := newHarness(t)
	h.setup()
	for _, q := range []string{"", "?from=10", "?from=20&to=10", "?from=a&to=b", "?from=1&to=99999999999",
		"?from=4102440000&to=4102450000"} {
		if w := h.do(http.MethodGet, "/api/v1/reports/routers"+q, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", q, w.Code)
		}
	}
}
