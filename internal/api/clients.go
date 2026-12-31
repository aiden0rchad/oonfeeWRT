package api

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/clienttype"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// clientView is one row of the Client Devices grid.
//
// The RF fields are pointers and are absent rather than zero when no managed AP
// reported this client. Association, AP and RSSI come from baseline hostapd
// reads; TX retries alone come from the focused iwinfo tier. A grid that showed
// −0 dBm for every unmeasured client would be worse than one that says it
// does not know.
type clientView struct {
	store.Client

	// Connection is "wireless" when a managed AP has reported this MAC
	// associated, and "unknown" otherwise — NOT "wired". Baseline hostapd reads
	// provide that evidence; absence of it is still not evidence of a cable.
	Connection string `json:"connection"`

	// Online is derived only from fresh authoritative reachability evidence.
	// The inventory timestamp behind a repeated host hint or DHCP lease is not
	// presence and never reaches this field.
	Online bool `json:"online"`

	// AssociationAmbiguous means current managed-AP evidence contains more
	// than one device or BSS for this MAC. Connection remains wireless, but AP
	// and RF attribution must not be selected from iteration order.
	AssociationAmbiguous bool `json:"association_ambiguous,omitempty"`

	// Band is "2g", "5g" or "6g", from the current poll only: the one BSS
	// reporting this client, joined through its interface to the radio
	// inventory. Absent when the association is ambiguous, when only a
	// rollup (not the current poll) says the client is wireless, or when the
	// join could not establish a band (collector.LiveStation.Band).
	Band string `json:"band,omitempty"`
	// BandUnknown says why an online client has no Band: "no_live_association"
	// (no managed AP reports it on the current poll; Wi-Fi history, if any,
	// comes from rollups), "incomplete_read" (only an AP whose last poll did
	// not read every BSS reports it), "ambiguous" (more than one BSS or device
	// reports it), "unjoined" (its one BSS could not be tied to a radio with
	// an established band), or "expired" (the radio inventory behind the band
	// is past its refresh, the last poll of that device failed, or its radios
	// were reconfigured since). Absent when Band is present or the client is
	// offline.
	BandUnknown string `json:"band_unknown,omitempty"`

	// InferredType is a guess at what kind of device this is, from a hostname
	// rule or the OUI vendor, with that evidence; never identity. Kind
	// "unknown" carries the reason no guess was made (internal/clienttype).
	InferredType clienttype.Guess `json:"inferred_type"`
}

// clientActiveWindow is how far back a client counts as current. Longer than
// the device threshold: ARP entries age out slowly, and a phone that is asleep
// is still on the network in every sense a user cares about.
const (
	clientSeenWindow   = 24 * time.Hour
	clientActiveWindow = 15 * time.Minute
)

// wirelessKinds are the series whose presence means a MAC was associated to a
// radio. One list, used both by the SQL that facets and pages the grid and by
// recentStations, which enriches the rows it returns — two definitions of
// "wireless" would put a row in the list that its own rail does not count.
var wirelessKinds = []string{
	string(telemetry.KindStaRSSI), string(telemetry.KindStaRetryDelta),
}

