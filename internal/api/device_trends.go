package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

const (
	deviceTrendsWindow  = 24 * time.Hour
	deviceTrendsBuckets = int(deviceTrendsWindow / telemetry.DefaultWindow)

	trendReasonNoWAN    = "no proven WAN interface"
	trendReasonNoSeries = "no suitable series for this device type"

	trendGatewayMeaning = "Bytes per second received by the gateway on its proven WAN interface from the upstream network."
	trendAPMeaning      = "Stations associated with the access point, counted only when every one of its wireless interfaces answered."
)

// deviceTrend is one adopted device's 24 h series for the Devices table. A
// device with no suitable series is still listed, with a null Kind, no values
// and the Reason, so a screen can say why its cell is empty instead of drawing
// nothing for both "none exists" and "not loaded".
type deviceTrend struct {
	DeviceID int64 `json:"device_id"`
	// Kind is the telemetry kind drawn; Key is the interface it is keyed by, or
	// null for a device-wide series (the access point's station total).
	Kind    *string `json:"kind"`
	Key     *string `json:"key"`
	Unit    string  `json:"unit,omitempty"`
	Meaning string  `json:"meaning,omitempty"`
	Reason  string  `json:"reason,omitempty"`
	// Values[i] is the 5-minute bucket starting at from+i*bucket_ms. Null is a
	// bucket with nothing stored: never interpolated and never zero.
	Values []*float64 `json:"values"`
	// AsOf is the end of the newest bucket holding a value, null when none.
	AsOf *int64 `json:"as_of"`
	// Radios is an access point's stations per radio over the same buckets,
	// one series per stable UCI radio key and never summed or relabelled by
	// band: a radio retuned from 5 to 6 GHz keeps one line whose earlier
	// samples were 5 GHz. Absent for devices without a radio series.
	Radios []radioTrend `json:"radios,omitempty"`
}

// radioTrend is one radio's mean associated-station count per bucket.
type radioTrend struct {
	RadioKey string     `json:"radio_key"`
	Values   []*float64 `json:"values"`
	AsOf     *int64     `json:"as_of"`
}

type deviceTrends struct {
	From       int64         `json:"from"`
	To         int64         `json:"to"`
	BucketMS   int64         `json:"bucket_ms"`
	Resolution string        `json:"resolution"`
	Devices    []deviceTrend `json:"devices"`
}

