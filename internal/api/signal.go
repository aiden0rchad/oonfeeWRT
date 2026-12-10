package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/roaming"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// The signal matrix and sticky-client inference (Phase 31).
//
// A GET that reads nothing from any device: the stored sta_rssi rollups, the
// last poll's associations held in memory (Fleet.LiveStations), the BSSes
// each AP broadcast at its latest poll if that poll read them (Fleet.BroadcastingNow), the last 802.11k
// cycle's computed neighbour lists (LastNeighbours) and the owner's threshold.
//
// What the matrix can and cannot say. It has two sources, both lists of
// associated stations. hostapd's get_clients, read on every baseline poll,
// says which AP a client is associated to now and with what signal; it is not
// stored. iwinfo's assoclist, read only on the focused tier (while a screen
// watches that AP), is what the sta_rssi rollups are written from, so stored
// history exists only for the time someone watched. Neither says anything
// about a client an AP does not carry. So a missing cell means "this AP sent
// no report of this client in the window", never "the client is out of its
// range" and never a weak signal. usteer was checked as a third source and
// does not qualify: see signalSources.

// signalWindow is how far back the matrix looks. The five-minute table keeps
// 14 days, so a day is always answered whole.
const signalWindow = 24 * time.Hour

// stickyLookback is how far back a weak run is read: longer than the longest
// dwell an owner can set (240 minutes), so any run that qualifies is found,
// and short enough that one batched read stays small. A run that reaches it
// is reported as at least this long.
const stickyLookback = 6 * time.Hour

// neighbourListMaxAge is how old the last 802.11k cycle may be and still say
// where a client could go: three of the automatic 15-minute cycles. Older, an
// AP may have been removed, paused or reconfigured since.
const neighbourListMaxAge = 45 * time.Minute

const signalBucket = 5 * time.Minute

// Sticky states the API adds to roaming's: why a client was not judged.
const (
	stickyOff            = "off"
	stickyNotAssociated  = "not_associated"
	stickyAmbiguous      = "ambiguous"
	stickyIncomplete     = "incomplete_read"
	stickyNoNeighbourRun = "no_neighbour_list"
	stickyBSSUnlisted    = "bss_not_listed"
)

type stickySettingView struct {
	RSSIDBm   *int   `json:"rssi_dbm"`
	DwellMin  int    `json:"dwell_min"`
	Revision  int64  `json:"revision"`
	ChangedAt *int64 `json:"changed_at"`
	ChangedBy string `json:"changed_by"`
}

func stickySettingOf(s store.StickyClientSetting) stickySettingView {
	return stickySettingView{RSSIDBm: s.RSSIDBm, DwellMin: s.DwellMin, Revision: s.Revision,
		ChangedAt: s.ChangedAt, ChangedBy: s.ChangedBy}
}

// SignalAP is one adopted access point, a column of the matrix.
type SignalAP struct {
	DeviceID int64  `json:"device_id"`
	Name     string `json:"name"`
	// LiveRead is false when the last poll's association list of this AP is
	// missing or incomplete: its "associated at the last poll" column is then
	// unknown.
	LiveRead bool `json:"live_read"`
}

// SignalCell is what one AP has reported about one client. Only APs that
// reported the client have a cell; a missing cell is unknown.
type SignalCell struct {
	DeviceID int64 `json:"device_id"`
	// Live is true when the AP's last poll (hostapd get_clients) listed the
	// client as associated; LiveDBm is the RSSI it reported then, nil when it
	// reported none. LivePartial: that poll did not read the AP whole.
	Live        bool `json:"live"`
	LiveDBm     *int `json:"live_dbm"`
	LivePartial bool `json:"live_partial"`
	// LastDBm and LastAt are the newest stored five-minute average (iwinfo
	// assoclist, focused polls) and its bucket start (Unix ms); Buckets how
	// many buckets in the window hold one.
	LastDBm *float64 `json:"last_dbm"`
	LastAt  *int64   `json:"last_at"`
	Buckets int      `json:"buckets"`
}