// liveWirelessEvidence is the current association evidence shared by the client
// grid and the dashboard. unknownOn preserves the devices whose latest poll did
// not establish their station set: dropping them would turn an incomplete count
// into a confident zero or quietly short total.
//
// partialOnly is every MAC sighted only by devices whose last poll was
// incomplete: not live, but not unreported either, so its band reason says so.
func (s *Server) liveWirelessEvidence(devices []*store.Device) (
	live map[string]liveStation, macs, unknownOn []string, partialOnly map[string]bool,
) {
	live = map[string]liveStation{}
	unknownNames := map[string]bool{}
	// partial is every device whose incomplete poll still sighted a MAC. It
	// adds nobody to the live set, but a client sighted there as well as on a
	// complete device cannot be given that device's single association.
	partial := map[string][]int64{}
	for _, d := range devices {
		if !d.Adopted() {
			continue
		}
		if !model.DeviceFunctionsOf(d.Functions, d.Role).Wireless() {
			continue
		}
		if s.Fleet == nil {
			unknownNames[deviceDisplayName(d)] = true
			continue
		}
		stations, ok := s.Fleet.LiveStations(d.ID)
		if !ok {
			unknownNames[deviceDisplayName(d)] = true
			for mac := range stations {
				partial[strings.ToLower(mac)] = append(partial[strings.ToLower(mac)], d.ID)
			}
			continue
		}
		for mac, sightings := range stations {
			if len(sightings) == 0 {
				continue
			}
			mac = strings.ToLower(mac)
			deviceID := d.ID
			candidate := liveStation{deviceID: &deviceID}
			if len(sightings) == 1 {
				candidate.signal = sightings[0].Signal
				candidate.band, candidate.bandUntil = sightings[0].Band, sightings[0].BandUntil
			} else {
				candidate.ambiguous = true
			}
			if previous, exists := live[mac]; exists {
				candidate.ambiguous = true
				candidate.signal = nil
				candidate.band, candidate.bandUntil = "", time.Time{}
				if previous.deviceID == nil || *previous.deviceID != d.ID {
					candidate.deviceID = nil
				}
			}
			live[mac] = candidate
		}
	}
	partialOnly = map[string]bool{}
	for mac, ids := range partial {
		st, exists := live[mac]
		if !exists {
			partialOnly[mac] = true
			continue
		}
		st.ambiguous, st.signal, st.band, st.bandUntil = true, nil, "", time.Time{}
		for _, id := range ids {
			if st.deviceID != nil && *st.deviceID != id {
				st.deviceID = nil
			}
		}
		live[mac] = st
	}
	macs = make([]string, 0, len(live))
	for mac := range live {
		macs = append(macs, mac)
	}
	unknownOn = make([]string, 0, len(unknownNames))
	for name := range unknownNames {
		unknownOn = append(unknownOn, name)
	}
	sort.Strings(unknownOn)
	return live, macs, unknownOn, partialOnly
}

// bandUnknownReason classifies a missing band from the same live evidence that
// decided it (handleClients' liveBands gate).
func bandUnknownReason(live map[string]liveStation, partialOnly map[string]bool, mac string) string {
	st, ok := live[mac]
	switch {
	case !ok && partialOnly[mac]:
		return "incomplete_read"
	case !ok:
		return "no_live_association"
	case st.ambiguous:
		return "ambiguous"
	case st.band == "":
		return "unjoined"
	default:
		return "expired"
	}
}

func deviceDisplayName(d *store.Device) string {
	if name := strings.TrimSpace(d.Name); name != "" {
		return name
	}
	return d.MAC
}

// liveClientPresence reads the daemon's timestamped proofs, including current
// wireless associations. It returns all retained evidence for Last seen, plus
// the subset still inside the online window for SQL paging and facets.
func (s *Server) liveClientPresence(devices []*store.Device,
	now time.Time) (map[string]int64, []string) {
	evidence := map[string]int64{}
	activeEvidence := map[string]int64{}
	record := func(target map[string]int64, mac string, at int64) {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac != "" && at > target[mac] {
			target[mac] = at
		}
	}
	if s.Fleet != nil {
		for _, d := range devices {
			if !d.Adopted() {
				continue
			}
			if present, ok := s.Fleet.LivePresence(d.ID); ok {
				for mac, at := range present.LastSeen {
					record(evidence, mac, at)
				}
				for mac, at := range present.Active {
					record(activeEvidence, mac, at)
					record(evidence, mac, at)
				}
			}
		}
	}
	cutoff := now.Add(-clientActiveWindow).Unix()
	active := make([]string, 0, len(activeEvidence))
	for mac, at := range activeEvidence {
		if at >= cutoff {
			active = append(active, mac)
		}
	}
	sort.Strings(active)
	return evidence, active
}

