package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// Wi-Fi quality per access point and radio (ap-wifi-v1), read from what is
// already stored. Nothing here collects: utilisation, retries and per-client
// wifi-v1 are written only by focused polls, so a reading exists only for a
// 5-minute bucket in which somebody had the access point open.

// wifiQualityEdgeLimit bounds one read of association history. A truncated
// read cannot vouch for a client's radio, so it places nobody.
const wifiQualityEdgeLimit = 20_000

// wifiQualityBatch is the most devices one store read may name.
const wifiQualityBatch = 512

// Radio states. Only "measured" carries a score. "no_clients" and "off" are
// known states that leave the radio out of its access point's reading, and
// each needs evidence from the bucket itself; "unavailable" is a missing or
// contradictory input and makes that reading null.
const (
	wifiRadioMeasured    = "measured"
	wifiRadioNoClients   = "no_clients"
	wifiRadioOff         = "off"
	wifiRadioUnavailable = "unavailable"
)

// Names of the three inputs, as listed in a radio's Missing.
const (
	wifiInputExperience  = "client_experience"
	wifiInputUtilization = "utilization"
	wifiInputRetry       = "retry"
)

const (
	wifiQualityNoReading = "No reading in the last 6 hours. Radio utilisation, retries and per-client experience are recorded only while someone has this access point's panel open."
	wifiQualityNoStore   = "The stored telemetry could not be read."
)

type wifiQualityFormulaView struct {
	Name          string             `json:"name"`
	ClientFormula string             `json:"client_formula"`
	Weights       map[string]float64 `json:"weights"`
	MissingPolicy string             `json:"missing_policy"`
	Aggregate     string             `json:"aggregate"`
	Coverage      string             `json:"coverage"`
}

func wifiQualityFormula() wifiQualityFormulaView {
	return wifiQualityFormulaView{
		Name:          telemetry.APQualityFormula,
		ClientFormula: telemetry.ExperienceFormula,
		Weights: map[string]float64{
			wifiInputExperience: .50, "utilization_headroom": .25, "retry_headroom": .25,
		},
		MissingPolicy: "a radio's score is null when its client experience, utilisation or retry input is missing; weights are never renormalised",
		Aggregate:     "the access point's score is its lowest measured radio; null when any radio that should be measured is not, or when the radio inventory is unknown or stale",
		Coverage:      "clients_covered counts the distinct clients with a wifi-v1 reading placed on a radio, placed only when one measured association spans the whole bucket; clients_associated counts the distinct clients the stored associations show on that radio, or on the access point, during the same bucket",
	}
}

// wifiQualityRadio is one radio's reading in the access point's bucket.
// ClientsAssociated is the distinct clients the stored associations place on
// this radio during the bucket; null when they cannot be placed.
type wifiQualityRadio struct {
	RadioKey          string   `json:"radio_key"`
	Band              string   `json:"band,omitempty"`
	State             string   `json:"state"`
	Score             *float64 `json:"score"`
	Missing           []string `json:"missing"`
	Reason            string   `json:"reason,omitempty"`
	ClientExperience  *float64 `json:"client_experience"`
	UtilizationPct    *float64 `json:"utilization_pct"`
	RetryPct          *float64 `json:"retry_pct"`
	ClientsCovered    int      `json:"clients_covered"`
	ClientsAssociated *int     `json:"clients_associated"`
}

// wifiQualityAP is one access point's reading: every radio from one bucket,
// the newest in the window in which any of its radios recorded utilisation or
// a retry rate. Freshness and AsOf describe that bucket, not the score: a null
// score keeps the bucket it was looked for in.
type wifiQualityAP struct {
	DeviceID            int64              `json:"device_id"`
	Name                string             `json:"name"`
	Status              string             `json:"status"`
	Score               *float64           `json:"score"`
	Freshness           string             `json:"freshness"`
	BucketStart         *int64             `json:"bucket_start"`
	AsOf                *int64             `json:"as_of"`
	Reason              string             `json:"reason,omitempty"`
	ClientsCovered      int                `json:"clients_covered"`
	ClientsAssociated   *int               `json:"clients_associated"`
	ClientsUnattributed int                `json:"clients_unattributed"`
	Radios              []wifiQualityRadio `json:"radios"`
}