// StickyCandidate is one BSS the client's AP was told it could roam to.
type StickyCandidate struct {
	BSSID      string `json:"bssid"`
	SSID       string `json:"ssid"`
	DeviceID   *int64 `json:"device_id"`
	DeviceName string `json:"device_name"`
	Iface      string `json:"iface"`
	// Counted is false when the entry is in the list but could not be
	// verified as another access point of the client's network that exists
	// now; NotCountedWhy says why. Only counted candidates enter the verdict.
	Counted       bool   `json:"counted"`
	NotCountedWhy string `json:"not_counted_why,omitempty"`
	// ReadingDBm/ReadingAt: the newest stored reading of this client on the
	// candidate's AP, from an earlier stay there; nil when that AP stored
	// none in the window.
	ReadingDBm *float64 `json:"reading_dbm"`
	ReadingAt  *int64   `json:"reading_at"`
	// ReadingWhy says why there is no reading.
	ReadingWhy string `json:"reading_why,omitempty"`
	RuledOut   bool   `json:"ruled_out"`
}

// StickyInputs is every input of one verdict, shown with it.
type StickyInputs struct {
	DeviceID     *int64   `json:"device_id"`
	DeviceName   string   `json:"device_name"`
	Iface        string   `json:"iface"`
	BSSID        string   `json:"bssid"`
	SSID         string   `json:"ssid"`
	ThresholdDBm *int     `json:"threshold_dbm"`
	MinDwellS    int64    `json:"min_dwell_s"`
	LatestDBm    *float64 `json:"latest_dbm"`
	LatestAt     *int64   `json:"latest_at"`
	WeakSince    *int64   `json:"weak_since"`
	DwellS       int64    `json:"dwell_s"`
	// DwellCapped: the run reaches back to the start of what was read
	// (stickyLookback), so it is at least DwellS long.
	DwellCapped bool `json:"dwell_capped"`
	// ElsewhereAt is the bucket start of the newest stored reading of this
	// client on any other AP: the run is not counted from before it.
	ElsewhereAt    *int64            `json:"elsewhere_at"`
	NeighbourRunAt *int64            `json:"neighbour_run_at"`
	Candidates     []StickyCandidate `json:"candidates"`
}

// StickyView is one client's inferred verdict. Inferred is always true: the
// word belongs to every verdict, so no reader can take one for a measurement.
type StickyView struct {
	State    string       `json:"state"`
	Inferred bool         `json:"inferred"`
	Reason   string       `json:"reason"`
	Inputs   StickyInputs `json:"inputs"`
}

// SignalClient is one row of the matrix.
type SignalClient struct {
	MAC    string       `json:"mac"`
	Cells  []SignalCell `json:"cells"`
	Sticky StickyView   `json:"sticky"`
}

// SignalSource is one candidate source of "which AP hears which client".
type SignalSource struct {
	Name   string `json:"name"`
	Used   bool   `json:"used"`
	Covers string `json:"covers"`
}

// SignalMatrixResult is the whole answer.
type SignalMatrixResult struct {
	From         int64             `json:"from"`
	To           int64             `json:"to"`
	BucketS      int               `json:"bucket_s"`
	Setting      stickySettingView `json:"setting"`
	AccessPoints []SignalAP        `json:"access_points"`
	Clients      []SignalClient    `json:"clients"`
	Sources      []SignalSource    `json:"sources"`
}

