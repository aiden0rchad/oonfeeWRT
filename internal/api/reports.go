package api

import (
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// The router report (Insights > Reports): per adopted router, over one
// period, its availability, poll round trip, memory and interface traffic,
// each beside its own coverage, all read from stored rollups. Nothing here
// contacts a router.
//
// Unknown is not downtime. Availability is read only from the five-minute
// windows in which the controller polled the router (poll_window_answered,
// derived from poll_answered). A window with no row is one in which the
// controller made no poll, because it was stopped, restarting, paused for
// this router or quiesced for an apply. It lowers coverage and never
// availability. Windows before the router was adopted, and before
// poll_answered was first recorded on this controller (history_start, the
// day the kind shipped), are not expected at all; nor is time after the
// controller's clock.

const routerReportMaxRange = 400 * 24 * time.Hour

// routerReportLatest bounds `to` far enough out that seconds stay exact in
// milliseconds; anything later is a malformed request, not a future report.
const routerReportLatest = 4102444800 // 2100-01-01

// pollWindowSeconds is the window poll_window_answered is written for.
const pollWindowSeconds = 300

// reportFigure is one stored series summarised over the period. Average is
// weighted by the samples in each interval, as the WAN report's is; null when
// no interval was observed, never zero. Observed and expected count
// intervals of IntervalSeconds, the report's resolution.
type reportFigure struct {
	Average         *float64 `json:"average"`
	Peak            *float64 `json:"peak"`
	Observed        int      `json:"observed"`
	Expected        int      `json:"expected"`
	Samples         int      `json:"samples"`
	IntervalSeconds int64    `json:"interval_seconds"`
}

// reportAvailability is the router's availability over the five-minute
// windows in which the controller polled it: the mean, window by window, of
// the share of that window's polls the router answered. Each window counts
// once whatever its number of polls, at either resolution (the hourly table
// keeps a per-window mean, telemetry.KindPollWindowAnswered): a router that
// stops answering is polled less often (backoff), and weighting by polls
// would shrink its outage. Polls and Answered are the raw tally beside it.
type reportAvailability struct {
	Value           *float64 `json:"value"`
	Observed        int      `json:"observed"`
	Expected        int      `json:"expected"`
	IntervalSeconds int64    `json:"interval_seconds"`
	Polls           int      `json:"polls"`
	Answered        int      `json:"answered"`
	// Silent counts observed windows in which no poll was answered; null at
	// the hourly resolution, where an hour keeps only its windows' mean.
	Silent *int `json:"silent"`
}

type reportInterface struct {
	Key string       `json:"key"`
	RX  reportFigure `json:"rx_bps"`
	TX  reportFigure `json:"tx_bps"`
}

type routerReportRow struct {
	DeviceID     int64              `json:"device_id"`
	Name         string             `json:"name"`
	AdoptedAt    int64              `json:"adopted_at"`
	PausedAt     *int64             `json:"paused_at"`
	Availability reportAvailability `json:"availability"`
	RoundTrip    reportFigure       `json:"poll_round_trip_ms"`
	Memory       reportFigure       `json:"memory_pct"`
	// CPU is busy over total from /proc/stat; a poll that only took its
	// first reading (after a restart, a counter reset or a gap) adds
	// nothing, so such a bucket is unobserved rather than 0 %.
	CPU reportFigure `json:"cpu_pct"`
	// Interfaces are reported one by one and never summed: a bridge and its
	// members carry the same bytes.
	Interfaces []reportInterface `json:"interfaces"`
}

type routerReport struct {
	From          int64  `json:"from"`
	To            int64  `json:"to"`
	Resolution    string `json:"resolution"`
	BucketSeconds int64  `json:"bucket_seconds"`
	// HistoryStart is the start of the earliest poll outcome window still
	// stored (store.PollHistoryStart), null when none is stored yet.
	HistoryStart *int64            `json:"history_start"`
	Routers      []routerReportRow `json:"routers"`
}

// handleRouterReport serves GET /api/v1/reports/routers?from=&to= (Unix
// seconds). Only complete intervals inside [from, to) count, at the
// resolution GET /api/v1/stats would answer the same range with.
func (s *Server) handleRouterReport(w http.ResponseWriter, r *http.Request) {
	from, to, ok := reportRange(w, r, routerReportMaxRange)
	if !ok {
		return
	}
	ctx := r.Context()
	devices, err := s.Store.Devices(ctx)
	if handleStoreErr(w, err, "devices") {
		return
	}
	first, recorded, err := s.Store.PollHistoryStart(ctx)
	if handleStoreErr(w, err, "poll history") {
		return
	}

	// The resolution store.QuerySeries picks for the same range: hourly once
	// the range is longer than a week or begins past five-minute retention.
	hourly := to-from > 7*24*3600 || s.now().Sub(time.Unix(from, 0)) > 14*24*time.Hour
	out := routerReport{From: from, To: to, Resolution: "5m", BucketSeconds: 300, Routers: []routerReportRow{}}
	if hourly {
		out.Resolution, out.BucketSeconds = "1h", 3600
	}
	if recorded {
		out.HistoryStart = &first
	}
	step := out.BucketSeconds

	var adopted []*store.Device
	for _, dev := range devices {
		if dev.Adopted() {
			adopted = append(adopted, dev)
		}
	}
	sort.SliceStable(adopted, func(i, j int) bool {
		a, b := strings.ToLower(deviceLabel(adopted[i])), strings.ToLower(deviceLabel(adopted[j]))
		if a != b {
			return a < b
		}
		return adopted[i].ID < adopted[j].ID
	})

	kinds := []string{
		string(telemetry.KindPollAnswered), string(telemetry.KindPollWindowAnswered), string(telemetry.KindPollRoundTrip),
		string(telemetry.KindMemPct), string(telemetry.KindCPUPct), string(telemetry.KindIfaceRx), string(telemetry.KindIfaceTx),
	}
	byDevice := map[int64][]store.ObservabilityRollup{}
	for chunkStart := 0; chunkStart < len(adopted); chunkStart += 512 {
		chunk := adopted[chunkStart:min(chunkStart+512, len(adopted))]
		ids := make([]int64, len(chunk))
		for i, dev := range chunk {
			ids[i] = dev.ID
		}
		rows, _, bucketMS, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
			DeviceIDs: ids, Kinds: kinds, From: from * 1000, To: to * 1000, Hourly: hourly,
		})
		if handleStoreErr(w, err, "stored router telemetry") {
			return
		}
		if bucketMS != step*1000 {
			writeErr(w, http.StatusInternalServerError, "stored router telemetry came back at another resolution")
			return
		}
		for _, row := range rows {
			byDevice[row.DeviceID] = append(byDevice[row.DeviceID], row)
		}
	}

	// Time after the controller's clock is not expected: nothing could have
	// been recorded in it yet.
	start, end := ceilTo(from, step), min(to, s.now().Unix())/step*step
	for _, dev := range adopted {
		// The interval holding adoption is expected: it holds the first polls.
		since := max(start, *dev.AdoptedAt/step*step)
		// Availability counts five-minute windows at either resolution, so it
		// starts from the window of adoption or of the first poll record.
		pollSince, pollWindowSince := end, end
		if recorded {
			pollSince = max(since, first/step*step)
			pollWindowSince = max(start, *dev.AdoptedAt/pollWindowSeconds*pollWindowSeconds, first/pollWindowSeconds*pollWindowSeconds)
		}
		var answered, windows, roundTrip, memory, cpu []store.ObservabilityRollup
		rx, tx := map[string][]store.ObservabilityRollup{}, map[string][]store.ObservabilityRollup{}
		for _, row := range byDevice[dev.ID] {
			switch {
			case row.Kind == string(telemetry.KindPollAnswered) && row.Key == "":
				answered = append(answered, row)
			case row.Kind == string(telemetry.KindPollWindowAnswered) && row.Key == "":
				windows = append(windows, row)
			case row.Kind == string(telemetry.KindPollRoundTrip) && row.Key == "":
				roundTrip = append(roundTrip, row)
			case row.Kind == string(telemetry.KindMemPct) && row.Key == "":
				memory = append(memory, row)
			case row.Kind == string(telemetry.KindCPUPct) && row.Key == "":
				cpu = append(cpu, row)
			case row.Kind == string(telemetry.KindIfaceRx):
				rx[row.Key] = append(rx[row.Key], row)
			case row.Kind == string(telemetry.KindIfaceTx):
				tx[row.Key] = append(tx[row.Key], row)
			}
		}
		// Every interface with history retained from before the period's end
		// is listed, so one that was not observed in the period still shows,
		// with no value and its coverage, rather than vanishing; one first
		// stored after the period is not part of it.
		known := map[string]bool{}
		for key := range rx {
			known[key] = true
		}
		for key := range tx {
			known[key] = true
		}
		for _, kind := range []telemetry.Kind{telemetry.KindIfaceRx, telemetry.KindIfaceTx} {
			stored, err := s.Store.SeriesKeysStoredBefore(ctx, dev.ID, string(kind), end)
			if handleStoreErr(w, err, "stored router interfaces") {
				return
			}
			for _, key := range stored {
				known[key] = true
			}
		}
		keys := make([]string, 0, len(known))
		for key := range known {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		interfaces := make([]reportInterface, 0, len(keys))
		for _, key := range keys {
			interfaces = append(interfaces, reportInterface{Key: key,
				RX: summarizeReportFigure(rx[key], since, end, step, 0, math.MaxFloat64),
				TX: summarizeReportFigure(tx[key], since, end, step, 0, math.MaxFloat64),
			})
		}
		out.Routers = append(out.Routers, routerReportRow{
			DeviceID: dev.ID, Name: deviceLabel(dev), AdoptedAt: *dev.AdoptedAt, PausedAt: dev.PausedAt,
			Availability: summarizeAvailability(answered, windows, pollSince, pollWindowSince, end, step),
			RoundTrip:    summarizeReportFigure(roundTrip, pollSince, end, step, 0, math.MaxFloat64),
			Memory:       summarizeReportFigure(memory, since, end, step, 0, 100),
			CPU:          summarizeReportFigure(cpu, since, end, step, 0, 100),
			Interfaces:   interfaces,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func deviceLabel(dev *store.Device) string {
	if dev.Name != "" {
		return dev.Name
	}
	return dev.MAC
}

func ceilTo(v, step int64) int64 {
	if rem := v % step; rem != 0 {
		return v + step - rem
	}
	return v
}

// usableInterval admits a stored interval only when it is aligned, wholly in
// [start, end), counted, finite, ordered and within the kind's bounds. A row
// that fails is not observed, so it lowers coverage rather than bending the
// figure.
func usableInterval(row store.ObservabilityRollup, start, end, step int64, lo, hi float64) bool {
	ts := row.TS / 1000
	return row.TS%1000 == 0 && ts%step == 0 && ts >= start && ts+step <= end && row.Cnt > 0 &&
		!math.IsNaN(row.Avg) && !math.IsInf(row.Avg, 0) && !math.IsNaN(row.Min) && !math.IsInf(row.Min, 0) &&
		!math.IsNaN(row.Max) && !math.IsInf(row.Max, 0) &&
		row.Min <= row.Avg && row.Avg <= row.Max && row.Min >= lo && row.Max <= hi
}

func expectedIntervals(start, end, step int64) int {
	if end <= start {
		return 0
	}
	return int((end - start) / step)
}

func summarizeReportFigure(rows []store.ObservabilityRollup, start, end, step int64, lo, hi float64) reportFigure {
	f := reportFigure{Expected: expectedIntervals(start, end, step), IntervalSeconds: step}
	weighted := 0.0
	for _, row := range rows {
		if !usableInterval(row, start, end, step, lo, hi) {
			continue
		}
		f.Observed++
		f.Samples += row.Cnt
		weighted += row.Avg * float64(row.Cnt)
		if f.Peak == nil || row.Max > *f.Peak {
			peak := row.Max
			f.Peak = &peak
		}
	}
	if f.Samples > 0 {
		average := weighted / float64(f.Samples)
		f.Average = &average
	}
	return f
}

// summarizeAvailability reads the value and its coverage in five-minute
// windows expected from windowStart, and the raw poll tally from
// poll_answered; both from rows of the report's resolution starting at
// rowStart. At five minutes a poll_answered row is one window and its mean
// is that window's exact share, even when a restart inside the window merged
// two flushes into it. At an hour the per-window rows are read instead: an
// hourly row stands for the windows it averaged, at most the twelve an hour
// holds (a window merged across a restart counts twice in its hour's mean,
// and is capped here).
func summarizeAvailability(answered, windows []store.ObservabilityRollup, rowStart, windowStart, end, step int64) reportAvailability {
	a := reportAvailability{Expected: expectedIntervals(windowStart, end, pollWindowSeconds), IntervalSeconds: pollWindowSeconds}
	perRow := int(step / pollWindowSeconds)
	if step == pollWindowSeconds {
		windows = answered
	}
	silent, shares := 0, 0.0
	weight := 0
	for _, row := range windows {
		if !usableInterval(row, rowStart, end, step, 0, 1) {
			continue
		}
		n := min(row.Cnt, perRow)
		weight += n
		shares += row.Avg * float64(n)
		if row.Max == 0 {
			silent += n
		}
	}
	// An hour holding adoption or the first record may also hold windows
	// before them; coverage never exceeds what was expected.
	a.Observed = min(weight, a.Expected)
	if weight > 0 {
		value := shares / float64(weight)
		a.Value = &value
	}
	if step == pollWindowSeconds {
		a.Silent = &silent
	}
	tally := 0.0
	for _, row := range answered {
		if !usableInterval(row, rowStart, end, step, 0, 1) {
			continue
		}
		a.Polls += row.Cnt
		tally += row.Avg * float64(row.Cnt)
	}
	a.Answered = int(math.Round(tally))
	return a
}