// infrastructureMACs prevents managed routers and their BSS identities from
// being counted as clients. Inventory rows remain untouched for history.
func (s *Server) infrastructureMACs(devices []*store.Device) []string {
	seen := map[string]bool{}
	add := func(mac string) {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac != "" {
			seen[mac] = true
		}
	}
	for _, d := range devices {
		if !d.Adopted() {
			continue
		}
		add(d.MAC)
		if s.Fleet == nil {
			continue
		}
		if aps, ok := s.Fleet.Broadcasting(d.ID); ok {
			for _, ap := range aps {
				add(ap.BSSID)
			}
		}
	}
	out := make([]string, 0, len(seen))
	for mac := range seen {
		out = append(out, mac)
	}
	sort.Strings(out)
	return out
}

func (s *Server) handleClients(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now()

	var since int64
	if r.URL.Query().Get("all") != "1" {
		since = now.Add(-clientSeenWindow).Unix()
	}
	onlineCutoff := now.Add(-clientActiveWindow).Unix()
	limit := queryInt(r, "limit", 500, 1, 5000)
	offset := queryInt(r, "offset", 0, 0, 1<<30)
	// Band is a closed set. Anything else used to reach SQL as an equality
	// that matched nothing: a typo looked like "no clients on that band".
	switch r.URL.Query().Get("band") {
	case "", "2g", "5g", "6g", "unknown":
	default:
		writeErr(w, http.StatusBadRequest, "band must be 2g, 5g, 6g or unknown")
		return
	}
	if t := r.URL.Query().Get("type"); t != "" && !slices.Contains(clienttype.Kinds, clienttype.Kind(t)) {
		writeErr(w, http.StatusBadRequest, "type must be one of the inferred client types or unknown")
		return
	}
	// One client's own record, so a panel can follow a client that is on no
	// page of the current filters. Anything but a 48-bit MAC is a 400, not an
	// empty answer that would read as "this client is gone".
	var macScope string
	if raw := r.URL.Query().Get("mac"); raw != "" {
		mac, err := canonicalObservabilityMAC(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "mac must be a 48-bit address")
			return
		}
		macScope = mac
	}

	devices, err := s.Store.Devices(ctx)
	if handleStoreErr(w, err, "devices") {
		return
	}

	// Capture the latest baseline association set before filtering. The same
	// map enriches returned rows below. If it were overlaid only after the SQL
	// page was selected, a client could render as wireless in the unfiltered
	// view and disappear from ?connection=wireless.
	live, liveMACs, _, partialOnly := s.liveWirelessEvidence(devices)
	presenceEvidence, liveActive := s.liveClientPresence(devices, now)
	active := make(map[string]bool, len(liveActive))
	for _, mac := range liveActive {
		active[mac] = true
	}
	// Band, like Connection, is decided before paging so the filter, its facet
	// and the rows agree. Only live evidence carries a band: a rollup says a
	// client was associated, not to which radio. A band is served only while
	// the client's own association proof is inside the online window and the
	// inventory entry the band came from has not expired; the daemon ages a
	// device's station set out after the same window, drops it on pause, and
	// ends its bands when a poll fails or an apply reconfigures the radios.
	liveBands := make(map[string]string, len(live))
	for mac, st := range live {
		if st.band != "" && !st.ambiguous && active[mac] && now.Before(st.bandUntil) {
			liveBands[mac] = st.band
		}
	}
	infrastructure := s.infrastructureMACs(devices)

	// The inferred type is computed on read, from the stored name and MAC, so
	// it follows the rules and the vendor table of the running build and never
	// goes stale in the database. The store classifies inside the snapshot it
	// pages from, like Band before paging, so the Type filter, its facet and
	// the rows agree; each returned row is classified again below from that
	// same snapshot's name and MAC, which gives the same answer.
	//
	// Filters, paging and facet counts all go to the database. The grid used to
	// receive every client and narrow them in the browser, which is correct
	// only while the page is the whole table — and the rail counted the page it
	// held, so on a paged fleet it would report "4 wireless" from a page of 100
	// while the table held four hundred.
	page, err := s.Store.ClientsPage(ctx, store.ClientFilter{
		SeenSince:     since,
		ActiveSince:   onlineCutoff,
		LiveActive:    liveActive,
		WirelessKinds: wirelessKinds,
		LiveWireless:  liveMACs,
		LiveBands:     liveBands,
		TypeOf:        typeOf,
		ExcludeMACs:   infrastructure,
		MAC:           macScope,
		Presence:      r.URL.Query().Get("presence"),
		Connection:    r.URL.Query().Get("connection"),
		Band:          r.URL.Query().Get("band"),
		Scope:         r.URL.Query().Get("scope"),
		Type:          r.URL.Query().Get("type"),
		Limit:         limit,
		Offset:        offset,
	})
	if handleStoreErr(w, err, "clients") {
		return
	}

	// One pass over the recent RSSI series to find which MACs are associated,
	// and where. Done as a single query rather than per client: a 40-client
	// network would otherwise issue 40 round trips to render one screen.
	rf := s.recentStations(ctx, now)
	// What is associated RIGHT NOW, over the top of the rollups.
	//
	// recentStations reads rollup_5m, which only exists after the five-minute
	// flush and only gets written at all while a focused poll is running. So a
	// client that is associated this second showed as "unknown" on every column
	// until somebody opened a device screen and then waited out a flush.
	//
	// hostapd's get_clients runs at the baseline rate and already carries every
	// MAC and its RSSI. Live wins where both exist: the rollup is an average
	// over a five-minute bucket, and the question the grid asks is about now.
	for mac, st := range live {
		e := rf[mac]
		// A roam changes the attribution immediately; a retained retry bucket
		// from the previous AP must not become a measurement on the new AP.
		if st.ambiguous || e.deviceID == nil || st.deviceID == nil || *e.deviceID != *st.deviceID {
			e.retry = nil
		}
		e.deviceID = st.deviceID
		e.associationAmbiguous = st.ambiguous
		e.haveSignal = st.signal != nil && !st.ambiguous
		if e.haveSignal {
			e.signal = *st.signal
		}
		e.live = true
		rf[mac] = e
	}
	out := make([]clientView, 0, len(page.Clients))
	for _, c := range page.Clients {
		lastSeen, seen := presenceEvidence[strings.ToLower(c.MAC)]
		if seen {
			c.LastSeen = &lastSeen
		} else {
			c.LastSeen = nil
		}
		v := clientView{Client: c, Connection: "unknown", InferredType: clienttype.Classify(c.Name, c.MAC)}
		// Use the exact same authoritative active set that selected and faceted
		// this row in ClientsPage. Durable rollups and retained LastSeen values
		// can enrich history, but neither can turn a filtered row online.
		v.Online = active[strings.ToLower(c.MAC)]
		if st, ok := rf[strings.ToLower(c.MAC)]; ok {
			v.Connection = "wireless"
			v.AssociationAmbiguous = st.associationAmbiguous
			v.Band = liveBands[strings.ToLower(c.MAC)]
			// Signal is reported only when something actually measured one. A
			// station hostapd lists without an RSSI is associated and unmeasured,
			// and 0 dBm would draw as a perfect signal.
			if st.haveSignal {
				sig := st.signal
				v.Signal = &sig
			}
			if st.deviceID != nil {
				deviceID := *st.deviceID
				v.DeviceID = &deviceID
			}
			if st.retry != nil {
				v.RetryPct = st.retry
			}
		}
		// Why an online client has no band, from the evidence rather than
		// guessed by the screen: offline rows carry neither, it does not apply.
		if v.Online && v.Band == "" {
			v.BandUnknown = bandUnknownReason(live, partialOnly, strings.ToLower(c.MAC))
		}
		out = append(out, v)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"clients": out,
		"total":   page.Total,
		"limit":   limit,
		"offset":  offset,
		// Counted over the whole filtered table, each rail with the OTHER
		// filters applied but not its own — so every option answers "how many
		// would I get if I clicked that instead?".
		"facets": map[string]any{
			"presence":   page.Presence,
			"connection": page.Connection,
			"band":       page.Band,
			"scope":      page.Scope,
			"type":       page.Type,
		},
		// Says plainly why most rows have no RF data, so the UI can explain it
		// rather than leaving a column mysteriously empty.
		//
		// Names every column it covers. It listed only signal and retry until
		// the access-point column was added and not added here, and an empty
		// column beside an explanation that does not mention it reads as a
		// column that is broken — which is how it was first reported.
		"note": s.rfNote(ctx),
		// The scoping caveat, in the response rather than only in the UI, so an
		// API consumer gets it too.
		"scope_note": "clients are scoped by which of the device's own IPv4 " +
			"subnets their address falls in; \"upstream\" means the interface " +
			"carrying the default route. With no gateway adopted, a client that " +
			"has joined an adopted access point is local, and a host that is only " +
			"a neighbour on the network with that route is unknown, because it may be " +
			"a wired client or the router. Otherwise unknown means no address was observed, " +
			"the address matched none of the successfully read subnets, or a " +
			"device's network-interface or installed-route evidence could not be read. Open Devices and " +
			"check \"What the controller cannot read here\"; re-probe transient " +
			"failures, and re-adopt only when it reports a permanent permission gap",
	})
}