// signalSources is what was checked. usteer's two reads the controller holds
// (local_info, remote_info; Phase 35) dump nodes only: usteer_dump_node in
// ubus.c writes bssid, ssid, freq, n_assoc, noise, load, max_assoc,
// roam_events, rrm_nr and node_info, and no client. usteer's per-client
// signals, including clients a node hears but does not carry (connected=0),
// are in get_clients and get_client_info (and connected_clients for the ones
// it carries), which the controller's access does not grant. So it adds
// nothing to the matrix.
var signalSources = []SignalSource{
	{Name: "hostapd", Used: true, Covers: "On every poll, each access point lists the clients associated to it, with their signal. " +
		"Shown as \"at last poll\"; not stored. An access point a client is not associated to sends no report of it."},
	{Name: "iwinfo", Used: true, Covers: "The stored five-minute signal, and the only input to the sticky verdict's time below the threshold. " +
		"It is read only while a screen is watching that access point, so the stored history has gaps whenever nobody was, " +
		"and a gap is never counted as weak. Like hostapd, it lists associated clients only."},
	{Name: "usteer", Used: false, Covers: "The controller reads usteer's lists of access points only. Those lists carry no client " +
		"and no signal, so usteer does not say which access points hear a client. Its per-client lists need access " +
		"the controller does not have."},
}

func (s *Server) handleSignalMatrix(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now()
	to := now.UnixMilli()
	from := now.Add(-signalWindow).UnixMilli()
	setting, err := s.Store.StickyClientSetting(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the sticky-client threshold")
		return
	}
	devices, err := s.Store.Devices(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read devices")
		return
	}
	stored, err := s.Store.LatestStationSignals(ctx, string(telemetry.KindStaRSSI), from, to)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read stored signals")
		return
	}
	res := SignalMatrixResult{From: from, To: to, BucketS: int(signalBucket / time.Second),
		Setting: stickySettingOf(setting), AccessPoints: []SignalAP{}, Clients: []SignalClient{}, Sources: signalSources}

	sc := signalContext{now: now, setting: setting, names: map[int64]string{},
		live: map[string][]liveSighting{}, bss: map[string]bssRef{}, dupBSS: map[string]bool{}, ifaceBSS: map[ifaceKey]bssRef{},
		silentSince: map[int64]int64{}, unread: map[int64]string{}, stored: map[pairKey]store.StationSignal{}, lists: map[roaming.Target]NeighbourList{},
		history: map[pairKey][]roaming.RSSIBucket{}}
	for _, d := range devices {
		sc.names[d.ID] = deviceDisplayName(d)
		if !d.Adopted() || !model.DeviceFunctionsOf(d.Functions, d.Role).Wireless() {
			continue
		}
		ap := SignalAP{DeviceID: d.ID, Name: deviceDisplayName(d)}
		// A paused AP is not polled, and one that has not answered within its
		// offline window keeps the lists of its last good poll: what it last
		// saw is evidence of nothing now. It neither carries a client nor
		// broadcasts a network as far as this read is concerned. The same
		// holds when its latest poll failed (poll_state "backoff": last_seen
		// is then the failure's time, so the window alone would pass it).
		answering := !d.Paused() && d.LastSeen != nil && now.Sub(time.Unix(*d.LastSeen, 0)) <= s.deviceOfflineAfter(d)
		if !answering && d.LastSeen != nil {
			sc.silentSince[d.ID] = *d.LastSeen
		}
		if answering && d.PollState == "backoff" {
			sc.unread[d.ID] = "its access point's latest poll failed, so it is not known to broadcast now"
		}
		if s.Fleet != nil && answering && d.PollState != "backoff" {
			stations, complete := s.Fleet.LiveStations(d.ID)
			ap.LiveRead = complete
			// An incomplete read proves the MACs it lists were there, so they
			// are shown as associated; what it does not list stays unknown.
			for mac, sightings := range stations {
				mac = strings.ToLower(mac)
				for _, st := range sightings {
					sc.live[mac] = append(sc.live[mac], liveSighting{deviceID: d.ID, iface: st.Iface, signal: st.Signal, partial: !complete})
				}
			}
			// Only what the latest poll itself read: a list cached from an
			// earlier poll whose hostapd reads answered says nothing of now.
			aps, ok := s.Fleet.BroadcastingNow(d.ID)
			if !ok {
				sc.unread[d.ID] = "its access point's latest poll did not read what it broadcasts, so it is not known to broadcast now"
			}
			for _, a := range aps {
				ref := bssRef{deviceID: d.ID, iface: a.Iface, bssid: strings.ToLower(a.BSSID), ssid: a.SSID}
				if b, ok := model.BandForFrequency(a.Freq); ok {
					ref.band = string(b)
				}
				if ref.bssid != "" {
					// Two APs claiming one BSSID: neither is the one a list names.
					if prev, seen := sc.bss[ref.bssid]; seen && prev.deviceID != d.ID {
						sc.dupBSS[ref.bssid] = true
					}
					sc.bss[ref.bssid] = ref
				}
				sc.ifaceBSS[ifaceKey{d.ID, a.Iface}] = ref
			}
		}
		res.AccessPoints = append(res.AccessPoints, ap)
	}
	sort.Slice(res.AccessPoints, func(i, j int) bool { return res.AccessPoints[i].DeviceID < res.AccessPoints[j].DeviceID })

	macs := map[string]bool{}
	for _, row := range stored {
		mac := strings.ToLower(row.MAC)
		sc.stored[pairKey{mac, row.DeviceID}] = row
		macs[mac] = true
	}
	for mac := range sc.live {
		macs[mac] = true
	}
	if s.LastNeighbours != nil {
		sc.run, sc.runErr, sc.runAt, sc.ran = s.LastNeighbours()
	}
	if sc.run != nil {
		for _, l := range sc.run.Lists {
			sc.lists[roaming.Target{DeviceID: l.DeviceID, Iface: l.Iface}] = l
		}
	}
	if err := s.readWeakRuns(r, &sc); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read stored signals")
		return
	}

	ordered := make([]string, 0, len(macs))
	for mac := range macs {
		ordered = append(ordered, mac)
	}
	sort.Strings(ordered)
	for _, mac := range ordered {
		row := SignalClient{MAC: mac, Cells: []SignalCell{}}
		for _, ap := range res.AccessPoints {
			c := SignalCell{DeviceID: ap.DeviceID}
			heard := false
			if st, ok := sc.stored[pairKey{mac, ap.DeviceID}]; ok {
				avg, at := st.AvgDBm, st.TS
				c.LastDBm, c.LastAt, c.Buckets = &avg, &at, st.Buckets
				heard = true
			}
			on := sc.liveOn(mac, ap.DeviceID)
			if len(on) > 0 {
				c.Live, c.LivePartial, heard = true, on[0].partial, true
				// Two BSSes of one AP listing the MAC: no single RSSI is its.
				if len(on) == 1 {
					c.LiveDBm = on[0].signal
				}
			}
			if heard {
				row.Cells = append(row.Cells, c)
			}
		}
		row.Sticky = sc.judge(mac)
		res.Clients = append(res.Clients, row)
	}
	writeJSON(w, http.StatusOK, res)
}