// handleDeviceTrends serves GET /api/v1/devices/trends: for every adopted
// device the one series the device face draws, over the last 24 hours, from
// stored 5-minute rollups. One store query serves every device.
func (s *Server) handleDeviceTrends(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devices, err := s.Store.Devices(ctx)
	if handleStoreErr(w, err, "devices") {
		return
	}
	now := s.now()
	to := now.Truncate(telemetry.DefaultWindow)
	from := to.Add(-deviceTrendsWindow).UnixMilli()
	out := deviceTrends{
		From: from, To: to.UnixMilli(), BucketMS: dashboardWANBucketMS, Resolution: "5m",
		Devices: []deviceTrend{},
	}

	// wanKey is the proven WAN interface of each gateway that has one. Proof is
	// exactly the device detail's wan_interface: the default-route topology
	// edge, never a guess from the series that happen to exist.
	wanKey := map[int64]string{}
	// radioIDs is every device with the AP function. Its per-radio history is
	// attached whatever its primary trend is: a gateway that also serves Wi-Fi
	// draws its WAN on the face and still has radios.
	radioIDs := map[int64]bool{}
	var queryIDs []int64
	kinds := map[string]bool{}
	for _, dev := range devices {
		if !dev.Adopted() {
			continue
		}
		functions := model.DeviceFunctionsOf(dev.Functions, dev.Role)
		trend := deviceTrend{DeviceID: dev.ID, Values: []*float64{}}
		queried := false
		switch {
		case functions.Routes():
			if _, gateway := s.dashboardGatewayTopology(ctx, []*store.Device{dev}, now); gateway != nil {
				kind, key := string(telemetry.KindIfaceRx), gateway.RouteInterface
				trend.Kind, trend.Key = &kind, &key
				trend.Unit, trend.Meaning = "bytes/s", trendGatewayMeaning
				wanKey[dev.ID] = key
				queried = true
				kinds[kind] = true
			} else {
				trend.Reason = trendReasonNoWAN
			}
		case functions.Wireless():
			kind := string(telemetry.KindDeviceClients)
			trend.Kind = &kind
			trend.Unit, trend.Meaning = "stations", trendAPMeaning
			queried = true
			kinds[kind] = true
		default:
			trend.Reason = trendReasonNoSeries
		}
		if functions.Wireless() {
			radioIDs[dev.ID] = true
			queried = true
			kinds[string(telemetry.KindRadioClients)] = true
		}
		if queried {
			queryIDs = append(queryIDs, dev.ID)
		}
		out.Devices = append(out.Devices, trend)
	}
	if len(queryIDs) == 0 {
		writeJSON(w, http.StatusOK, out)
		return
	}

	kindList := make([]string, 0, len(kinds))
	for kind := range kinds {
		kindList = append(kindList, kind)
	}
	slices.Sort(kindList)
	rows, _, _, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
		DeviceIDs: queryIDs, Kinds: kindList, From: from, To: out.To,
	})
	if err != nil {
		s.Log.Error("could not read device trend rollups", "err", err)
		writeErr(w, http.StatusInternalServerError, "could not read device trends")
		return
	}

	// device -> source -> value per bucket: the WAN interface, or the device
	// total (key empty), each one source.
	sources := map[int64]map[string][]*float64{}
	// device -> radio key -> value per bucket, kept apart from the total.
	radioSources := map[int64]map[string][]*float64{}
	for _, row := range rows {
		bucket, ok := bucketIndex(row.TS, from, deviceTrendsBuckets)
		if !ok {
			continue
		}
		switch row.Kind {
		case string(telemetry.KindIfaceRx):
			if key, ok := wanKey[row.DeviceID]; !ok || row.Key != key {
				continue
			}
		case string(telemetry.KindDeviceClients):
			// A gateway's face draws its WAN, not its station total.
			if _, gateway := wanKey[row.DeviceID]; gateway {
				continue
			}
		case string(telemetry.KindRadioClients):
			if !radioIDs[row.DeviceID] {
				continue
			}
		default:
			continue
		}
		into := sources
		if row.Kind == string(telemetry.KindRadioClients) {
			into = radioSources
		}
		bySource := into[row.DeviceID]
		if bySource == nil {
			bySource = map[string][]*float64{}
			into[row.DeviceID] = bySource
		}
		series := bySource[row.Key]
		if series == nil {
			series = make([]*float64, deviceTrendsBuckets)
			bySource[row.Key] = series
		}
		value := row.Avg
		series[bucket] = &value
	}
	asOf := func(values []*float64) *int64 {
		var out *int64
		for bucket, v := range values {
			if v != nil {
				at := from + int64(bucket+1)*dashboardWANBucketMS
				out = &at
			}
		}
		return out
	}
	for i := range out.Devices {
		trend := &out.Devices[i]
		if trend.Kind != nil {
			trend.Values = combineSeries(sources[trend.DeviceID], deviceTrendsBuckets,
				func(a, b float64) float64 { return a + b })
			trend.AsOf = asOf(trend.Values)
		}
		keys := make([]string, 0, len(radioSources[trend.DeviceID]))
		for key := range radioSources[trend.DeviceID] {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			values := radioSources[trend.DeviceID][key]
			trend.Radios = append(trend.Radios, radioTrend{RadioKey: key, Values: values, AsOf: asOf(values)})
		}
	}
	writeJSON(w, http.StatusOK, out)
}
