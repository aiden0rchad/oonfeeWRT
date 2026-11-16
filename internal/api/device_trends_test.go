package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// trendNow is 12:02, so the window is [12:00 yesterday, 12:00 today) and
// bucket i starts at trendFrom + i*5m.
var (
	trendNow  = time.Date(2026, 8, 22, 12, 2, 0, 0, time.UTC)
	trendTo   = trendNow.Truncate(telemetry.DefaultWindow)
	trendFrom = trendTo.Add(-24 * time.Hour)
)

const trendBuckets = 288

func trendHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.setup()
	h.srv.Now = func() time.Time { return trendNow }
	return h
}

// writeTrendRows stores one rollup per listed bucket index.
func writeTrendRows(t *testing.T, h *harness, device *store.Device, kind telemetry.Kind,
	key string, buckets map[int]float64) {
	t.Helper()
	var rows []store.RollupRow
	for i, value := range buckets {
		rows = append(rows, store.RollupRow{
			DeviceID: device.ID, Kind: string(kind), Key: key,
			TS:  trendFrom.Add(time.Duration(i) * telemetry.DefaultWindow).Unix(),
			Avg: value, Min: value, Max: value, Cnt: 5,
		})
	}
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func readTrends(t *testing.T, h *harness) deviceTrends {
	t.Helper()
	w := h.do(http.MethodGet, "/api/v1/devices/trends", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("trends: %d %s", w.Code, w.Body.String())
	}
	var out deviceTrends
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func trendOf(t *testing.T, out deviceTrends, id int64) deviceTrend {
	t.Helper()
	for _, trend := range out.Devices {
		if trend.DeviceID == id {
			return trend
		}
	}
	t.Fatalf("device %d is not listed: %+v", id, out.Devices)
	return deviceTrend{}
}

func trendAsOf(bucket int) int64 {
	return trendFrom.UnixMilli() + int64(bucket+1)*dashboardWANBucketMS
}

// wantValues checks every bucket: listed ones equal, all others null.
func wantValues(t *testing.T, got []*float64, want map[int]float64) {
	t.Helper()
	if len(got) != trendBuckets {
		t.Fatalf("%d buckets, want %d", len(got), trendBuckets)
	}
	for i, v := range got {
		w, ok := want[i]
		switch {
		case ok && (v == nil || *v != w):
			t.Errorf("bucket %d = %v, want %v", i, deref(v), w)
		case !ok && v != nil:
			t.Errorf("bucket %d = %v, want null", i, *v)
		}
	}
}

func TestDeviceTrendsAccessPointSumsBSSAndKeepsGapsAsNull(t *testing.T) {
	h := trendHarness(t)
	ap := seedAccessPoint(t, h, "Lounge access point", trendNow, []string{"ap"})
	// Two BSS. phy0-ap0 stops reporting for bucket 2 while phy1-ap0 still
	// does; phy1-ap0 skips bucket 1 while phy0-ap0 reports. Each is a
	// mid-series gap of one source, so folding the other alone would drop it.
	writeTrendRows(t, h, ap, telemetry.KindAPClients, "phy0-ap0",
		map[int]float64{0: 2, 1: 3, 3: 4, 100: 5, 287: 6})
	writeTrendRows(t, h, ap, telemetry.KindAPClients, "phy1-ap0",
		map[int]float64{0: 1, 2: 1, 3: 2})
	// A different kind on the same device must not leak into the series.
	writeTrendRows(t, h, ap, telemetry.KindAPAirtime, "phy0-ap0", map[int]float64{150: 80})

	out := readTrends(t, h)
	if out.From != trendFrom.UnixMilli() || out.To != trendTo.UnixMilli() ||
		out.BucketMS != 300_000 || out.Resolution != "5m" {
		t.Fatalf("window = %+v", out)
	}
	trend := trendOf(t, out, ap.ID)
	if trend.Kind == nil || *trend.Kind != "ap_clients" || trend.Key != nil ||
		trend.Unit != "stations" || trend.Reason != "" {
		t.Fatalf("access point trend identity = %+v", trend)
	}
	wantValues(t, trend.Values, map[int]float64{
		0:   3, // 2+1
		3:   6, // 4+2
		100: 5, // phy1-ap0 stopped reporting after bucket 3: not a gap
		287: 6,
	})
	if trend.AsOf == nil || *trend.AsOf != trendAsOf(287) || *trend.AsOf != out.To {
		t.Fatalf("as_of = %v, want end of the newest bucket %d", trend.AsOf, trendAsOf(287))
	}
}

func TestDeviceTrendsPlaceBucketsAcrossTheWindowAndIgnoreRowsOutsideIt(t *testing.T) {
	h := trendHarness(t)
	ap := seedAccessPoint(t, h, "Edge access point", trendNow, []string{"ap"})
	rows := []store.RollupRow{
		{DeviceID: ap.ID, Kind: "ap_clients", Key: "phy0-ap0",
			TS: trendFrom.Add(-telemetry.DefaultWindow).Unix(), Avg: 99, Cnt: 5}, // before
		{DeviceID: ap.ID, Kind: "ap_clients", Key: "phy0-ap0", TS: trendFrom.Unix(), Avg: 1, Cnt: 5},
		{DeviceID: ap.ID, Kind: "ap_clients", Key: "phy0-ap0",
			TS: trendTo.Add(-telemetry.DefaultWindow).Unix(), Avg: 2, Cnt: 5},
		{DeviceID: ap.ID, Kind: "ap_clients", Key: "phy0-ap0", TS: trendTo.Unix(), Avg: 99, Cnt: 5}, // after
	}
	if err := h.db.WriteRollups(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	trend := trendOf(t, readTrends(t, h), ap.ID)
	// Bucket 0 and 287 hold values and 1..286 is one long gap between them,
	// which is a gap of the only source, so those are null rather than 0.
	wantValues(t, trend.Values, map[int]float64{0: 1, 287: 2})
	if trend.AsOf == nil || *trend.AsOf != trendAsOf(287) {
		t.Fatalf("as_of = %v", trend.AsOf)
	}
}

func TestDeviceTrendsWithNoStoredValuesAreAllNullAndAsOfNull(t *testing.T) {
	h := trendHarness(t)
	ap := seedAccessPoint(t, h, "Quiet access point", trendNow, []string{"ap"})
	trend := trendOf(t, readTrends(t, h), ap.ID)
	wantValues(t, trend.Values, nil)
	if trend.AsOf != nil {
		t.Fatalf("as_of = %d, want null", *trend.AsOf)
	}
	if trend.Kind == nil || trend.Reason != "" {
		t.Fatalf("a device with a suitable series but no data must keep its kind: %+v", trend)
	}
}

func TestDeviceTrendsGatewayUsesOnlyTheProvenWANInterface(t *testing.T) {
	h := trendHarness(t)
	gateway := seedDashboardGateway(t, h, "routing-gateway", "wan0", trendNow, trendNow)
	writeTrendRows(t, h, gateway, telemetry.KindIfaceRx, "wan0", map[int]float64{10: 1000, 11: 1500, 13: 2500})
	// Real series that are not the proven WAN.
	writeTrendRows(t, h, gateway, telemetry.KindIfaceRx, "br-lan", map[int]float64{11: 99999, 200: 99999})
	writeTrendRows(t, h, gateway, telemetry.KindIfaceTx, "wan0", map[int]float64{11: 77777})
	writeTrendRows(t, h, gateway, telemetry.KindAPClients, "phy0-ap0", map[int]float64{12: 9})

	trend := trendOf(t, readTrends(t, h), gateway.ID)
	if trend.Kind == nil || *trend.Kind != "iface_rx_bps" || trend.Key == nil || *trend.Key != "wan0" ||
		trend.Unit != "bytes/s" {
		t.Fatalf("gateway trend identity = %+v", trend)
	}
	// Bucket 12 is a gap inside the one WAN source.
	wantValues(t, trend.Values, map[int]float64{10: 1000, 11: 1500, 13: 2500})
	if trend.AsOf == nil || *trend.AsOf != trendAsOf(13) {
		t.Fatalf("as_of = %v, want %d", trend.AsOf, trendAsOf(13))
	}
}

func TestDeviceTrendsGatewayWithoutProofIsListedWithAReasonNotAGuess(t *testing.T) {
	h := trendHarness(t)
	seen := trendNow.Add(-10 * time.Second).Unix()
	gateway := h.seedDevice("unproven-gateway", true, &seen)
	gateway.Role, gateway.Functions = "gateway", []string{"gateway"}
	if err := h.db.UpsertDevice(context.Background(), gateway); err != nil {
		t.Fatal(err)
	}
	// Plausible-looking WAN series exist, but no default-route edge names one.
	writeTrendRows(t, h, gateway, telemetry.KindIfaceRx, "wan", map[int]float64{5: 1000})
	writeTrendRows(t, h, gateway, telemetry.KindIfaceRx, "eth1", map[int]float64{5: 2000})

	trend := trendOf(t, readTrends(t, h), gateway.ID)
	if trend.Kind != nil || trend.Key != nil || len(trend.Values) != 0 || trend.AsOf != nil ||
		trend.Reason != "no proven WAN interface" {
		t.Fatalf("unproven gateway trend = %+v", trend)
	}
}

func TestDeviceTrendsSwitchHasNoSeriesAndNonAdoptedDevicesAreExcluded(t *testing.T) {
	h := trendHarness(t)
	sw := seedAccessPoint(t, h, "Closet switch", trendNow, []string{"switch"})
	pending := h.seedDevice("pending-ap", false, nil)
	pending.Functions = []string{"ap"}
	if err := h.db.UpsertDevice(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	writeTrendRows(t, h, pending, telemetry.KindAPClients, "phy0-ap0", map[int]float64{1: 4})

	out := readTrends(t, h)
	trend := trendOf(t, out, sw.ID)
	if trend.Kind != nil || len(trend.Values) != 0 || trend.AsOf != nil ||
		trend.Reason != "no suitable series for this device type" {
		t.Fatalf("switch trend = %+v", trend)
	}
	for _, other := range out.Devices {
		if other.DeviceID == pending.ID {
			t.Fatalf("non-adopted device listed: %+v", other)
		}
	}
}

func TestDeviceTrendsNullsAndEmptyValuesSerialiseAsJSONNotZero(t *testing.T) {
	h := trendHarness(t)
	ap := seedAccessPoint(t, h, "Json access point", trendNow, []string{"ap"})
	sw := seedAccessPoint(t, h, "Json switch", trendNow, []string{"switch"})
	writeTrendRows(t, h, ap, telemetry.KindAPClients, "phy0-ap0", map[int]float64{287: 3})

	w := h.do(http.MethodGet, "/api/v1/devices/trends", nil)
	var raw struct {
		Devices []struct {
			DeviceID int64             `json:"device_id"`
			Kind     json.RawMessage   `json:"kind"`
			Values   []json.RawMessage `json:"values"`
			AsOf     json.RawMessage   `json:"as_of"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, d := range raw.Devices {
		switch d.DeviceID {
		case ap.ID:
			if len(d.Values) != trendBuckets || string(d.Values[0]) != "null" ||
				string(d.Values[287]) != "3" {
				t.Fatalf("AP values wire form: first=%s last=%s n=%d", d.Values[0], d.Values[287], len(d.Values))
			}
		case sw.ID:
			if string(d.Kind) != "null" || d.Values == nil || len(d.Values) != 0 || string(d.AsOf) != "null" {
				t.Fatalf("switch wire form: kind=%s values=%v as_of=%s", d.Kind, d.Values, d.AsOf)
			}
		}
	}
}

func TestDeviceTrendsWithNoDevicesIsAnEmptyListNotAnError(t *testing.T) {
	h := trendHarness(t)
	out := readTrends(t, h)
	if out.Devices == nil || len(out.Devices) != 0 {
		t.Fatalf("devices = %#v, want empty non-null list", out.Devices)
	}
}