type wifiQualityResponse struct {
	GeneratedAt  int64                  `json:"generated_at"`
	Resolution   string                 `json:"resolution"`
	BucketMS     int64                  `json:"bucket_ms"`
	From         int64                  `json:"from"`
	To           int64                  `json:"to"`
	Formula      wifiQualityFormulaView `json:"formula"`
	AccessPoints []wifiQualityAP        `json:"access_points"`
}

func newWiFiQualityAP(id int64, name, status string) wifiQualityAP {
	return wifiQualityAP{DeviceID: id, Name: name, Status: status, Freshness: "unavailable",
		Reason: wifiQualityNoReading, Radios: []wifiQualityRadio{}}
}

// handleWiFiQuality serves every adopted access point's reading, or one
// device's with ?device_id=. The parameter is either absent or exactly one
// positive integer.
func (s *Server) handleWiFiQuality(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeCodedErr(w, http.StatusBadRequest, "invalid_request", "the query string is malformed")
		return
	}
	var devices []*store.Device
	raw, single := query["device_id"]
	if single {
		id, err := int64(0), error(nil)
		if len(raw) == 1 {
			id, err = strconv.ParseInt(raw[0], 10, 64)
		}
		if len(raw) != 1 || err != nil || id <= 0 {
			writeCodedErr(w, http.StatusBadRequest, "invalid_request", "device_id must be one positive integer")
			return
		}
		dev, err := s.Store.DeviceByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "no adopted access point has that device_id")
			return
		}
		if handleStoreErr(w, err, "device") {
			return
		}
		devices = []*store.Device{dev}
	} else {
		var err error
		devices, err = s.Store.Devices(ctx)
		if handleStoreErr(w, err, "devices") {
			return
		}
	}
	now := s.now()
	aps := []wifiQualityAP{}
	for _, dev := range devices {
		v := s.viewDevice(dev, now)
		if v.Adopted && slices.Contains(v.Functions, string(model.FunctionAP)) {
			aps = append(aps, newWiFiQualityAP(v.ID, v.Name, v.Status))
		}
	}
	if single && len(aps) == 0 {
		writeErr(w, http.StatusNotFound, "no adopted access point has that device_id")
		return
	}
	sort.Slice(aps, func(i, j int) bool {
		a, b := strings.ToLower(aps[i].Name), strings.ToLower(aps[j].Name)
		if a != b {
			return a < b
		}
		return aps[i].DeviceID < aps[j].DeviceID
	})
	to := now.Truncate(telemetry.DefaultWindow)
	from := to.Add(-dashboardWANWindow)
	if !s.wifiQuality(ctx, aps, from.UnixMilli(), to.UnixMilli(), now) {
		writeErr(w, http.StatusInternalServerError, "could not read stored Wi-Fi quality inputs")
		return
	}
	writeJSON(w, http.StatusOK, wifiQualityResponse{
		GeneratedAt: now.UnixMilli(), Resolution: "5m", BucketMS: dashboardWANBucketMS,
		From: from.UnixMilli(), To: to.UnixMilli(), Formula: wifiQualityFormula(), AccessPoints: aps,
	})
}

