package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

const apBuckets = 72

// apTo is the end of the dashboard window used by these tests: every clock in
// them is apTo plus a small offset, so bucket i starts at apTo-6h+i*5m.
var apTo = time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)

var apMACs int

// seedAccessPoint stores an adopted device last seen 10 s before now.
func seedAccessPoint(t *testing.T, h *harness, name string, now time.Time, functions []string) *store.Device {
	t.Helper()
	apMACs++
	seen := now.Add(-10 * time.Second).Unix()
	at := int64(1)
	d := &store.Device{
		MAC:  fmt.Sprintf("aa:bb:cc:01:00:%02x", apMACs),
		Host: "192.0.2.1", Name: name, Role: "ap", Functions: functions,
		LastSeen: &seen, AdoptedAt: &at,
	}
	if err := h.db.UpsertDevice(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

// apSeries maps an interface key to its value per bucket index.
type apSeries map[string]map[int]float64

func writeAPSeries(t *testing.T, h *harness, device *store.Device, kind telemetry.Kind, series apSeries) {
	t.Helper()
	from := apTo.Add(-dashboardWANWindow)
	var rows []store.RollupRow
	for key, buckets := range series {
		for i, value := range buckets {
			rows = append(rows, store.RollupRow{
				DeviceID: device.ID, Kind: string(kind), Key: key,
				TS:  from.Add(time.Duration(i) * telemetry.DefaultWindow).Unix(),
				Avg: value, Min: value, Max: value, Cnt: 5,
			})
		}
	}
	if len(rows) == 0 {
		return
	}
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func apAsOf(latest int) int64 {
	return apTo.Add(-dashboardWANWindow).UnixMilli() + int64(latest+1)*dashboardWANBucketMS
}

type apMetricCase struct {
	name    string
	sinceTo time.Duration // clock offset past the end of the window
	series  apSeries
	bss     apSeries        // per-BSS ap_clients stored alongside, which must not be read
	want    map[int]float64 // every other bucket must be null
	latest  int             // bucket the value and as_of come from; -1 for none
	status  string
}

func (tc apMetricCase) check(t *testing.T, metric dashboardMetric) {
	t.Helper()
	if len(metric.Points) != apBuckets {
		t.Fatalf("%d points, want %d", len(metric.Points), apBuckets)
	}
	from := apTo.Add(-dashboardWANWindow).UnixMilli()
	for i, point := range metric.Points {
		if point.TS != from+int64(i)*dashboardWANBucketMS {
			t.Fatalf("point %d ts = %d, want one entry per 5-minute bucket", i, point.TS)
		}
		want, ok := tc.want[i]
		switch {
		case ok && (point.Value == nil || *point.Value != want):
			t.Errorf("bucket %d = %v, want %v", i, deref(point.Value), want)
		case !ok && point.Value != nil:
			t.Errorf("bucket %d = %v, want null", i, *point.Value)
		}
	}
	if metric.Status != tc.status {
		t.Errorf("status = %q, want %q", metric.Status, tc.status)
	}
	if tc.latest < 0 {
		if metric.Value != nil || metric.AsOf != nil {
			t.Errorf("value %v as_of %v, want both null", deref(metric.Value), metric.AsOf)
		}
		return
	}
	if metric.Value == nil || *metric.Value != tc.want[tc.latest] {
		t.Errorf("value = %v, want %v", deref(metric.Value), tc.want[tc.latest])
	}
	if metric.AsOf == nil || *metric.AsOf != apAsOf(tc.latest) {
		t.Errorf("as_of = %v, want %d", metric.AsOf, apAsOf(tc.latest))
	}
}

func deref(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func runAPMetricCases(t *testing.T, kind telemetry.Kind, cases []apMetricCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.setup()
			now := apTo.Add(tc.sinceTo)
			h.srv.Now = func() time.Time { return now }
			ap := seedAccessPoint(t, h, "Lounge access point", now, []string{"ap"})
			writeAPSeries(t, h, ap, kind, tc.series)
			writeAPSeries(t, h, ap, telemetry.KindAPClients, tc.bss)

			aps := readDashboard(t, h).AccessPoints
			if len(aps) != 1 || aps[0].DeviceID != ap.ID {
				t.Fatalf("access points = %+v", aps)
			}
			if kind == telemetry.KindDeviceClients {
				tc.check(t, aps[0].Clients)
			} else {
				tc.check(t, aps[0].AirtimePct)
			}
		})
	}
}

func TestDashboardAccessPointClients(t *testing.T) {
	runAPMetricCases(t, telemetry.KindDeviceClients, []apMetricCase{
		{
			name:   "the complete total",
			series: apSeries{"": {70: 4, 71: 5}},
			want:   map[int]float64{70: 4, 71: 5}, latest: 71, status: "fresh",
		},
		{
			// In bucket 71 one BSS answered with zero and the other did not:
			// no complete total, so the value is bucket 70's, never that zero,
			// and it is shown with its age rather than as current.
			name:   "a BSS that did not answer in the newest bucket leaves the last complete total, with its age",
			series: apSeries{"": {69: 3, 70: 3}},
			bss:    apSeries{"phy0-ap0": {69: 2, 70: 2, 71: 0}, "phy1-ap0": {69: 1, 70: 1}},
			want:   map[int]float64{69: 3, 70: 3}, latest: 70, status: "last_observed",
		},
		{
			name:   "a missing total between samples stays null",
			series: apSeries{"": {66: 3, 67: 3, 71: 3}},
			want:   map[int]float64{66: 3, 67: 3, 71: 3}, latest: 71, status: "fresh",
		},
		{
			name:   "an observed zero stays zero",
			series: apSeries{"": {71: 0}},
			want:   map[int]float64{71: 0}, latest: 71, status: "fresh",
		},
		{
			name:    "a total from the newest bucket stays fresh until the next bucket completes",
			sinceTo: telemetry.DefaultWindow - time.Second,
			series:  apSeries{"": {71: 4}},
			want:    map[int]float64{71: 4}, latest: 71, status: "fresh",
		},
		{
			// Inside the WAN rule's ten minutes, but the newest five-minute
			// bucket is empty: the figure is an older count.
			name:   "a total one bucket old is last observed",
			series: apSeries{"": {70: 4}},
			want:   map[int]float64{70: 4}, latest: 70, status: "last_observed",
		},
		{
			name: "per-BSS counts alone are unavailable, not their sum",
			bss:  apSeries{"phy0-ap0": {71: 2}, "phy1-ap0": {71: 1}},
			want: nil, latest: -1, status: "unavailable",
		},
		{
			name:   "no samples is unavailable, not zero",
			series: nil,
			want:   nil, latest: -1, status: "unavailable",
		},
	})
}

func TestDashboardAccessPointAirtime(t *testing.T) {
	runAPMetricCases(t, telemetry.KindAPAirtime, []apMetricCase{
		{
			name: "highest BSS per radio, then the busiest radio",
			series: apSeries{
				"phy0-ap0": {70: 10, 71: 20},
				"phy0-ap1": {70: 10, 71: 30},
				"phy1-ap0": {70: 40, 71: 25},
			},
			want: map[int]float64{70: 40, 71: 30}, latest: 71, status: "fresh",
		},
		{
			name: "a BSS missing on a radio that still reports is not a gap",
			series: apSeries{
				"phy0-ap0": {69: 20, 70: 20, 71: 20},
				"phy0-ap1": {69: 30, 71: 30},
			},
			want: map[int]float64{69: 30, 70: 20, 71: 30}, latest: 71, status: "fresh",
		},
		{
			name: "a radio missing between its own samples nulls the bucket",
			series: apSeries{
				"phy0-ap0": {69: 50, 70: 50, 71: 50},
				"phy1-ap0": {69: 10, 71: 10},
			},
			want: map[int]float64{69: 50, 71: 50}, latest: 71, status: "fresh",
		},
		{
			name: "a radio that starts late is not a gap",
			series: apSeries{
				"phy0-ap0": {68: 10, 69: 10, 70: 10, 71: 10},
				"phy1-ap0": {70: 60, 71: 60},
			},
			want:   map[int]float64{68: 10, 69: 10, 70: 60, 71: 60},
			latest: 71, status: "fresh",
		},
		{
			name:   "a key without -ap is its own radio",
			series: apSeries{"wlan0": {71: 15}, "wlan1": {71: 35}},
			want:   map[int]float64{71: 35}, latest: 71, status: "fresh",
		},
		{
			name:   "an observed zero stays zero",
			series: apSeries{"phy0-ap0": {71: 0}},
			want:   map[int]float64{71: 0}, latest: 71, status: "fresh",
		},
		{
			name:    "old value is last observed",
			sinceTo: 4 * time.Minute,
			series:  apSeries{"phy0-ap0": {60: 12}},
			want:    map[int]float64{60: 12}, latest: 60, status: "last_observed",
		},
		{
			name:   "no samples is unavailable, not zero",
			series: nil,
			want:   nil, latest: -1, status: "unavailable",
		},
	})
}

func TestDashboardAccessPointsAreScopedPerDeviceAndDescribeAirtime(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := apTo.Add(2 * time.Minute)
	h.srv.Now = func() time.Time { return now }
	first := seedAccessPoint(t, h, "First", now, []string{"ap"})
	second := seedAccessPoint(t, h, "Second", now, []string{"ap"})
	writeAPSeries(t, h, first, telemetry.KindDeviceClients, apSeries{"": {71: 7}})
	writeAPSeries(t, h, second, telemetry.KindDeviceClients, apSeries{"": {71: 1}})
	writeAPSeries(t, h, second, telemetry.KindAPAirtime, apSeries{"phy0-ap0": {71: 23.5}})

	aps := readDashboard(t, h).AccessPoints
	if len(aps) != 2 {
		t.Fatalf("access points = %+v", aps)
	}
	if aps[0].Clients.Value == nil || *aps[0].Clients.Value != 7 ||
		aps[1].Clients.Value == nil || *aps[1].Clients.Value != 1 {
		t.Errorf("clients leaked between devices: %v / %v",
			deref(aps[0].Clients.Value), deref(aps[1].Clients.Value))
	}
	if aps[0].AirtimePct.Status != "unavailable" || aps[0].AirtimePct.Value != nil {
		t.Errorf("first access point took the other's airtime: %+v", aps[0].AirtimePct)
	}
	if aps[1].AirtimePct.Value == nil || *aps[1].AirtimePct.Value != 23.5 {
		t.Errorf("airtime = %v, want 23.5", deref(aps[1].AirtimePct.Value))
	}
	meaning := strings.ToLower(aps[1].AirtimePct.Meaning)
	if !strings.Contains(meaning, "busiest radio") || !strings.Contains(meaning, "hostapd") {
		t.Errorf("airtime meaning does not say what it is: %q", aps[1].AirtimePct.Meaning)
	}
	if aps[1].AirtimePct.Kind != "ap_airtime_pct" || aps[1].AirtimePct.Unit != "%" ||
		aps[1].Clients.Kind != "device_clients" || aps[1].Clients.Unit != "stations" {
		t.Errorf("metric identity = %+v / %+v", aps[1].Clients, aps[1].AirtimePct)
	}
}

func TestDashboardAccessPointsListOnlyAdoptedAPsInNameOrder(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := apTo.Add(2 * time.Minute)
	h.srv.Now = func() time.Time { return now }

	zed := seedAccessPoint(t, h, "zed", now, []string{"ap"})
	lower := seedAccessPoint(t, h, "alpha", now, []string{"ap", "switch"})
	bravo := seedAccessPoint(t, h, "Bravo", now, []string{"switch", "ap"})
	upper := seedAccessPoint(t, h, "ALPHA", now, []string{"ap"})
	seedAccessPoint(t, h, "Core switch", now, []string{"switch"})
	seedAccessPoint(t, h, "Edge router", now, []string{"gateway"})
	pending := seedAccessPoint(t, h, "Pending AP", now, []string{"ap"})
	pending.AdoptedAt = nil
	if err := h.db.UpsertDevice(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	// Stored data never makes a device an access point.
	writeAPSeries(t, h, pending, telemetry.KindDeviceClients, apSeries{"": {71: 9}})

	aps := readDashboard(t, h).AccessPoints
	var got []int64
	for _, ap := range aps {
		got = append(got, ap.DeviceID)
	}
	want := []int64{lower.ID, upper.ID, bravo.ID, zed.ID}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("access points = %v, want %v (name, case-insensitive, then id)", got, want)
	}
	devices := h.do(http.MethodGet, "/api/v1/devices", nil)
	if devices.Code != http.StatusOK {
		t.Fatalf("devices: %d", devices.Code)
	}
	list := h.json(devices)["devices"].([]any)
	for _, ap := range aps {
		var found bool
		for _, raw := range list {
			row := raw.(map[string]any)
			if int64(row["id"].(float64)) == ap.DeviceID {
				found = true
				if row["name"] != ap.Name || row["status"] != ap.Status {
					t.Errorf("device %d: list shows %v/%v, dashboard %q/%q",
						ap.DeviceID, row["name"], row["status"], ap.Name, ap.Status)
				}
			}
		}
		if !found {
			t.Errorf("device %d missing from the device list", ap.DeviceID)
		}
	}
}

func TestDashboardWithoutAccessPointsSerializesEmptyArray(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := apTo.Add(2 * time.Minute)
	h.srv.Now = func() time.Time { return now }
	for _, tc := range []struct {
		name  string
		setup func()
	}{
		{"empty fleet", func() {}},
		{"switch only", func() { seedAccessPoint(t, h, "Core switch", now, []string{"switch"}) }},
	} {
		tc.setup()
		w := h.do(http.MethodGet, "/api/v1/dashboard", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: dashboard %d %s", tc.name, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"access_points":[]`) {
			t.Errorf("%s: access_points is not an empty array in %s", tc.name, w.Body.String())
		}
	}
}

func TestDashboardAccessPointsSurviveStoreError(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := apTo.Add(2 * time.Minute)
	h.srv.Now = func() time.Time { return now }
	ap := seedAccessPoint(t, h, "Lounge access point", now, []string{"ap"})
	writeAPSeries(t, h, ap, telemetry.KindDeviceClients, apSeries{"": {71: 3}})
	devices, err := h.db.Devices(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// A cancelled context makes the rollup query fail; the device read above
	// already happened, as it does in the handler.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	from := apTo.Add(-dashboardWANWindow).UnixMilli()
	aps := h.srv.dashboardAccessPoints(ctx, devices, from, apTo.UnixMilli(), now)
	if len(aps) != 1 || aps[0].DeviceID != ap.ID {
		t.Fatalf("access points = %+v", aps)
	}
	for name, metric := range map[string]dashboardMetric{
		"clients": aps[0].Clients, "airtime": aps[0].AirtimePct,
	} {
		if metric.Status != "unavailable" || metric.Value != nil || metric.AsOf != nil ||
			len(metric.Points) != apBuckets {
			t.Errorf("%s after a store error = %+v", name, metric)
		}
	}
}