// typeOf is the store's view of the inferred type: the kind alone.
func typeOf(mac, name string) string { return string(clienttype.Classify(name, mac).Kind) }

// rfNote explains why the radio columns are empty, from the reason they
// actually are.
//
// It used to be one fixed sentence — "comes from the focused poll tier, so all
// three are present only for devices a screen is currently watching" — with
// the UI appending "Open a device to populate them."
//
// That is one of three possible causes, stated as though it were the only one.
// Reported by the operator against a fleet where every managed radio had ZERO
// associated stations: the clients in the grid were on other access points
// entirely, arriving through ARP and DHCP rather than through any radio we
// poll. Opening a device would have run a focused poll, read an empty
// assoclist, and changed nothing — advice that cannot work, for a cause that
// was not the cause.
//
// The distinction costs nothing to make. hostapd's get_clients runs at the
// BASELINE rate, so the associated-station count is already known for every
// device on every poll; only the per-station RSSI needs the focused tier.
//
// Three-state, like everything else here: clients present, none present, and
// no poll has said. "None" is a fleet-wide claim, so it needs a known zero
// from every managed wireless device: one that cannot say (a failed poll, a
// pause, a BSS that did not answer) could be serving the rows below.
func (s *Server) rfNote(ctx context.Context) string {
	const unknown = "the controller could not determine whether any client is " +
		"associated to its access points, so the missing access-point and signal " +
		"values cannot be classified yet"

	if s.Fleet == nil {
		return unknown
	}
	devs, err := s.Store.Devices(ctx)
	if err != nil {
		return unknown
	}
	var associated, known, unknownDevices int
	for _, d := range devs {
		if !d.Adopted() || !model.DeviceFunctionsOf(d.Functions, d.Role).Wireless() {
			continue
		}
		if n, ok := s.Fleet.LiveClients(d.ID); ok {
			known++
			associated += n
		} else {
			unknownDevices++
		}
	}
	switch {
	case known == 0, associated == 0 && unknownDevices > 0:
		return unknown
	case associated == 0:
		return "no client is associated to any access point this controller " +
			"manages. The rows below are hosts seen on the network through ARP " +
			"and DHCP, and their signal, access point and retry rate belong to " +
			"whatever is actually serving them — opening a device will not fill " +
			"these in"
	case unknownDevices > 0:
		// Some access points report clients and another cannot say: the rows
		// without values may be on the one that cannot.
		return "every baseline poll asks the managed access points for association, access point and " +
			"signal, but " + strconv.Itoa(unknownDevices) + " of them could not say which clients are " +
			"associated, so a row without those values may be served by one of them or by an access point " +
			"this controller does not manage. A signal is also left out where an access point gave none or " +
			"the client's access point is ambiguous. TX retry rate alone needs the focused poll tier; open " +
			"the associated access point to populate it"
	}
	return "every baseline poll asks the managed access points for association, access point and " +
		"signal. Rows without association and access point are not currently reported by a managed " +
		"access point; a signal is also left out where an access point gave none or the client's access " +
		"point is ambiguous. TX retry rate alone needs the focused poll tier; open the associated access " +
		"point to populate it"
}