// wifiQuality fills each access point's reading over [from, to). Store reads
// go in batches of wifiQualityBatch devices: one finds each access point's
// newest bucket; then, per distinct bucket, one reads its inputs and one its
// access points' associations, so the cost follows the buckets, not the APs.
// A batch whose association read hits the limit is read again one access
// point at a time, so one busy access point cannot null another's reading.
// It reports false, with every reading reset, when the store could not be read.
func (s *Server) wifiQuality(ctx context.Context, aps []wifiQualityAP, from, to int64, now time.Time) bool {
	if len(aps) == 0 {
		return true
	}
	failed := func(what string, err error) bool {
		s.Log.Debug("could not read "+what+" for Wi-Fi quality", "err", err)
		for i := range aps {
			aps[i] = newWiFiQualityAP(aps[i].DeviceID, aps[i].Name, aps[i].Status)
			aps[i].Reason = wifiQualityNoStore
		}
		return false
	}
	provider, _ := s.Fleet.(radioFleet)
	statusProvider, _ := s.Fleet.(radioFleetStatus)
	inventories := make(map[int64]wifiInventory, len(aps))
	ids := make([]int64, 0, len(aps))
	for _, ap := range aps {
		ids = append(ids, ap.DeviceID)
		if provider == nil {
			continue
		}
		states, known := provider.Radios(ap.DeviceID)
		stale := false
		if statusProvider != nil {
			if status, ok := statusProvider.RadioStatus(ap.DeviceID); ok && status.Stale {
				stale = true
			}
		}
		inventories[ap.DeviceID] = newWiFiInventory(states, known && !stale, known && stale)
	}
	// Each access point's bucket is its newest one with a utilisation or retry
	// rate, preferring the newest inside the span over which the inventory
	// confirmed one interface mapping: only there can clients be placed.
	newest := map[int64]int64{}
	confirmed := map[int64]int64{}
	for chunk := range slices.Chunk(ids, wifiQualityBatch) {
		rows, _, _, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
			DeviceIDs: chunk, From: from, To: to,
			Kinds: []string{string(telemetry.KindRadioUtilization), string(telemetry.KindRadioRetryDelta)},
		})
		if err != nil {
			return failed("stored radio utilisation", err)
		}
		for _, row := range rows {
			newest[row.DeviceID] = max(newest[row.DeviceID], row.TS)
			if inventories[row.DeviceID].mapsBucket(row.TS) {
				confirmed[row.DeviceID] = max(confirmed[row.DeviceID], row.TS)
			}
		}
	}
	bucket := newest
	for id, b := range confirmed {
		bucket[id] = b
	}

	byBucket := map[int64][]int64{}
	for id, b := range bucket {
		byBucket[b] = append(byBucket[b], id)
	}
	type associations struct {
		edges []model.TopologyEdge
		ok    bool
	}
	inBucket := map[int64][]store.ObservabilityRollup{}
	assocOf := map[int64]associations{}
	readAssociations := func(chunk []int64, b int64) (bool, error) {
		edges, truncated, err := s.Store.WirelessAssociationsBetween(ctx, chunk, b, b+dashboardWANBucketMS, wifiQualityEdgeLimit)
		if err != nil || truncated {
			return truncated, err
		}
		per := map[int64][]model.TopologyEdge{}
		for _, edge := range edges {
			if edge.ParentDeviceID != nil {
				per[*edge.ParentDeviceID] = append(per[*edge.ParentDeviceID], edge)
			}
		}
		for _, id := range chunk {
			assocOf[id] = associations{edges: per[id], ok: true}
		}
		return false, nil
	}
	for b, members := range byBucket {
		slices.Sort(members)
		for chunk := range slices.Chunk(members, wifiQualityBatch) {
			rows, _, _, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
				DeviceIDs: chunk, From: b, To: b + dashboardWANBucketMS,
				Kinds: []string{string(telemetry.KindStaExperienceWiFiV1), string(telemetry.KindRadioUtilization),
					string(telemetry.KindRadioRetryDelta), string(telemetry.KindRadioClients),
					string(telemetry.KindPollRadioSplit)},
			})
			if err != nil {
				return failed("stored Wi-Fi quality inputs", err)
			}
			for _, row := range rows {
				if row.TS == b {
					inBucket[row.DeviceID] = append(inBucket[row.DeviceID], row)
				}
			}
			truncated, err := readAssociations(chunk, b)
			if err != nil {
				return failed("association history", err)
			}
			if truncated && len(chunk) > 1 {
				for _, id := range chunk {
					if _, err := readAssociations([]int64{id}, b); err != nil {
						return failed("association history", err)
					}
				}
			}
		}
	}

	for i := range aps {
		ap := &aps[i]
		inventory := inventories[ap.DeviceID]
		b, ok := bucket[ap.DeviceID]
		if !ok {
			listUnreadRadios(ap, inventory)
			continue
		}
		read := assocOf[ap.DeviceID]
		buildWiFiQuality(ap, b, inBucket[ap.DeviceID], read.edges, read.ok, inventory)
		asOf := b + dashboardWANBucketMS
		ap.BucketStart, ap.AsOf = &b, &asOf
		ap.Freshness = "last_observed"
		if age := now.UnixMilli() - asOf; age >= 0 && age <= dashboardWANFreshness.Milliseconds() {
			ap.Freshness = "fresh"
		}
	}
	return true
}