type pairKey struct {
	mac      string
	deviceID int64
}

type ifaceKey struct {
	deviceID int64
	iface    string
}

type liveSighting struct {
	deviceID int64
	iface    string
	signal   *int
	// partial: the AP's last poll did not read it whole.
	partial bool
}

// bssRef is one BSS an AP broadcast at its last poll.
type bssRef struct {
	deviceID    int64
	iface       string
	bssid, ssid string
	band        string // "2g", "5g", "6g" from the BSS's frequency; empty when unknown
}

// signalContext is one request's inputs, read once for every client.
type signalContext struct {
	now      time.Time
	setting  store.StickyClientSetting
	names    map[int64]string
	live     map[string][]liveSighting
	bss      map[string]bssRef // by lower-case BSSID
	dupBSS   map[string]bool   // BSSIDs more than one AP broadcast
	ifaceBSS map[ifaceKey]bssRef
	// silentSince: APs that have not answered within their offline window,
	// with the last time they did (Unix seconds).
	silentSince map[int64]int64
	// unread: APs that answered recently but whose latest poll failed or did
	// not read their BSS inventory, with the reason shown on a candidate.
	unread map[int64]string
	stored map[pairKey]store.StationSignal
	lists  map[roaming.Target]NeighbourList
	run    *NeighbourResult
	runErr string
	runAt  time.Time
	ran    bool
	// history is the weak-run read of every client whose one AP's latest
	// stored reading is below the threshold, from one batched query.
	history  map[pairKey][]roaming.RSSIBucket
	lookback int64 // the first bucket start history can hold, Unix ms
}