type stationRF struct {
	deviceID *int64
	signal   int
	// haveSignal separates "no RSSI was reported" from a reading of 0 dBm,
	// which is a real value and an implausible one.
	haveSignal bool
	retry      *float64
	// live marks an entry from the current poll rather than a rollup bucket.
	live bool
	// associationAmbiguous prevents the grid from choosing one AP or RF value
	// when current evidence contains competing devices or BSSes.
	associationAmbiguous bool
}

// liveStation is one associated client from the baseline poll.
type liveStation struct {
	deviceID  *int64
	signal    *int
	ambiguous bool
	// band is the radio band of the single BSS reporting this client, empty
	// when ambiguous or when the poll could not join the BSS to a radio.
	band string
	// bandUntil is when band stops being current (LiveStation.BandUntil).
	bandUntil time.Time
}

// recentStations reads the newest RSSI (and retry) rollup per station MAC, and
// decides which AP a client is on.
//
// The window is deliberately short. A station series persists for the full
// retention period, so without a recency bound this would report a client as
// wireless-and-at-−52-dBm two weeks after it left.
//
// The AP is chosen in SQL, per MAC, before any metric is read. That ordering is
// the point. This used to be a flat scan with last-row-wins, which meant three
// things, none of them intended: a client heard by two APs in the same
// five-minute bucket was attributed to whichever one the collector happened to
// poll second; the signal could come from one AP while the retry rate came from
// another, because each row overwrote its own field independently; and the same
// grid, refreshed, could move a stationary client between APs. Holding the
// evidence fixed and reversing only the write order flipped the answer — so
// nothing about the radio decided it.
//
// Newest bucket first, then strongest signal. A client is heard far better by
// the AP it is associated to than by a neighbour that merely overhears it, so
// within one bucket the stronger reading is the association. device_id last,
// only so that a genuine tie is stable rather than arbitrary.
func (s *Server) recentStations(ctx context.Context, now time.Time) map[string]stationRF {
	out := map[string]stationRF{}
	cutoff := now.Add(-clientActiveWindow).Unix()

	rows, err := s.Store.SQL().QueryContext(ctx, `
WITH sta AS (
  SELECT se.key AS mac, se.device_id AS device_id, se.kind AS kind,
         r.ts AS ts, r.avg AS avg
    FROM rollup_5m r
    JOIN series se ON se.id = r.series_id
   WHERE se.kind IN (?, ?) AND r.ts >= ?
),
-- The AP each MAC is on: strongest recent RSSI wins. Retry rows are excluded
-- from the ranking entirely — a retry percentage says nothing about which
-- radio a client is near, and letting one vote was how a device with no RSSI
-- reading at all could win the attribution.
winner AS (
  SELECT mac, device_id,
         ROW_NUMBER() OVER (
           PARTITION BY mac ORDER BY ts DESC, avg DESC, device_id
         ) AS rn
    FROM sta WHERE kind = ?
)
SELECT s.mac, s.device_id, s.kind, s.avg
  FROM sta s
  JOIN winner w ON w.mac = s.mac AND w.device_id = s.device_id AND w.rn = 1
 ORDER BY s.ts`,
		string(telemetry.KindStaRSSI), string(telemetry.KindStaRetryDelta), cutoff,
		string(telemetry.KindStaRSSI))
	if err != nil {
		s.Log.Debug("could not read station telemetry", "err", err)
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var mac, kind string
		var deviceID int64
		var avg float64
		if err := rows.Scan(&mac, &deviceID, &kind, &avg); err != nil {
			return out
		}
		// Every row here already belongs to the winning AP, so the only thing
		// last-write-wins still decides is which of that AP's buckets to take —
		// and ordered by ts, that is the most recent one.
		e := out[mac]
		id := deviceID
		e.deviceID = &id
		switch telemetry.Kind(kind) {
		case telemetry.KindStaRSSI:
			e.signal = int(avg)
			e.haveSignal = true
		case telemetry.KindStaRetryDelta:
			v := avg
			e.retry = &v
		}
		out[mac] = e
	}
	return out
}