// listUnreadRadios lists the inventory's radios for an access point with no
// bucket in the window: each unavailable, with every input missing, so the
// radios are named even when no bucket qualified. A stale inventory's radios
// are listed too, and say the list itself is not current.
func listUnreadRadios(ap *wifiQualityAP, inventory wifiInventory) {
	if !inventory.known && !inventory.stale {
		return
	}
	reason := "No five-minute bucket in the last 6 hours had a utilisation or retry rate for any radio of this access point."
	if inventory.stale {
		reason += " This radio is from the last radio inventory read, which is not current."
	}
	for _, state := range inventory.states {
		if state.Key == "" {
			continue
		}
		ap.Radios = append(ap.Radios, wifiQualityRadio{RadioKey: state.Key, Band: state.CurrentBand(),
			State: wifiRadioUnavailable, Reason: reason,
			Missing: []string{wifiInputExperience, wifiInputUtilization, wifiInputRetry}})
	}
	sort.Slice(ap.Radios, func(i, j int) bool { return ap.Radios[i].RadioKey < ap.Radios[j].RadioKey })
}

// wifiInventory is the access point's current radio inventory: which radios
// it has, which are off, and which interface belongs to which radio.
// [mappedFrom, mappedTo] is the span over which every radio kept the same
// interface names in consecutive inventory reads; zero when not known.
type wifiInventory struct {
	states     []radio.LiveState
	known      bool
	stale      bool
	mappedFrom int64
	mappedTo   int64
}

func newWiFiInventory(states []radio.LiveState, known, stale bool) wifiInventory {
	inventory := wifiInventory{states: states, known: known, stale: stale}
	if !known {
		return inventory
	}
	for i, state := range states {
		if state.InterfacesSince <= 0 || state.InventoryObservedAt < state.InterfacesSince {
			inventory.mappedFrom, inventory.mappedTo = 0, 0
			return inventory
		}
		if i == 0 || state.InterfacesSince > inventory.mappedFrom {
			inventory.mappedFrom = state.InterfacesSince
		}
		if i == 0 || state.InventoryObservedAt < inventory.mappedTo {
			inventory.mappedTo = state.InventoryObservedAt
		}
	}
	return inventory
}

// mapsBucket reports whether inventory reads at or before the bucket's start
// and at or after its end gave every radio the same interface names, so an
// interface name stored during the bucket names the radio it names now.
func (inv wifiInventory) mapsBucket(bucket int64) bool {
	return inv.known && inv.mappedFrom > 0 && inv.mappedFrom <= bucket && bucket+dashboardWANBucketMS <= inv.mappedTo
}

// wifiBandLabels names the inventory's bands in the words the UI uses.
var wifiBandLabels = map[string]string{"2g": "2.4 GHz", "5g": "5 GHz", "6g": "6 GHz", "60g": "60 GHz"}

// wifiRadioName is "2.4 GHz (radio1)", or the key alone when the band is unknown.
func wifiRadioName(key, band string) string {
	if label := wifiBandLabels[band]; label != "" {
		return label + " (" + key + ")"
	}
	return key
}

var wifiInputWords = map[string]string{
	wifiInputExperience: "client experience", wifiInputUtilization: "utilisation", wifiInputRetry: "retry rate",
}