func (sc *signalContext) liveOn(mac string, deviceID int64) []liveSighting {
	var out []liveSighting
	for _, sg := range sc.live[mac] {
		if sg.deviceID == deviceID {
			out = append(out, sg)
		}
	}
	return out
}

// readWeakRuns reads, in one query, the stored buckets of every client that
// is associated to exactly one AP and whose latest stored reading there is
// below the threshold: the only clients whose run length matters. Every
// other client is judged on its latest reading alone.
func (s *Server) readWeakRuns(r *http.Request, sc *signalContext) error {
	if sc.setting.RSSIDBm == nil {
		return nil
	}
	threshold := float64(*sc.setting.RSSIDBm)
	want := map[pairKey]bool{}
	devices := map[int64]bool{}
	for mac, sightings := range sc.live {
		if len(sightings) != 1 || sightings[0].partial {
			continue
		}
		key := pairKey{mac, sightings[0].deviceID}
		if st, ok := sc.stored[key]; ok && st.AvgDBm < threshold {
			want[key] = true
			devices[key.deviceID] = true
		}
	}
	sc.lookback = sc.now.Add(-stickyLookback).UnixMilli()
	if len(want) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(devices))
	for id := range devices {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	// Read past now on purpose: a bucket stored later than the controller's
	// clock (the clock was set back) must reach Judge, which then withholds
	// the verdict instead of judging the older weak buckets as the newest.
	// The reach is the widest range the store still answers from five-minute
	// buckets (seven days from the lookback start); a rollback larger than
	// that is not caught here.
	rows, _, _, err := s.Store.QueryObservabilityRollups(r.Context(), store.ObservabilityRollupQuery{
		DeviceIDs: ids, Kinds: []string{string(telemetry.KindStaRSSI)}, From: sc.lookback, To: sc.lookback + (7 * 24 * time.Hour).Milliseconds()})
	if err != nil {
		return err
	}
	for _, row := range rows {
		key := pairKey{strings.ToLower(row.Key), row.DeviceID}
		if want[key] {
			sc.history[key] = append(sc.history[key], roaming.RSSIBucket{TS: row.TS, AvgDBm: row.Avg})
		}
	}
	for key := range sc.history {
		b := sc.history[key]
		sort.Slice(b, func(i, j int) bool { return b[i].TS < b[j].TS })
	}
	return nil
}

