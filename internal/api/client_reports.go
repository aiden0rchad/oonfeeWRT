package api

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/observability"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// The client reports (Insights > Reports): availability per client and the
// roaming timeline, both read from the retained association history (schema
// 32, owner decision D21). Nothing here contacts a router.
//
// Presence comes only from hostapd connect, disconnect and roam lines in the
// routers' logs, and it is known only where those logs were read without a
// break (association_coverage):
//
//   - Present from a connect or roam on an access point, within the stretch
//     of that access point's log read without a break that carried the line
//     (both ends: a line read after a gap proves nothing about the gap).
//   - Absent from a disconnect, from where the stretch of its access point's
//     log that carried it begins at the earliest, until the first break in
//     any read router's log, a router counting from its first read until it
//     was removed: a connect anywhere else would have been seen up to then,
//     and after it only a fresh line says where the client is. A disconnect
//     counts only once every router's log has been read a roam window past
//     it (past the time it was read, if later than its router's stamp), so
//     a roam still arriving on another router's next page is never time
//     away.
//   - A roam is never time away. A disconnect followed within the roam
//     window by a roam away from the same access point is presence (break
//     before make); followed within it by a connect back to the same
//     attachment it is a disconnect and time away until then; followed
//     within it by any other join it is neither away nor a disconnect,
//     since the roam's other half may be on a page read later, and the time
//     to the join is a gap. Lines up to a roam window past the period are
//     read for this, so its end cannot cut one off. A line one router logged
//     before the client's newer lines from another, read on a later page, is
//     kept as logged and taken here in time order with the rest.
//   - What a line established ends with its evidence: past the end of the
//     stretch that held it the client could be anywhere, so the next line
//     is read afresh.
//   - Anything else is a gap: it lowers coverage and is never presence or
//     absence. Time retention may have emptied (up to the newest router time
//     it deleted a row from) is a gap too, and marks the report truncated. A
//     line logged before its router's clock stepped back on the same page is
//     counted but places nothing.
//
// An access point is known by its log (the reader of the span that carried
// the line), so removing a router or reusing its ID rewrites no past report.
//
// Roam and disconnect counts are every retained line in the period, apart
// from the rules above.
//
// A client with no retained association line at all reads unknown: wired, on
// a router whose log is not read, or not having joined or left since the
// history began.

const (
	clientReportMaxRange = 31 * 24 * time.Hour
	// clientReportMaxClients bounds one report. Clients with association
	// history come first; past the bound the report says it is truncated.
	clientReportMaxClients = 2000
	roamReportDefaultLimit = 200
	roamReportMaxLimit     = 1000
)

// clientUnknownReason is the one reason a client reads unknown.
const clientUnknownReason = "No Wi-Fi association line is retained for this client: it is wired, " +
	"on a router whose log the controller does not read, or has not joined or left since the history began"

// clientAvailability is the share of the observed time the client was
// associated. Observed is the time presence or absence was known; Expected is
// the period up to the controller's clock, so Observed of Expected is the
// report's coverage. Value is null when nothing was observed.
type clientAvailability struct {
	Value      *float64 `json:"value"`
	PresentMS  int64    `json:"present_ms"`
	AbsentMS   int64    `json:"absent_ms"`
	ObservedMS int64    `json:"observed_ms"`
	ExpectedMS int64    `json:"expected_ms"`
}

type clientReportRow struct {
	MAC  string `json:"mac"`
	Name string `json:"name"`
	// State is "measured" for a client with retained association history and
	// "unknown" for one without, which is never read as absent.
	State        string             `json:"state"`
	Reason       string             `json:"reason,omitempty"`
	Availability clientAvailability `json:"availability"`
	Roams        int                `json:"roams"`
	FastRoams    int                `json:"fast_roams"`
	Disconnects  int                `json:"disconnects"`
}