// buildWiFiQuality computes one access point's reading from the rollups of
// its bucket, its measured wireless associations during that bucket and its
// radio inventory. Pure, so every rule is testable without a store.
func buildWiFiQuality(ap *wifiQualityAP, bucket int64, rows []store.ObservabilityRollup,
	edges []model.TopologyEdge, edgesOK bool, inventory wifiInventory) {
	utilization := map[string]float64{}
	retry := map[string]float64{}
	peak := map[string]int{}
	least := map[string]int{}
	peakPolls := map[string]int{}
	experience := map[string]float64{}
	keys := map[string]bool{}
	// The bucket's polls and whether every one produced a complete per-radio
	// split, from the one series every full poll records either way. Without
	// it, or without the span of polls that wrote it (a bucket from before
	// either was recorded), coverage is unknown: counts of other series
	// cannot stand in, because each is recorded only by the polls that read
	// its own source.
	polls, splitAll := 0, false
	var pollFirst, pollLast int64
	spanned := func(row store.ObservabilityRollup) bool {
		return row.PollFirst > 0 && row.PollLast >= row.PollFirst
	}
	for _, row := range rows {
		if row.TS == bucket && row.Kind == string(telemetry.KindPollRadioSplit) && row.Key == "" && spanned(row) {
			polls, splitAll = row.Cnt, row.Cnt > 0 && row.Min >= 1
			pollFirst, pollLast = row.PollFirst, row.PollLast
		}
	}
	// With a record, only the rows it vouches for are read: those whose poll
	// span lies inside its own. A later flush for the bucket (a poll observed
	// after the bucket was flushed, a clock stepped back, a restart) is merged
	// into the stored rows it shares, record included, so the record and the
	// inputs again count the same polls; a row whose polls are unknown (a
	// replay over a row from before v29) carries no span and is not read.
	// Every poll that wrote an input also wrote the record, so each row read
	// was counted by polls the record counts.
	vouched := func(row store.ObservabilityRollup) bool {
		return polls == 0 || (spanned(row) && row.PollFirst >= pollFirst && row.PollLast <= pollLast)
	}
	for _, row := range rows {
		if row.TS != bucket || !vouched(row) {
			continue
		}
		switch row.Kind {
		case string(telemetry.KindRadioUtilization):
			utilization[row.Key], keys[row.Key] = row.Avg, true
		case string(telemetry.KindRadioRetryDelta):
			retry[row.Key], keys[row.Key] = row.Avg, true
		case string(telemetry.KindRadioClients):
			peak[row.Key], least[row.Key], peakPolls[row.Key], keys[row.Key] = int(math.Round(row.Max)), int(math.Round(row.Min)), row.Cnt, true
		case string(telemetry.KindStaExperienceWiFiV1):
			experience[strings.ToLower(row.Key)] = row.Avg
		}
	}

	// The interfaces of radios whose identity is not in doubt. A radio whose
	// band evidence contradicts itself maps no interface: nothing is counted
	// under its key.
	ifaceRadio := map[string]string{}
	off := map[string]bool{}
	band := map[string]string{}
	if inventory.known {
		for _, state := range inventory.states {
			if state.Key == "" {
				continue
			}
			keys[state.Key] = true
			band[state.Key] = state.CurrentBand()
			if (state.Disabled != nil && *state.Disabled) || (state.Up != nil && !*state.Up) {
				off[state.Key] = true
			}
			if state.BandConflict() {
				continue
			}
			for _, iface := range state.Interfaces {
				ifaceRadio[iface.Name] = state.Key
			}
		}
	}

	// Each client the stored associations show on this access point during the
	// bucket, and its one radio: a client on two radios, or on an interface
	// the inventory does not map, has none. throughout: one association spans
	// the whole bucket, seen by a complete station read at or before its start
	// and again at or after its end. Only such a client's experience is placed:
	// one that arrived, left or roamed inside the bucket may have recorded its
	// experience on a radio its association does not show.
	type seen struct {
		radio      string
		ambiguous  bool
		unresolved bool
		throughout bool
	}
	end := bucket + dashboardWANBucketMS
	clients := map[string]*seen{}
	for _, edge := range edges {
		if edge.Medium != "wireless" || edge.Confidence != "measured" || edge.ParentDeviceID == nil ||
			*edge.ParentDeviceID != ap.DeviceID || edge.ChildMAC == "" ||
			edge.ValidFrom >= end || edge.LastSeen < bucket ||
			(edge.ValidTo != nil && *edge.ValidTo <= bucket) {
			continue
		}
		mac := strings.ToLower(edge.ChildMAC)
		c := clients[mac]
		if c == nil {
			c = &seen{}
			clients[mac] = c
		}
		key := ifaceRadio[edge.ParentPort]
		if key == "" || (c.radio != "" && key != c.radio) {
			c.ambiguous = true
		}
		c.unresolved = c.unresolved || key == ""
		c.radio = key
		if edge.ValidFrom <= bucket && edge.LastSeen >= end && (edge.ValidTo == nil || *edge.ValidTo >= end) {
			c.throughout = true
		}
	}
	placeable := inventory.known && edgesOK && inventory.mapsBucket(bucket)
	unplacedWhy := ""
	switch {
	case !inventory.known:
		unplacedWhy = "the radio inventory is not current, so clients cannot be placed on a radio"
	case !edgesOK:
		unplacedWhy = "the association history for this interval could not be read in full"
	case !inventory.mapsBucket(bucket):
		unplacedWhy = "no radio inventory read before and after this interval confirmed which radio each interface belonged to"
	}

	// A radio's clients were counted by every poll in the bucket: every poll
	// produced a complete split, and each counted this radio. Only then is a
	// client's experience placed on it: a poll without a per-radio split may
	// have seen the client on another radio of this access point.
	everyPoll := func(key string) bool { return splitAll && peakPolls[key] > 0 && peakPolls[key] == polls }
	associated := map[string]int{}
	throughout := map[string]int{}
	placed := map[string][]float64{}
	// strays: clients that may have been on any radio, so no radio can be
	// left out of the reading as off or empty. A client with a reading and
	// no single radio, or associated on an interface no current radio has.
	strays, unresolved := 0, 0
	for mac, c := range clients {
		if c.unresolved {
			unresolved++
		}
		if !placeable || c.ambiguous || c.radio == "" {
			continue
		}
		associated[c.radio]++
		if !c.throughout {
			continue
		}
		throughout[c.radio]++
		if v, ok := experience[mac]; ok && everyPoll(c.radio) {
			placed[c.radio] = append(placed[c.radio], v)
		}
	}
	for mac := range experience {
		if c := clients[mac]; c == nil || c.ambiguous || c.radio == "" {
			strays++
		}
	}
	strays += unresolved
	exclusionSafe := placeable && strays == 0
	unattributed := len(experience)
	for _, scores := range placed {
		unattributed -= len(scores)
	}
	// Every poll produced a complete per-radio split, in which a radio with a
	// network always has a row, even of zero.
	splitEveryPoll := splitAll
	if edgesOK {
		n := len(clients)
		ap.ClientsAssociated = &n
	}

	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	ap.Radios = make([]wifiQualityRadio, 0, len(ordered))
	var unavailable []wifiQualityRadio
	var lowest *float64
	covered := 0
	for _, key := range ordered {
		r := wifiQualityRadio{RadioKey: key, Band: band[key], Missing: []string{}}
		if v, ok := utilization[key]; ok {
			r.UtilizationPct = &v
		}
		if v, ok := retry[key]; ok {
			r.RetryPct = &v
		}
		if placeable {
			n := associated[key]
			r.ClientsAssociated = &n
		}
		if scores := placed[key]; len(scores) > 0 {
			sum := 0.0
			for _, v := range scores {
				sum += v
			}
			mean := sum / float64(len(scores))
			r.ClientExperience, r.ClientsCovered = &mean, len(scores)
		}
		// Each state that leaves the radio out rests on the bucket's own
		// evidence, and only when every client of the access point is
		// accounted for on one radio (exclusionSafe). Off: the inventory says
		// so now, every poll's complete per-radio split left it out (it had no
		// network), and the bucket holds nothing else for it. No clients: every
		// poll counted zero on it, no retry rate (which needs station counters)
		// was recorded, and no stored association puts a client on it.
		// Contradicted: clients present for the whole bucket are placed on this
		// radio by the current interface mapping, yet some poll counted fewer
		// on it, so the mapping may not be the one the bucket was recorded
		// under.
		recorded := r.UtilizationPct != nil || r.RetryPct != nil || peakPolls[key] > 0 || associated[key] > 0
		countedEveryPoll := everyPoll(key)
		contradicted := placeable && countedEveryPoll && associated[key] > 0 &&
			(peak[key] == 0 || least[key] < throughout[key])
		switch {
		case exclusionSafe && off[key] && !recorded && splitEveryPoll:
			r.State, r.Reason = wifiRadioOff, "The radio inventory reports this radio disabled or down, and no poll in the bucket found a Wi-Fi network on it."
		case contradicted:
			r.State = wifiRadioUnavailable
			r.Missing = append(r.Missing, wifiInputExperience)
			r.ClientExperience, r.ClientsCovered = nil, 0
			r.Reason = "The stored associations place more clients on this radio for the whole bucket than some poll counted on it: which radio each interface belonged to may have changed since."
		case exclusionSafe && countedEveryPoll && peak[key] == 0 && r.UtilizationPct != nil && r.RetryPct == nil:
			r.State, r.Reason = wifiRadioNoClients, "Every poll in the bucket counted no client on this radio."
		default:
			score, ok := telemetry.APQualityV1(r.ClientExperience, r.UtilizationPct, r.RetryPct)
			if ok {
				r.State, r.Score = wifiRadioMeasured, &score
				break
			}
			r.State = wifiRadioUnavailable
			if r.ClientExperience == nil {
				r.Missing = append(r.Missing, wifiInputExperience)
			}
			if r.UtilizationPct == nil {
				r.Missing = append(r.Missing, wifiInputUtilization)
			}
			if r.RetryPct == nil {
				r.Missing = append(r.Missing, wifiInputRetry)
			}
			r.Reason = wifiMissingReason(r, unplacedWhy, unattributed, strays, peak[key], countedEveryPoll, polls > 0)
		}
		if r.State == wifiRadioUnavailable {
			unavailable = append(unavailable, r)
		}
		covered += r.ClientsCovered
		if r.Score != nil && (lowest == nil || *r.Score < *lowest) {
			v := *r.Score
			lowest = &v
		}
		ap.Radios = append(ap.Radios, r)
	}
	ap.ClientsCovered = covered
	// Readings the final placements did not keep, including those a
	// contradicted radio gave back.
	ap.ClientsUnattributed = len(experience) - covered

	switch {
	case !inventory.known:
		ap.Reason = "The radio inventory is not current, so which radios this access point has, and which radio each client was on, is unknown."
		if inventory.stale {
			ap.Reason = "The radio inventory is stale, so which radios this access point has, and which radio each client was on, is not current."
		}
	case placeable && unresolved > 0:
		ap.Reason = "Not computed: " + strconv.Itoa(unresolved) + " client(s) were associated in this bucket on an interface that no current radio has, so a radio may be missing from the reading."
	case len(unavailable) > 0:
		parts := make([]string, 0, len(unavailable))
		for _, r := range unavailable {
			words := make([]string, 0, len(r.Missing))
			for _, input := range r.Missing {
				words = append(words, wifiInputWords[input])
			}
			parts = append(parts, wifiRadioName(r.RadioKey, r.Band)+" has no "+strings.Join(words, ", "))
		}
		ap.Reason = "Not computed: " + strings.Join(parts, "; ") + "."
		if lowest != nil {
			ap.Reason += " The radios that have every input are not scored alone."
		}
	case lowest == nil:
		ap.Reason = "No client was associated with any radio in the bucket, so there is no client experience to score."
	default:
		ap.Score, ap.Reason = lowest, ""
	}
}