// judge gathers one client's inputs and asks roaming.Judge. The order of the
// early answers matters: each says what is missing before anything that
// depends on it is read.
func (sc *signalContext) judge(mac string) StickyView {
	v := StickyView{Inferred: true, Inputs: StickyInputs{ThresholdDBm: sc.setting.RSSIDBm,
		MinDwellS: int64(sc.setting.DwellMin) * 60, Candidates: []StickyCandidate{}}}
	if sc.ran && sc.run != nil {
		at := sc.runAt.Unix()
		v.Inputs.NeighbourRunAt = &at
	}
	if sc.setting.RSSIDBm == nil {
		v.State = stickyOff
		v.Reason = "Sticky-client detection is off: no owner has set a signal threshold."
		return v
	}
	threshold := *sc.setting.RSSIDBm
	// The rule the client list uses: a sighting from a poll that did not read
	// its AP whole proves the client was there, but cannot make another AP's
	// sighting the only one.
	sightings := sc.live[mac]
	whole := 0
	for _, sg := range sightings {
		if !sg.partial {
			whole++
		}
	}
	switch {
	case len(sightings) == 0:
		v.State = stickyNotAssociated
		v.Reason = "No access point that answered recently listed this client as associated at its last poll, so it is not judged. No association report is not proof it left."
		return v
	case len(sightings) > 1:
		v.State = stickyAmbiguous
		v.Reason = "More than one access point or Wi-Fi network listed this client at the last poll, so there is no single access point to judge it on."
		return v
	case whole == 0:
		v.State = stickyIncomplete
		v.Reason = "Only a poll that did not read its access point whole listed this client, so it is not judged."
		return v
	}
	sg := sightings[0]
	id := sg.deviceID
	v.Inputs.DeviceID, v.Inputs.DeviceName, v.Inputs.Iface = &id, sc.names[id], sg.iface
	serving, broadcasting := sc.ifaceBSS[ifaceKey{id, sg.iface}]
	if broadcasting {
		v.Inputs.BSSID, v.Inputs.SSID = serving.bssid, serving.ssid
	}

	// A stay elsewhere bounds the run: the client left this AP then.
	var notBefore int64
	for key, st := range sc.stored {
		if key.mac == mac && key.deviceID != id && (v.Inputs.ElsewhereAt == nil || st.TS > *v.Inputs.ElsewhereAt) {
			at := st.TS
			v.Inputs.ElsewhereAt = &at
			notBefore = at + signalBucket.Milliseconds()
		}
	}
	var buckets []roaming.RSSIBucket
	if st, ok := sc.stored[pairKey{mac, id}]; ok {
		if h, ok := sc.history[pairKey{mac, id}]; ok {
			buckets = h
		} else {
			buckets = []roaming.RSSIBucket{{TS: st.TS, AvgDBm: st.AvgDBm}}
		}
	}

	list, listed := sc.lists[roaming.Target{DeviceID: id, Iface: sg.iface}]
	fresh := sc.ran && sc.run != nil && sc.now.Sub(sc.runAt) <= neighbourListMaxAge
	// The list must be for the BSS the client is on now: an interface that
	// was given a different network since the cycle has a list for that one.
	sameBSS := listed && broadcasting && strings.EqualFold(list.BSSID, serving.bssid) && list.SSID == serving.ssid
	var candidates []roaming.Candidate
	var shown []StickyCandidate
	if fresh && sameBSS {
		for _, n := range list.Neighbours {
			out, c, ok := sc.candidate(n, list.SSID, serving.band, id, mac)
			shown = append(shown, out)
			if ok {
				candidates = append(candidates, c)
			}
		}
	}

	verdict := roaming.Judge(roaming.StickyInput{Now: sc.now.UnixMilli(), BucketMS: signalBucket.Milliseconds(),
		Buckets: buckets, ThresholdDBm: threshold, MinDwellMS: int64(sc.setting.DwellMin) * 60_000,
		NotBefore: notBefore, Candidates: candidates})
	v.State = verdict.State
	if verdict.LatestDBm != nil {
		latest, at := *verdict.LatestDBm, verdict.LatestAt
		v.Inputs.LatestDBm, v.Inputs.LatestAt = &latest, &at
	}
	if verdict.WeakSince != 0 {
		since := verdict.WeakSince
		v.Inputs.WeakSince = &since
		v.Inputs.DwellS = verdict.DwellMS / 1000
		v.Inputs.DwellCapped = len(buckets) > 1 && since < sc.lookback+signalBucket.Milliseconds()
	}
	// Judge's ruled-out marks go back onto the counted entries, in order.
	k := 0
	for i := range shown {
		if shown[i].Counted {
			shown[i].RuledOut = verdict.Candidates[k].RuledOut
			k++
		}
	}
	v.Inputs.Candidates = append(v.Inputs.Candidates, shown...)

	dwell := minutesText(int64(sc.setting.DwellMin) * 60)
	run := minutesText(v.Inputs.DwellS)
	if v.Inputs.DwellCapped {
		run = "at least " + run
	}
	switch verdict.State {
	case roaming.StickyNoReading:
		if n := len(buckets); n > 0 && buckets[n-1].TS+signalBucket.Milliseconds() > sc.now.UnixMilli() {
			v.Reason = "A stored reading of this client is dated later than the controller's clock now (was the clock set back?), so it is not judged."
			return v
		}
		v.Reason = "No complete stored signal bucket for this client's current stay is recent enough to judge. Buckets may begin up to fifteen minutes ago to allow for storage delay. " +
			"The signal is stored only while a screen is watching the access point; a gap is unknown, not weak."
		return v
	case roaming.StickyNotWeak:
		v.Reason = "Its latest stored signal is at or above the threshold."
		return v
	case roaming.StickyWeakShort:
		v.Reason = "Below the threshold for " + run + " of stored five-minute averages, less than the " + dwell + " the threshold asks for."
		return v
	}
	// Weak for long enough: whether it had somewhere to go needs a current list.
	switch {
	case !sc.ran:
		v.State = stickyNoNeighbourRun
		v.Reason = "Weak for " + run + ", but no 802.11k neighbour cycle has run since the controller started, so there is no list of where it could go."
	case sc.run == nil:
		v.State = stickyNoNeighbourRun
		v.Reason = "Weak for " + run + ", but the last 802.11k neighbour cycle failed (" + sc.runErr + "), so there is no list of where it could go."
	case !fresh:
		v.State = stickyNoNeighbourRun
		v.Reason = "Weak for " + run + ", but the last 802.11k neighbour cycle finished " + minutesText(int64(sc.now.Sub(sc.runAt)/time.Second)) +
			" ago, too long for its list to say which access points exist now."
	case !listed && sc.run.Note != "":
		v.State = stickyNoNeighbourRun
		v.Reason = "Weak for " + run + ", but there is no list of where it could go: " + sc.run.Note + "."
	case !listed:
		v.State = stickyBSSUnlisted
		v.Reason = "Weak for " + run + ", but the last 802.11k neighbour cycle did not read the network this client is on, so there is no list of where it could go."
	case !sameBSS:
		v.State = stickyBSSUnlisted
		v.Reason = "Weak for " + run + ", but this access point's interface broadcasts a different network than when the last 802.11k cycle listed its neighbours, so that list does not apply."
	case verdict.State == roaming.StickyNoAlternative && len(candidates) == 0:
		v.Reason = "Weak for " + run + ", but no other access point of " + list.SSID + " was verified to broadcast now, so no qualifying alternative was observed."
	case verdict.State == roaming.StickyNoAlternative:
		v.Reason = "Weak for " + run + ". Each other access point of " + list.SSID + " that could be checked last stored a reading of it below the threshold, from an earlier stay, so no qualifying alternative was observed."
	default:
		v.Reason = "Inferred sticky: below the threshold on " + sc.names[id] + " for " + run +
			" while the neighbour lists named another access point of " + list.SSID + " on the same band. Whether it would have heard the client better is not measured; a reading shown is from an earlier stay."
	}
	return v
}