type clientReport struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
	// HistoryStartMS is the start of the earliest retained log coverage, null
	// when none is stored; time before it is not expected.
	HistoryStartMS *int64 `json:"history_start_ms"`
	// PrunedThroughMS is the newest router time retention has deleted an
	// association row from, null when it has deleted none. Truncated says it
	// reaches into the period: time up to it is a gap.
	PrunedThroughMS  *int64            `json:"pruned_through_ms"`
	Truncated        bool              `json:"truncated"`
	ClientsTruncated bool              `json:"clients_truncated"`
	Clients          []clientReportRow `json:"clients"`
}

// reportRange parses from and to (Unix seconds) as the router report does.
func reportRange(w http.ResponseWriter, r *http.Request, maxRange time.Duration) (int64, int64, bool) {
	from, fromErr := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	to, toErr := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64)
	if fromErr != nil || toErr != nil || from <= 0 || to <= from || to > routerReportLatest {
		writeErr(w, http.StatusBadRequest, "from and to are required, in Unix seconds, with from before to")
		return 0, 0, false
	}
	if to-from > int64(maxRange/time.Second) {
		writeErr(w, http.StatusBadRequest, "range exceeds the retention window")
		return 0, 0, false
	}
	return from, to, true
}

func optionalMS(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

// handleClientReport serves GET /api/v1/reports/clients?from=&to= (Unix
// seconds).
func (s *Server) handleClientReport(w http.ResponseWriter, r *http.Request) {
	from, to, ok := reportRange(w, r, clientReportMaxRange)
	if !ok {
		return
	}
	ctx := r.Context()
	// A roam window past the period: the roam that follows a disconnect just
	// before the end decides whether it was time away.
	period, err := s.Store.AssociationsForPeriod(ctx, from*1000, to*1000+observability.DefaultRoamWindowMS)
	if handleStoreErr(w, err, "association history") {
		return
	}
	inventory, err := s.Store.Clients(ctx, from, clientReportMaxClients+1)
	if handleStoreErr(w, err, "clients") {
		return
	}
	byClient := map[string][]store.AssociationEvent{}
	for _, event := range period.Events {
		// Lines past the period only classify a departure of a client the
		// period already has.
		if event.AtMS >= to*1000 && len(byClient[event.ClientMAC]) == 0 {
			continue
		}
		byClient[event.ClientMAC] = append(byClient[event.ClientMAC], event)
	}
	names := map[string]string{}
	for _, client := range inventory {
		names[strings.ToLower(client.MAC)] = client.Name
	}
	var unnamed []string
	for mac := range byClient {
		if _, ok := names[mac]; !ok {
			unnamed = append(unnamed, mac)
		}
	}
	// Every name is read before the bound is applied, since the bound orders
	// by name; the lookup takes at most clientNameBatch at a time.
	for len(unnamed) > 0 {
		batch := unnamed[:min(len(unnamed), clientNameBatch)]
		unnamed = unnamed[len(batch):]
		known, err := s.Store.ClientsByMACs(ctx, batch)
		if handleStoreErr(w, err, "clients") {
			return
		}
		for _, client := range known {
			names[strings.ToLower(client.MAC)] = client.Name
		}
	}

	out := clientReport{From: from, To: to, HistoryStartMS: optionalMS(period.HistoryStartMS),
		PrunedThroughMS: optionalMS(period.PrunedThroughMS), Clients: []clientReportRow{}}
	nowMS := s.now().UnixMilli()
	w0 := walk{spans: period.Spans, from: from * 1000, to: to * 1000, hi: min(to*1000, nowMS),
		prunedThrough: period.PrunedThroughMS}
	out.Truncated = period.PrunedThroughMS >= from*1000
	// The fleet's coverage from the oldest transition read, so an absence
	// that began before the period can run into it, and through the roam
	// window past the period or past the time a departure in it was read,
	// whichever is later, so a departure just before the end, or read long
	// after its router stamped it, can still be settled.
	fleetFrom, fleetTo := w0.from, to*1000+observability.DefaultRoamWindowMS
	if len(period.Events) > 0 {
		fleetFrom = min(fleetFrom, period.Events[0].AtMS)
	}
	for _, event := range period.Events {
		if event.Action == "disconnect" && event.AtMS < to*1000 {
			fleetTo = max(fleetTo, max(event.AtMS, event.IngestedAt)+observability.DefaultRoamWindowMS)
		}
	}
	w0.fleet = fleetCoverage(period, fleetFrom, min(fleetTo, nowMS))

	macs := make([]string, 0, len(names))
	for mac := range names {
		macs = append(macs, mac)
	}
	for mac := range byClient {
		if _, ok := names[mac]; !ok {
			macs = append(macs, mac)
		}
	}
	// Clients with association history first, then by label, so the bound
	// cuts the ones the report can say least about.
	label := func(mac string) string {
		if names[mac] != "" {
			return strings.ToLower(names[mac])
		}
		return mac
	}
	sort.Slice(macs, func(i, j int) bool {
		a, b := len(byClient[macs[i]]) > 0, len(byClient[macs[j]]) > 0
		if a != b {
			return a
		}
		if la, lb := label(macs[i]), label(macs[j]); la != lb {
			return la < lb
		}
		return macs[i] < macs[j]
	})
	if len(macs) > clientReportMaxClients {
		macs, out.ClientsTruncated = macs[:clientReportMaxClients], true
	}
	for _, mac := range macs {
		row := clientReportRow{MAC: mac, Name: names[mac], State: "unknown", Reason: clientUnknownReason}
		row.Availability.ExpectedMS = max(0, w0.hi-w0.from)
		if events := byClient[mac]; len(events) > 0 {
			row.State, row.Reason = "measured", ""
			p := w0.presence(events)
			row.Roams, row.FastRoams, row.Disconnects = p.roams, p.fastRoams, p.disconnects
			row.Availability.PresentMS, row.Availability.AbsentMS = p.presentMS, p.absentMS
			row.Availability.ObservedMS = p.presentMS + p.absentMS
			if row.Availability.ObservedMS > 0 {
				v := float64(p.presentMS) / float64(row.Availability.ObservedMS)
				row.Availability.Value = &v
			}
		}
		out.Clients = append(out.Clients, row)
	}
	writeJSON(w, http.StatusOK, out)
}

// clientNameBatch is the most MACs one name lookup takes (ClientsByMACs
// refuses more than 10,000).
const clientNameBatch = 5000

// msSpan is [a, b) in Unix milliseconds.
type msSpan struct{ a, b int64 }

func mergeSpans(in []msSpan) []msSpan {
	sort.Slice(in, func(i, j int) bool { return in[i].a < in[j].a })
	var out []msSpan
	for _, s := range in {
		if s.a >= s.b {
			continue
		}
		if n := len(out); n > 0 && s.a <= out[n-1].b {
			out[n-1].b = max(out[n-1].b, s.b)
			continue
		}
		out = append(out, s)
	}
	return out
}

// intersectSpans intersects two sorted, disjoint span lists.
func intersectSpans(x, y []msSpan) []msSpan {
	var out []msSpan
	for i, j := 0, 0; i < len(x) && j < len(y); {
		a, b := max(x[i].a, y[j].a), min(x[i].b, y[j].b)
		if a < b {
			out = append(out, msSpan{a, b})
		}
		if x[i].b < y[j].b {
			i++
		} else {
			j++
		}
	}
	return out
}

// fleetCoverage is the part of [lo, hi) in which at least one router's log
// was read and every router whose log the controller reads, from its first
// read until its device was removed, was being read without a break: the
// only time a disconnect can be absence. A removed router keeps the part it
// played, so removing it rewrites no past period.
func fleetCoverage(p store.AssociationPeriod, lo, hi int64) []msSpan {
	if lo >= hi {
		return nil
	}
	until := func(r store.AssociationReader) int64 {
		if r.RemovedMS > 0 {
			return min(hi, r.RemovedMS)
		}
		return hi
	}
	members := make([]msSpan, 0, len(p.Readers))
	for _, r := range p.Readers {
		members = append(members, msSpan{max(lo, r.SinceMS), until(r)})
	}
	out := mergeSpans(members)
	byReader := map[int64][]msSpan{}
	for _, span := range p.Coverage {
		byReader[span.ReaderID] = append(byReader[span.ReaderID], msSpan{max(lo, span.StartMS), min(hi, span.EndMS)})
	}
	for _, r := range p.Readers {
		readable := append(byReader[r.ID], msSpan{lo, min(hi, r.SinceMS)}, msSpan{until(r), hi})
		out = intersectSpans(out, mergeSpans(readable))
	}
	return out
}

// walk is what every client's presence walk shares: the period [from, to)
// that counts lines, the end of what can be observed (hi: to, or the
// controller's clock if sooner), the spans the events name, the fleet's
// coverage through the roam window past the period, and the retention mark.
type walk struct {
	spans         map[int64]store.CoverageSpan
	fleet         []msSpan
	from, to, hi  int64
	prunedThrough int64
}

type presence struct {
	presentMS, absentMS           int64
	roams, fastRoams, disconnects int
}

// fleetSpanAt is the stretch of fleet coverage holding t, or false.
func (w walk) fleetSpanAt(t int64) (msSpan, bool) {
	i := sort.Search(len(w.fleet), func(i int) bool { return w.fleet[i].b > t })
	if i < len(w.fleet) && w.fleet[i].a <= t {
		return w.fleet[i], true
	}
	return msSpan{}, false
}

// presence follows one client's transitions (router time, then id) and
// returns the time it was observed present and absent in [from, hi) and its
// counts in [from, to). Transitions at or before the retention mark are
// counted but set no state, and the time up to the mark is a gap: retention
// may have deleted some of them. So are transitions no span carries: they
// were logged before their router's clock stepped back on their page, so
// nothing orders them against the lines after the step.
//
// An access point is known by its log's reader (the span's), not its device
// ID, so removing a router or giving its ID to another changes no past
// report.
func (w walk) presence(events []store.AssociationEvent) presence {
	var out presence
	observeFrom := max(w.from, w.prunedThrough+1)
	const (
		unknown = iota
		present
		absent
	)
	const window = observability.DefaultRoamWindowMS
	spanOf := func(e store.AssociationEvent) (store.CoverageSpan, bool) {
		span, ok := w.spans[e.CoverageID]
		return span, ok && e.CoverageID != 0
	}
	sameIface := func(a, b string) bool { return a == "" || b == "" || a == b }
	state, reader, iface := unknown, int64(0), ""
	// The interval the current state holds over, at most: the span that
	// carried the line for presence, the fleet's unbroken stretch for absence.
	var holdFrom, holdUntil int64
	// The last departure placed, so hostapd's second line for it (a late
	// line kept from a page read after another router's) is not a second one.
	var leftReader int64
	leftIface, left := "", false
	at := w.from
	accrue := func(a, b int64) {
		a, b = max(a, observeFrom, holdFrom), min(b, w.hi, holdUntil)
		if a >= b {
			return
		}
		switch state {
		case present:
			out.presentMS += b - a
		case absent:
			out.absentMS += b - a
		}
	}
	// rejoin reads the first join within the roam window after the
	// disconnect at i from the log r: whether there is one, whether it is a
	// roam away from that log (break before make), and whether it is a
	// connect back to the same attachment (the client left and came back).
	rejoin := func(i int, r int64) (joined, roamAway, same bool) {
		e := events[i]
		for _, next := range events[i+1:] {
			if next.AtMS-e.AtMS > window {
				break
			}
			if next.Action != "connect" && next.Action != "roam" {
				continue
			}
			if next.Action == "roam" && r != 0 && next.FromReaderID == r {
				return true, true, false
			}
			span, ok := spanOf(next)
			return true, false, next.Action == "connect" && ok && r != 0 && span.ReaderID == r && sameIface(next.Iface, e.Iface)
		}
		return false, false, false
	}
	for i, e := range events {
		inPeriod := e.AtMS >= w.from && e.AtMS < w.to
		if inPeriod && e.Action == "roam" {
			out.roams++
			if e.FastTransition {
				out.fastRoams++
			}
		}
		span, covered := spanOf(e)
		if e.AtMS <= w.prunedThrough || !covered {
			if inPeriod && e.Action == "disconnect" {
				if joined, _, same := rejoin(i, span.ReaderID); !joined || same {
					out.disconnects++
				}
			}
			continue
		}
		if e.AtMS >= w.to {
			// Read only to classify a disconnect before the end.
			break
		}
		accrue(at, e.AtMS)
		at = e.AtMS
		// What held the last state ends with its evidence: past it the
		// client could be anywhere, so this line is read afresh.
		if e.AtMS > holdUntil {
			state = unknown
		}
		r := span.ReaderID
		switch e.Action {
		case "connect", "roam":
			left = false
			// Present within the stretch of this access point's log that
			// carried the line.
			state, reader, iface = present, r, e.Iface
			holdFrom, holdUntil = max(e.AtMS, span.StartMS), span.EndMS
		case "disconnect":
			// A late disconnect from an access point the client had already
			// left (pages arrive one router at a time), or the second line
			// of a departure already placed.
			if state == present && (r != reader || !sameIface(iface, e.Iface)) {
				continue
			}
			if left && r == leftReader && sameIface(leftIface, e.Iface) {
				continue
			}
			left, leftReader, leftIface = true, r, e.Iface
			joined, roamAway, same := rejoin(i, r)
			if roamAway {
				continue
			}
			if joined && !same {
				// The join's other half may be on a page read later: the
				// time to it is a gap, and the departure is not counted.
				state, holdFrom, holdUntil = unknown, e.AtMS, e.AtMS
				continue
			}
			if inPeriod {
				out.disconnects++
			}
			// Away from the departure, no earlier than the stretch of its
			// access point's log that carried it, until the first break in
			// any router's log; and only once every router was read a roam
			// window past the departure, on the controller's clock when the
			// router's own is behind it. A departure stamped past the end of
			// the stretch that carried it is placed by nothing.
			state, holdFrom, holdUntil = absent, e.AtMS, e.AtMS
			anchor := max(e.AtMS, span.StartMS)
			if anchor > span.EndMS {
				break
			}
			holdFrom, holdUntil = anchor, anchor
			if fleet, ok := w.fleetSpanAt(anchor); ok && fleet.b >= max(e.AtMS, e.IngestedAt)+window {
				holdUntil = fleet.b
			}
		}
	}
	accrue(at, w.hi)
	return out
}

type roamView struct {
	AtMS           int64  `json:"at_ms"`
	ClientMAC      string `json:"client_mac"`
	ClientName     string `json:"client_name"`
	FromDeviceID   int64  `json:"from_device_id"`
	FromName       string `json:"from_name"`
	FromIface      string `json:"from_iface"`
	ToDeviceID     int64  `json:"to_device_id"`
	ToName         string `json:"to_name"`
	ToIface        string `json:"to_iface"`
	FastTransition bool   `json:"fast_transition"`
}

type roamPairView struct {
	FromDeviceID int64  `json:"from_device_id"`
	FromName     string `json:"from_name"`
	ToDeviceID   int64  `json:"to_device_id"`
	ToName       string `json:"to_name"`
	Roams        int    `json:"roams"`
	Fast         int    `json:"fast"`
}

type roamReport struct {
	From            int64          `json:"from"`
	To              int64          `json:"to"`
	HistoryStartMS  *int64         `json:"history_start_ms"`
	PrunedThroughMS *int64         `json:"pruned_through_ms"`
	Truncated       bool           `json:"truncated"`
	Total           int            `json:"total"`
	Limit           int            `json:"limit"`
	Roams           []roamView     `json:"roams"`
	Pairs           []roamPairView `json:"pairs"`
}

// removedDeviceName names a device ID of 0: a router removed since the roam.
const removedDeviceName = "Removed router"

// handleRoamReport serves GET /api/v1/reports/roams?from=&to= (Unix seconds),
// with optional client (a MAC), device (an access point either side of the
// roam) and limit. Total counts every matching roam; Roams holds the newest
// limit of them and Pairs every access-point pair among all of them.
func (s *Server) handleRoamReport(w http.ResponseWriter, r *http.Request) {
	from, to, ok := reportRange(w, r, clientReportMaxRange)
	if !ok {
		return
	}
	q := r.URL.Query()
	filter := store.RoamFilter{}
	if mac := q.Get("client"); mac != "" {
		normalized, err := canonicalObservabilityMAC(mac)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "client must be a 48-bit MAC address")
			return
		}
		filter.ClientMAC = normalized
	}
	if device := q.Get("device"); device != "" {
		id, err := strconv.ParseInt(device, 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, http.StatusBadRequest, "device must be a positive device ID")
			return
		}
		filter.DeviceID = id
	}
	limit := roamReportDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > roamReportMaxLimit {
			writeErr(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(roamReportMaxLimit))
			return
		}
		limit = n
	}
	ctx := r.Context()
	listing, err := s.Store.RoamsBetween(ctx, from*1000, to*1000, filter, limit)
	if handleStoreErr(w, err, "roaming history") {
		return
	}
	devices, err := s.Store.Devices(ctx)
	if handleStoreErr(w, err, "devices") {
		return
	}
	deviceNames := map[int64]string{0: removedDeviceName}
	for _, dev := range devices {
		deviceNames[dev.ID] = deviceLabel(dev)
	}
	name := func(id int64) string {
		if n, ok := deviceNames[id]; ok {
			return n
		}
		return removedDeviceName
	}
	var macs []string
	for _, roam := range listing.Roams {
		if !slices.Contains(macs, roam.ClientMAC) {
			macs = append(macs, roam.ClientMAC)
		}
	}
	clientNames := map[string]string{}
	if len(macs) > 0 {
		known, err := s.Store.ClientsByMACs(ctx, macs)
		if handleStoreErr(w, err, "clients") {
			return
		}
		for _, client := range known {
			clientNames[strings.ToLower(client.MAC)] = client.Name
		}
	}
	out := roamReport{From: from, To: to, HistoryStartMS: optionalMS(listing.HistoryStartMS),
		PrunedThroughMS: optionalMS(listing.PrunedThroughMS), Truncated: listing.PrunedThroughMS >= from*1000,
		Total: listing.Total, Limit: limit, Roams: []roamView{}, Pairs: []roamPairView{}}
	for _, roam := range listing.Roams {
		out.Roams = append(out.Roams, roamView{AtMS: roam.AtMS, ClientMAC: roam.ClientMAC, ClientName: clientNames[roam.ClientMAC],
			FromDeviceID: roam.FromDeviceID, FromName: name(roam.FromDeviceID), FromIface: roam.FromIface,
			ToDeviceID: roam.DeviceID, ToName: name(roam.DeviceID), ToIface: roam.Iface, FastTransition: roam.FastTransition})
	}
	for _, pair := range listing.Pairs {
		out.Pairs = append(out.Pairs, roamPairView{FromDeviceID: pair.FromDeviceID, FromName: name(pair.FromDeviceID),
			ToDeviceID: pair.ToDeviceID, ToName: name(pair.ToDeviceID), Roams: pair.Roams, Fast: pair.Fast})
	}
	writeJSON(w, http.StatusOK, out)
}