// wifiMissingReason says, in words, why an unavailable radio has no score.
func wifiMissingReason(r wifiQualityRadio, unplacedWhy string, unattributed, strays, peak int, countedEveryPoll, splitRecorded bool) string {
	parts := []string{}
	if r.ClientExperience == nil {
		switch {
		case unplacedWhy != "":
			parts = append(parts, "No client experience: "+unplacedWhy+".")
		case !splitRecorded:
			parts = append(parts, "No client experience could be placed on this radio: the bucket holds no record of whether every poll counted each radio's clients, so a client may have spent part of it on another radio.")
		case peak == 0 && !countedEveryPoll:
			parts = append(parts, "No client experience, and not every poll in the bucket counted this radio's clients, so it is not known to have had none.")
		case !countedEveryPoll:
			parts = append(parts, "No client experience could be placed on this radio: not every poll in the bucket counted its clients, so a client may have spent part of the bucket on another radio.")
		case peak == 0 && strays > 0:
			parts = append(parts, "Every poll counted no client on this radio, but some of this access point's clients could not be placed on one radio, so it is not left out of the reading.")
		case unattributed > 0:
			parts = append(parts, "No client experience could be placed on this radio: a reading is placed only for a client associated with one radio for the whole bucket.")
		default:
			parts = append(parts, "No client associated with this radio for the whole bucket had a wifi-v1 reading.")
		}
	}
	if r.UtilizationPct == nil {
		parts = append(parts, "No utilisation was recorded for this radio in the bucket.")
	}
	if r.RetryPct == nil {
		parts = append(parts, "No retry rate was recorded: it needs every associated client's counters in a poll.")
	}
	return strings.Join(parts, " ")
}