// candidate checks one neighbour-list entry: it counts only as another
// access point of the client's network, on the client's band, that
// broadcast that BSSID at its latest poll, within its offline window, with no
// other AP claiming the same BSSID.
func (sc *signalContext) candidate(n NeighbourRef, ssid, band string, servingID int64, mac string) (StickyCandidate, roaming.Candidate, bool) {
	out := StickyCandidate{BSSID: n.BSSID, SSID: n.SSID, Iface: n.Iface}
	owner, now := sc.bss[strings.ToLower(n.BSSID)]
	if now {
		cid := owner.deviceID
		out.DeviceID, out.DeviceName, out.Iface = &cid, sc.names[cid], owner.iface
	} else if n.DeviceID != 0 {
		cid := n.DeviceID
		out.DeviceID, out.DeviceName = &cid, sc.names[cid]
	}
	silent, wasSeen := sc.silentSince[n.DeviceID]
	switch {
	case n.SSID != ssid:
		out.NotCountedWhy = "a different network"
	case !now && wasSeen:
		out.NotCountedWhy = "its access point has not answered a poll since " + time.Unix(silent, 0).UTC().Format("2 Jan 15:04 UTC") + ", so it is not known to broadcast now"
	case !now && sc.unread[n.DeviceID] != "":
		out.NotCountedWhy = sc.unread[n.DeviceID]
	case !now:
		out.NotCountedWhy = "no access point this controller polls broadcast this BSSID at a recent poll (removed, paused, offline, reconfigured or not managed here)"
	case sc.dupBSS[strings.ToLower(n.BSSID)]:
		out.NotCountedWhy = "more than one access point reported this BSSID, so which one it is is not known"
	case owner.ssid != ssid:
		out.NotCountedWhy = "this BSSID broadcasts a different network now"
	case owner.deviceID == servingID:
		out.NotCountedWhy = "another radio of the same access point, not another access point"
	case band == "" || owner.band == "":
		out.NotCountedWhy = "the band of this access point or of the client's is not known, so whether the client can use it is not known"
	case owner.band != band:
		out.NotCountedWhy = "another band (" + owner.band + ") than the one the client is on (" + band + "); whether the client supports it is not known"
	default:
		out.Counted = true
	}
	if !out.Counted {
		return out, roaming.Candidate{}, false
	}
	c := roaming.Candidate{BSSID: n.BSSID, SSID: n.SSID, DeviceID: owner.deviceID, Iface: owner.iface}
	if st, ok := sc.stored[pairKey{mac, owner.deviceID}]; ok {
		c.Reading = &roaming.Reading{DBm: st.AvgDBm, At: st.TS}
		dbm, at := st.AvgDBm, st.TS
		out.ReadingDBm, out.ReadingAt = &dbm, &at
	} else {
		out.ReadingWhy = "this access point stored no signal for the client in the last 24 hours"
	}
	return out, c, true
}

func minutesText(seconds int64) string {
	m := seconds / 60
	if m == 1 {
		return "1 minute"
	}
	if m < 120 || m%60 != 0 {
		return strconv.FormatInt(m, 10) + " minutes"
	}
	return strconv.FormatInt(m/60, 10) + " hours"
}

// handleSetStickyThreshold saves the owner's sticky-client threshold. The
// store audits the change with the write. rssi_dbm null turns detection off.
// A controller-side setting: nothing is sent to any router.
func (s *Server) handleSetStickyThreshold(w http.ResponseWriter, r *http.Request) {
	// rssi_dbm is required: an explicit null turns detection off, and a
	// client that left the field out must not do that by accident.
	var body struct {
		RSSIDBm  json.RawMessage `json:"rssi_dbm"`
		DwellMin *int            `json:"dwell_min"`
		Revision *int64          `json:"revision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	var rssi *int
	if body.RSSIDBm != nil && string(body.RSSIDBm) != "null" {
		var v int
		if err := json.Unmarshal(body.RSSIDBm, &v); err != nil {
			body.RSSIDBm = nil
		} else {
			rssi = &v
		}
	}
	if body.RSSIDBm == nil || body.DwellMin == nil || body.Revision == nil {
		writeErr(w, http.StatusBadRequest, "rssi_dbm, dwell_min and revision are required; rssi_dbm is a whole number, or null for off")
		return
	}
	if !store.ValidStickyClientSetting(rssi, *body.DwellMin) {
		writeErr(w, http.StatusBadRequest, "the threshold must be between -95 and -50 dBm, and the time below it between 5 and 240 minutes in steps of 5")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	saved, changed, err := s.Store.SetStickyClientSetting(r.Context(), accountActor(sess, r), *body.Revision, rssi, *body.DwellMin)
	switch {
	case errors.Is(err, store.ErrStickyClientSettingChanged):
		writeErr(w, http.StatusConflict, "the sticky-client threshold was changed since this form was opened; nothing was changed. Review the current threshold and try again")
		return
	case errors.Is(err, store.ErrAccountActorInactive) || errors.Is(err, store.ErrAccountActorForbidden):
		writeErr(w, http.StatusForbidden, "only an enabled owner can change the sticky-client threshold")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save the sticky-client threshold")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		stickySettingView
		Changed bool `json:"changed"`
	}{stickySettingOf(saved), changed})
}
