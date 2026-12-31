package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// deviceView is one row of the Devices list.
//
// LastSeen and Class are pointers because "never seen" and "class unknown" are
// real states that a zero would misreport — the first as the epoch, the second
// as a class the device may not be in.
type deviceView struct {
	ID                  int64    `json:"id"`
	MAC                 string   `json:"mac"`
	Name                string   `json:"name"`
	Host                string   `json:"host"`
	Role                string   `json:"role"`
	Functions           []string `json:"functions"`
	FunctionError       string   `json:"function_error,omitempty"`
	ManagementMode      string   `json:"management_mode"`
	ManagementModeError string   `json:"management_mode_error,omitempty"`
	Adopted             bool     `json:"adopted"`
	AdoptedAt           *int64   `json:"adopted_at"`
	Class               *string  `json:"class"`
	FWRelease           string   `json:"firmware"`
	LastSeen            *int64   `json:"last_seen"`
	PollState           string   `json:"poll_state"`
	// PausedAt is when an operator paused polling of this device, or null.
	PausedAt *int64 `json:"paused_at"`
	// SwitchPorts says whether this device has a Ports view and how its
	// ports are read: "dsa", "swconfig", or "unknown" when the probe could
	// not tell. Omitted when the device is not given the switch function or
	// the probe found no switch: such a device has no Ports tab.
	SwitchPorts string `json:"switch_ports,omitempty"`

	// Status is derived here rather than stored, so it cannot go stale: a device
	// is only "online" relative to the moment someone asks. "paused" is an
	// operator's choice, not an observation: nothing is asking the device, so
	// it is neither online nor offline.
	Status string `json:"status"`

	// Tier and Quiesced come from the live collector, not the database. They
	// describe what the controller is doing right now, which is what the
	// Management Overhead readout is for.
	Tier     string `json:"tier,omitempty"`
	Quiesced bool   `json:"quiesced,omitempty"`

	// Vitals is what this device's newest successful poll measured, held in
	// controller memory. Null means no poll has succeeded since the controller
	// started; it is never a block of zeros. It is not erased by a failed poll,
	// so AsOf, not its presence, says how old it is.
	Vitals *deviceVitals `json:"vitals"`
}

// DeviceVitals is the daemon's record of one successful poll. At is that
// poll's time. UptimeSeconds is nil when system.info gave no uptime, Load1 is
// nil when it gave no 1-minute load, MemPct is nil when the device reported no
// memory total, Clients is nil when the poll could not count associated
// stations, and RadioClients is nil when it could not attribute every one of
// them to a radio: all mean "could not ask", never 0. A later failed poll, an
// apply that changed the radios and a pause withdraw Clients and RadioClients,
// which describe now rather than that poll.
//
// CPU is that poll's CPU reading: a figure only when it was compared with
// the previous poll's reading, otherwise why there is none (settling after a
// first reading, a restart, a counter reset or a gap; unavailable when the
// read was refused, missing or unreadable). Never a 0 standing for "none".
//
// Temp is that poll's temperature: the hottest valid thermal zone, or why
// there is none (no sensor, a refused or failed read, no usable value, or
// the zones only just listed). Never a 0 standing for "none".
//
// RadioClientsUntil is when RadioClients stops being current: the earliest
// expiry of the inventory entries it rests on (Snapshot.RadioClientsUntil),
// the same deadline a client's band carries. Zero means it rests on none.
type DeviceVitals struct {
	At                time.Time
	UptimeSeconds     *int64
	Load1             *float64
	MemPct            *float64
	CPU               collector.CPUReading
	Temp              collector.TempReading
	Clients           *int
	RadioClients      []collector.RadioClients
	RadioClientsUntil time.Time
}

// deviceVitals is DeviceVitals on the wire.
type deviceVitals struct {
	AsOf    int64    `json:"as_of"` // unix seconds of the poll
	UptimeS *int64   `json:"uptime_s"`
	Load1   *float64 `json:"load1"`
	MemPct  *float64 `json:"mem_pct"`
	// CPUPct is present only when CPUState is "measured". CPUState is
	// "measured", "settling" or "unavailable", and CPUReason says why for
	// the last two. A poll that did not read CPU, and a controller that
	// predates CPU, send none of the three: the load average stands in.
	CPUPct    *float64 `json:"cpu_pct,omitempty"`
	CPUState  string   `json:"cpu_state,omitempty"`
	CPUReason string   `json:"cpu_reason,omitempty"`
	// TempC (°C) and TempSensor (the zone it came from) are present only
	// when TempState is "measured". TempState is "measured", "waiting" or
	// "unavailable", and TempReason says why for the last two. A poll that
	// did not read temperature, and a controller that predates it, send none.
	TempC      *float64 `json:"temp_c,omitempty"`
	TempSensor string   `json:"temp_sensor,omitempty"`
	TempState  string   `json:"temp_state,omitempty"`
	TempReason string   `json:"temp_reason,omitempty"`
	Clients    *int     `json:"clients"`
	// RadioClients is null when unknown and [] for a device with no BSS.
	RadioClients []radioClientsView `json:"radio_clients"`
}

// radioClientsView is one radio's station count, under its stable UCI key.
// Band is absent when it could not be established.
type radioClientsView struct {
	RadioKey string `json:"radio_key"`
	Band     string `json:"band,omitempty"`
	Clients  int    `json:"clients"`
}

const (
	defaultDeviceBaseline = time.Minute
	offlineSlack          = 30 * time.Second
	maxPollInterval       = 15 * time.Minute
)

// deviceOfflineAfter follows the full-poll schedule: two effective intervals
// plus slack. A configured or evidence-widened healthy target must not be
// labelled offline merely because the fixed 150-second default elapsed.
func (s *Server) deviceOfflineAfter(d *store.Device) time.Duration {
	interval := defaultDeviceBaseline
	configuredSeconds := max(0, min(d.PollInterval, int(maxPollInterval/time.Second)))
	if configured := time.Duration(configuredSeconds) * time.Second; configured > interval {
		interval = configured
	}
	if s.Fleet != nil {
		if overhead, ok := s.Fleet.Overhead(d.ID); ok {
			actual := overhead.Interval
			if actual <= 0 && overhead.IntervalSeconds > 0 {
				actual = time.Duration(overhead.IntervalSeconds * float64(time.Second))
			}
			if actual > interval {
				interval = actual
			}
		}
	}
	return 2*interval + offlineSlack
}

func (s *Server) viewDevice(d *store.Device, now time.Time) deviceView {
	functions := model.DeviceFunctionsOf(d.Functions, d.Role)
	role := functions.PrimaryRole()
	if d.Functions != nil && len(functions) == 0 {
		role = model.RoleOf(d.Role)
	}
	managementMode := string(d.EffectiveManagementMode())
	if managementMode == "" {
		managementMode = d.ManagementMode
	}
	v := deviceView{
		ID: d.ID, MAC: d.MAC, Name: d.Name, Host: d.Host,
		Role: string(role), Functions: functions.Strings(),
		FunctionError:  d.FunctionError,
		ManagementMode: managementMode, ManagementModeError: d.ManagementModeError,
		Adopted: d.Adopted(), AdoptedAt: d.AdoptedAt,
		FWRelease: d.FWRelease, LastSeen: d.LastSeen, PollState: d.PollState,
		PausedAt: d.PausedAt,
	}
	v.SwitchPorts = DeviceSwitchPorts(d)
	if d.Class != "" {
		c := d.Class
		v.Class = &c
	}
	switch {
	case !d.Adopted():
		v.Status = "pending"
	case d.Paused():
		v.Status = "paused"
	case d.LastSeen == nil:
		v.Status = "unknown" // adopted but never successfully polled
	case now.Sub(time.Unix(*d.LastSeen, 0)) > s.deviceOfflineAfter(d):
		v.Status = "offline"
		if s.awaitingFirstPoll(d) {
			v.Status = "unknown"
		}
	default:
		v.Status = "online"
	}
	if s.Fleet != nil {
		if tier, ok := s.Fleet.Tier(d.ID); ok {
			v.Tier = string(tier)
		}
		v.Quiesced = s.Fleet.Quiesced(d.ID)
		if vitals, ok := s.Fleet.Vitals(d.ID); ok {
			v.Vitals = &deviceVitals{AsOf: vitals.At.Unix(), UptimeS: vitals.UptimeSeconds,
				Load1: vitals.Load1, MemPct: vitals.MemPct, Clients: vitals.Clients,
				CPUState: string(vitals.CPU.State), CPUReason: vitals.CPU.Reason,
				TempState: string(vitals.Temp.State), TempReason: vitals.Temp.Reason}
			if pct, ok := vitals.CPU.Measured(); ok {
				v.Vitals.CPUPct = &pct
			}
			if c, ok := vitals.Temp.Measured(); ok {
				v.Vitals.TempC, v.Vitals.TempSensor = &c, vitals.Temp.Sensor
			}
			// A split whose radio mapping expired between polls is no longer
			// an answer: the next poll may find the interfaces moved.
			current := vitals.RadioClientsUntil.IsZero() || now.Before(vitals.RadioClientsUntil)
			if vitals.RadioClients != nil && current {
				v.Vitals.RadioClients = make([]radioClientsView, len(vitals.RadioClients))
				for i, r := range vitals.RadioClients {
					v.Vitals.RadioClients[i] = radioClientsView{RadioKey: r.Key, Band: r.Band, Clients: r.Clients}
				}
			}
		}
	}
	return v
}

// awaitingFirstPoll reports a poller registered after the device's last
// successful poll that has not attempted one yet: just resumed, or the
// controller just started. The old last-seen says nothing about now, so
// "offline" would be a guess, and an offline alert rule would hold that guess
// toward an incident. The first attempt, failed or not, ends it.
func (s *Server) awaitingFirstPoll(d *store.Device) bool {
	if s.Fleet == nil || d.LastSeen == nil {
		return false
	}
	o, ok := s.Fleet.Overhead(d.ID)
	return ok && o.Polls == 0 && o.Since > *d.LastSeen
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.Store.Devices(r.Context())
	if handleStoreErr(w, err, "devices") {
		return
	}
	now := s.now()
	wantStatus := r.URL.Query().Get("status")
	out := make([]deviceView, 0, len(devices))
	for _, d := range devices {
		v := s.viewDevice(d, now)
		if wantStatus != "" && v.Status != wantStatus {
			continue
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// deviceDetail is the device slide-over: the row, plus its capability record
// and the series it actually has.
type deviceDetail struct {
	deviceView
	Capabilities *capability.Registry `json:"capabilities"`

	// Interfaces and Radios list the series keys that exist for this device, so
	// a screen can offer a picker without guessing what was collected.
	Interfaces []string `json:"interfaces"`
	Radios     []string `json:"radios"`
	Stations   []string `json:"stations"`
	// WANInterface is the current kernel L3 device proven by the default-route
	// topology edge. Null means no current proof; clients must not guess from
	// the metric catalog.
	WANInterface *string `json:"wan_interface"`

	// Degraded is what the last poll could not read on this device, why, and what
	// each gap costs. Permanent ACL/driver limitations and failures of the latest
	// exchange are both retained so the UI can prescribe different responses.
	Degraded []degradation `json:"degraded,omitempty"`

	// Broadcasting is every BSS hostapd/interface inventory currently reports
	// enabled, including the ones oonfeeWRT does not manage. It is control-plane
	// state, not independent on-air scan evidence.
	//
	// The controller deliberately never touches config it did not write, so an
	// AP adopted with SSIDs already on it keeps broadcasting them — correctly,
	// and until now invisibly. Not showing them made the device screen answer
	// "what is this AP broadcasting?" with only half the truth, and the missing
	// half is the half nobody is administering.
	Broadcasting []broadcastView `json:"broadcasting,omitempty"`

	// BroadcastKnown separates "the last poll saw no BSS" from "no poll has
	// looked". Without it an empty list would claim the radios are silent.
	BroadcastKnown bool `json:"broadcast_known"`

	// OwnedSections are the UCI sections this controller wrote and would revert
	// on un-adopt, named rather than counted.
	//
	// Un-adopt is the most destructive thing the controller does — it is not
	// rollback-armed, unlike an apply — and it told the operator a NUMBER, and
	// only afterwards. The safer operation had a full preview and a
	// confirmation; this one had neither.
	OwnedSections      []string `json:"owned_sections,omitempty"`
	OwnedSectionsKnown bool     `json:"owned_sections_known"`
}

// Provenance is who wrote the UCI section behind one BSS.
//
// Three states, because the second and third are different facts and only one
// of them is a defect.
type Provenance string

const (
	// ProvOurs means the interface came from a section in owned_sections: this
	// controller wrote it, and un-adopt can put it back.
	ProvOurs Provenance = "ours"
	// ProvForeign means a section this controller did not write. Nobody is
	// administering it from here.
	ProvForeign Provenance = "foreign"
	// ProvUnknown means the device did not say which section created this
	// interface, or no poll has read the interface list. NOT foreign: a check
	// that could not run must not return a verdict, and calling an operator's
	// own SSID foreign because we failed to ask is the worse error.
	ProvUnknown Provenance = "unknown"
)

// broadcastView is one BSS on the air.
type broadcastView struct {
	SSID  string `json:"ssid"`
	Iface string `json:"iface"`
	BSSID string `json:"bssid,omitempty"`
	// Section is the wifi-iface that created this interface, when the device
	// said. Shown because it is what an operator needs to act on it.
	Section string `json:"section,omitempty"`
	// Brief is what it would take to bring a foreign SSID under management,
	// and what that would cost. Present only for foreign sections, because it
	// is the only case where the question arises.
	Brief *foreignSection `json:"brief,omitempty"`

	// Origin is decided from the SECTION, not from the SSID.
	//
	// It was decided by SSID for exactly one hour, and that was wrong in a way
	// worth recording: creating a site WLAN with the same name as a foreign
	// SSID flipped the still-foreign, still-broadcasting BSS to "managed" and
	// took its warning away — while the controller still did not own the
	// section and still could not change or remove it. A correct value under
	// the wrong question.
	Origin Provenance `json:"origin"`
}

// degradation is one call the poll could not use, with the consequence spelled
// out rather than left as an object and method name.
type degradation struct {
	Call  string `json:"call"`
	Err   string `json:"error"`
	Cause string `json:"cause"`
	// Status is present only when the device returned a ubus result code. An ACL
	// denial at the JSON-RPC layer and a local decode failure have no ubus status,
	// and inventing OK for either would reverse what happened.
	Status *degradationStatus `json:"status,omitempty"`
	// Permanent says retrying the same exchange cannot help. Cause still decides
	// whether that is a device limitation or, for example, a controller-side
	// protocol failure.
	Permanent bool   `json:"permanent"`
	Costs     string `json:"costs,omitempty"`
}

type degradationStatus struct {
	Code int    `json:"code"`
	Name string `json:"name"`
}

// degradationCost explains what a missing call takes away.
//
// Only for the ones whose consequence is not obvious from the call name. The
// point of the field is that "luci-rpc.getWirelessDevices: Permission denied"
// tells an operator nothing about what they lost.
func degradationCost(object, method string) string {
	switch object + "." + method {
	case "luci-rpc.getWirelessDevices":
		return "the poll cannot tell a mesh point from an access point, so a " +
			"mesh backhaul's peers are counted as clients"
	case "luci-rpc.getHostHints", "luci-rpc.getDHCPLeases":
		return "the client inventory is incomplete: hosts this device can see " +
			"will not appear in the client list"
	case "network.interface.dump":
		return "clients cannot be scoped, so the list cannot separate this " +
			"network's devices from neighbours on the uplink"
	case "iwinfo.survey":
		return "channel utilization is unavailable for this radio"
	case "iwinfo.assoclist":
		return "signal and rate are unavailable for clients on this radio"
	}
	return ""
}

func (s *Server) handleDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	d, err := s.deviceByID(r, id)
	if handleStoreErr(w, err, "device") {
		return
	}

	detail := deviceDetail{deviceView: s.viewDevice(d, s.now())}
	if s.Fleet != nil {
		if degs, ok := s.Fleet.Degraded(id); ok {
			for _, g := range degs {
				cause := string(g.Cause)
				if cause == "" {
					cause = "unknown"
				}
				call := g.Object + "." + g.Method
				if g.Target != "" {
					call += " " + g.Target
				}
				out := degradation{
					Call:      call,
					Err:       g.Err,
					Cause:     cause,
					Permanent: g.Permanent,
					Costs:     degradationCost(g.Object, g.Method),
				}
				if g.Status != 0 {
					out.Status = &degradationStatus{Code: int(g.Status), Name: g.Status.String()}
				}
				detail.Degraded = append(detail.Degraded, out)
			}
		}
	}
	if d.CapsJSON != "" && d.CapsJSON != "{}" {
		var caps capability.Registry
		if err := json.Unmarshal([]byte(d.CapsJSON), &caps); err == nil {
			detail.Capabilities = &caps
		} else {
			// A capability record that will not parse must not be reported as
			// "no capabilities" — that is the difference between a device that
			// cannot do something and one we failed to ask about.
			s.Log.Error("device has an unreadable capability record",
				"device", d.MAC, "err", err)
		}
	}
	ctx := r.Context()
	if owned, err := s.Store.OwnedSections(ctx, id); err == nil {
		detail.OwnedSectionsKnown = true
		for _, o := range owned {
			detail.OwnedSections = append(detail.OwnedSections, o.Config+"."+o.Section)
		}
		sort.Strings(detail.OwnedSections)
	} else {
		// Keep OwnedSectionsKnown false. An omitted list alone is ambiguous in
		// JSON: it can mean either "known empty" or "could not read". Un-adopt
		// must never turn the latter into a reassuring destructive preview.
		s.Log.Warn("could not list owned sections for the device detail",
			"device", id, "err", err)
	}
	if s.Fleet != nil {
		if aps, ok := s.Fleet.Broadcasting(id); ok {
			detail.BroadcastKnown = true
			// Provenance comes from the UCI section, joined against what we
			// recorded writing. sectionsKnown is the three-state: without it,
			// a device whose ACL refuses getWirelessDevices would have every
			// BSS called foreign, including ours.
			sections, sectionsKnown := s.Fleet.IfaceSections(id)
			ours := map[string]bool{}
			if owned, err := s.Store.OwnedSections(ctx, id); err == nil {
				for _, o := range owned {
					if o.Config == "wireless" {
						ours[o.Section] = true
					}
				}
			} else {
				// Could not read our own claims, so nothing can be called ours
				// without guessing. Everything reports unknown.
				sectionsKnown = false
				s.Log.Debug("could not read ownership claims", "device", id, "err", err)
			}
			modes, modesKnown := s.Fleet.IfaceModes(id)
			notes, notesErr := s.Store.ForeignNotes(ctx, id)
			if notesErr != nil {
				// An unreadable ledger is not an empty one. Rendering it as
				// "nobody has decided about this" invites a second decision
				// about a section somebody already settled.
				s.Log.Warn("could not read recorded decisions about foreign SSIDs",
					"device", id, "err", notesErr)
			}
			elsewhere, elsewhereKnown := s.wouldAlsoBroadcast(ctx, id)
			for _, ap := range aps {
				if ap.SSID == "" {
					continue
				}
				v := broadcastView{SSID: ap.SSID, Iface: ap.Iface, BSSID: ap.BSSID,
					Origin: ProvUnknown}
				if sectionsKnown {
					if sec, ok := sections[ap.Iface]; ok {
						v.Section = sec
						if ours[sec] {
							v.Origin = ProvOurs
						} else {
							v.Origin = ProvForeign
						}
					}
				}
				if v.Origin == ProvForeign {
					brief := buildBrief(v, modes[ap.Iface], modesKnown,
						elsewhere, elsewhereKnown)
					if n, ok := notes[v.Section]; ok {
						brief.Note, brief.DecidedBy, brief.DecidedAt = n.Note, n.DecidedBy, n.DecidedAt
					}
					v.Brief = &brief
				}
				detail.Broadcasting = append(detail.Broadcasting, v)
			}
			sort.Slice(detail.Broadcasting, func(i, j int) bool {
				if detail.Broadcasting[i].SSID != detail.Broadcasting[j].SSID {
					return detail.Broadcasting[i].SSID < detail.Broadcasting[j].SSID
				}
				return detail.Broadcasting[i].Iface < detail.Broadcasting[j].Iface
			})
		}
	}
	detail.Interfaces, err = s.Store.SeriesKeys(ctx, id, string(telemetry.KindIfaceRx))
	if handleStoreErr(w, err, "interface series") {
		return
	}
	detail.Radios, err = s.Store.SeriesKeys(ctx, id, string(telemetry.KindChanBusy))
	if handleStoreErr(w, err, "radio series") {
		return
	}
	detail.Stations, err = s.Store.SeriesKeys(ctx, id, string(telemetry.KindStaRSSI))
	if handleStoreErr(w, err, "station series") {
		return
	}
	if wan := s.provenWANInterface(ctx, d, s.now()); wan != "" {
		detail.WANInterface = &wan
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) deviceByID(r *http.Request, id int64) (*store.Device, error) {
	return s.Store.DeviceByID(r.Context(), id)
}

// handleDeviceSeries lists what a device has recorded, which is the honest
// answer to "what can I chart" — it reflects what was collected rather than
// what the code can in principle produce.
func (s *Server) handleDeviceSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	kinds := []telemetry.Kind{
		telemetry.KindLoad1, telemetry.KindMemUsed, telemetry.KindMemPct, telemetry.KindCPUPct, telemetry.KindTempC,
		telemetry.KindIfaceRx, telemetry.KindIfaceTx,
		telemetry.KindAPClients, telemetry.KindDeviceClients, telemetry.KindAPAirtime, telemetry.KindChanBusy,
		telemetry.KindStaRSSI, telemetry.KindStaRx, telemetry.KindStaTx,
		telemetry.KindStaRetryDelta, telemetry.KindStaTXFailDelta,
		telemetry.KindStaExperienceWiFiV1,
		telemetry.KindRadioUtilization, telemetry.KindRadioInterference,
		telemetry.KindRadioRXAirtime, telemetry.KindRadioTXAirtime,
		telemetry.KindRadioNoise, telemetry.KindRadioRetryDelta,
		telemetry.KindRadioTXFailDelta, telemetry.KindRadioSignalAvg, telemetry.KindRadioClients,
		telemetry.KindSiteWANLatency, telemetry.KindSiteWANLoss, telemetry.KindSiteWANUp,
		telemetry.KindPollAnswered, telemetry.KindPollRoundTrip,
		telemetry.KindPortCarrier, telemetry.KindPortRxErrors, telemetry.KindPortTxErrors, telemetry.KindPortSpeed,
		telemetry.KindWGPeerRx, telemetry.KindWGPeerTx,
	}
	out := map[string][]string{}
	for _, k := range kinds {
		keys, err := s.Store.SeriesKeys(r.Context(), id, string(k))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "could not list series")
			return
		}
		if len(keys) > 0 {
			out[string(k)] = keys
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": out})
}

// handleStats serves one series over a time range.
//
// The resolution is chosen by the store from the range, not requested by the
// caller: asking for 5-minute points across a year returns 105,000 points that
// the client will immediately throw away, and beyond 14 days the 5-minute table
// cannot answer completely anyway. The response says which resolution it used.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !knownKind(kind) {
		writeErr(w, http.StatusBadRequest, "unknown series kind")
		return
	}
	deviceID, err := strconv.ParseInt(r.URL.Query().Get("device_id"), 10, 64)
	if err != nil || deviceID <= 0 {
		writeErr(w, http.StatusBadRequest, "device_id is required")
		return
	}
	now := s.now()
	from := queryTime(r, "from", now.Add(-6*time.Hour))
	to := queryTime(r, "to", now)
	if !to.After(from) {
		writeErr(w, http.StatusBadRequest, "to must be after from")
		return
	}
	if to.Sub(from) > 400*24*time.Hour {
		writeErr(w, http.StatusBadRequest, "range exceeds the retention window")
		return
	}

	// resolution=1h asks for hourly points over a range that would otherwise get
	// 5-minute ones; any other value leaves the choice to the range.
	series, err := s.Store.QuerySeries(r.Context(), deviceID, kind,
		r.URL.Query().Get("key"), from, to, r.URL.Query().Get("resolution") == "1h")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the series")
		return
	}
	writeJSON(w, http.StatusOK, series)
}

func knownKind(k string) bool {
	switch telemetry.Kind(k) {
	case telemetry.KindLoad1, telemetry.KindMemUsed, telemetry.KindMemPct, telemetry.KindCPUPct, telemetry.KindTempC,
		telemetry.KindIfaceRx, telemetry.KindIfaceTx,
		telemetry.KindAPClients, telemetry.KindDeviceClients, telemetry.KindAPAirtime, telemetry.KindChanBusy,
		telemetry.KindStaRSSI, telemetry.KindStaRx, telemetry.KindStaTx,
		telemetry.KindStaRetry, telemetry.KindStaRetryDelta,
		telemetry.KindStaTXFailDelta, telemetry.KindStaExperienceWiFiV1,
		telemetry.KindRadioUtilization, telemetry.KindRadioInterference,
		telemetry.KindRadioRXAirtime, telemetry.KindRadioTXAirtime,
		telemetry.KindRadioNoise, telemetry.KindRadioRetryDelta,
		telemetry.KindRadioTXFailDelta, telemetry.KindRadioSignalAvg, telemetry.KindRadioClients,
		telemetry.KindSiteWANLatency, telemetry.KindSiteWANLoss,
		telemetry.KindSiteWANUp, telemetry.KindPollAnswered, telemetry.KindPollRoundTrip,
		telemetry.KindPortCarrier, telemetry.KindPortRxErrors, telemetry.KindPortTxErrors, telemetry.KindPortSpeed,
		telemetry.KindWGPeerRx, telemetry.KindWGPeerTx:
		return true
	}
	return false
}

// handleFocus raises a device to the focused poll rate for a bounded time.
//
// Bounded, and released by a timer rather than by a matching call. A caller that
// goes away does not get to run cleanup code, so a focus held until an explicit
// release would leak — and a leaked focus means a router polled every five
// seconds forever because somebody closed a laptop lid.
//
// The UI does NOT use this: it subscribes on the live channel, where the
// connection's lifetime is the focus's lifetime and the release is exact. This
// stays for clients that cannot hold a WebSocket — a script, a probe, a curl —
// where a lease is the only honest option.
func (s *Server) handleFocus(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if s.Fleet == nil {
		writeErr(w, http.StatusServiceUnavailable, "the collector is not running")
		return
	}
	if _, err := s.deviceByID(r, id); handleStoreErr(w, err, "device") {
		return
	}
	seconds := queryInt(r, "seconds", 30, 5, 300)
	release := s.Fleet.Focus(id)
	time.AfterFunc(time.Duration(seconds)*time.Second, release)
	writeJSON(w, http.StatusOK, map[string]any{
		"focused_for_seconds": seconds,
	})
}

// handleOverhead reports what the controller costs one device.
//
// DEVICE-BUDGET §7 asks for this to be shown, not merely measured. The numbers
// are the ones the budget is actually written in — requests per minute and the
// interval currently in force — rather than the configured interval, which
// would understate a device we have deliberately backed off from.
func (s *Server) handleOverhead(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if _, err := s.deviceByID(r, id); handleStoreErr(w, err, "device") {
		return
	}
	if s.Fleet == nil {
		writeErr(w, http.StatusServiceUnavailable, "the collector is not running")
		return
	}
	o, ok := s.Fleet.Overhead(id)
	if !ok {
		// Adopted but not polled: an honest "nothing yet", not zero cost.
		writeErr(w, http.StatusNotFound, "this device is not being polled")
		return
	}
	dev, err := s.deviceByID(r, id)
	if handleStoreErr(w, err, "device") {
		return
	}
	pollInterval := max(0, min(dev.PollInterval, int(maxPollInterval/time.Second)))
	installs, err := s.Store.CapabilityInstalls(r.Context(), id)
	if handleStoreErr(w, err, "device capabilities") {
		return
	}
	packages := []string{}
	packageNote := "the controller has not installed a package on this router"
	for _, install := range installs {
		packages = append(packages, install.AddedPackages...)
		if install.State == "error" {
			packageNote = "a capability package action needs review; use the device capability panel before un-adopting"
		} else if len(install.AddedPackages) == 0 {
			packageNote = "the controller changed a pre-existing capability service but installed no package"
		} else {
			packageNote = "packages added by an explicitly authorized controller capability installation; removal uses its durable rollback record"
		}
	}
	slices.Sort(packages)
	packages = slices.Compact(packages)
	writeJSON(w, http.StatusOK, map[string]any{
		"overhead": o,
		// DEVICE-BUDGET §7's remaining two fields.
		//
		// Packages is empty and will stay empty until something installs one.
		// It is reported rather than omitted because "we installed nothing on
		// your router" is the claim ARCHITECTURE §0 makes, and a field that
		// only appears once it is non-empty cannot be used to check it.
		"packages":        packages,
		"packages_note":   packageNote,
		"poll_interval_s": pollInterval,
		"poll_interval_note": "0 uses the controller default. An override can " +
			"only make polling less frequent — a per-device knob that could " +
			"raise the rate would turn the budget into a suggestion. Full-state " +
			"polls are capped at 15 minutes; lightweight router-log coverage " +
			"continues once a minute",
	})
}

// handlePollInterval loosens (never tightens) one device's poll rate.
func (s *Server) handlePollInterval(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	dev, err := s.deviceByID(r, id)
	if handleStoreErr(w, err, "device") {
		return
	}
	var req struct {
		Seconds int `json:"seconds"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Seconds < 0 || req.Seconds > int(maxPollInterval/time.Second) {
		writeErr(w, http.StatusBadRequest,
			"the poll interval must be between 0 (controller default) and 900 seconds")
		return
	}
	if err := s.Store.SetPollInterval(r.Context(), id, req.Seconds); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Re-register so the change takes effect without a restart.
	if s.Retrack != nil {
		s.Retrack(id)
	}
	devID := id
	_ = s.Store.LogEvent(r.Context(), store.Event{
		DeviceID: &devID, Category: "audit", Severity: "info",
		Event:  "device.poll_interval_set",
		Detail: map[string]any{"seconds": req.Seconds, "mac": dev.MAC},
	})
	writeJSON(w, http.StatusOK, map[string]any{"poll_interval_s": req.Seconds})
}

// handlePause pauses or resumes polling of one device, beside the poll
// interval it suspends.
//
// Nothing is sent to the router. The row keeps its record, configuration and
// history; the collector simply holds no poller for it until it is resumed,
// and the flag is persisted so a restart does not quietly resume it. Only an
// adopted device can be paused: a pending one is not polled to begin with.
// Repeating the current state is a no-op that writes no audit event.
func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	dev, err := s.deviceByID(r, id)
	if handleStoreErr(w, err, "device") {
		return
	}
	var req struct {
		Paused *bool `json:"paused"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Paused == nil {
		writeErr(w, http.StatusBadRequest, `say "paused": true to pause polling or false to resume it`)
		return
	}
	if *req.Paused && !dev.Adopted() {
		writeErr(w, http.StatusConflict,
			"only an adopted device can be paused; a device that is not adopted is not polled")
		return
	}
	var at *int64
	if *req.Paused {
		now := s.now().Unix()
		at = &now
	}
	release := func() {}
	if *req.Paused && s.HoldForPause != nil {
		release = s.HoldForPause(id)
	}
	changed, err := s.Store.SetDevicePaused(r.Context(), id, at)
	release()
	if handleStoreErr(w, err, "device") {
		return
	}
	// Take a paused device out before anything re-reads the row: Retrack
	// needs a store read, and one that fails must not leave it polled.
	if *req.Paused && s.Park != nil {
		s.Park(id)
	}
	if changed && s.Hub != nil {
		// Other sessions' inventories still show the last poll's figures as
		// current; tell them to re-read the list.
		s.Hub.Broadcast(map[string]any{"type": "fleet.changed", "device_id": id})
	}
	// Re-register whether or not this request changed the row: the daemon reads
	// the stored pause, so this also repairs a poller left by a lost race.
	if s.Retrack != nil {
		s.Retrack(id)
	}
	fresh, err := s.deviceByID(r, id)
	if handleStoreErr(w, err, "device") {
		return
	}
	if changed {
		event := "device.resumed"
		if *req.Paused {
			event = "device.paused"
		}
		devID := id
		_ = s.Store.LogEvent(r.Context(), store.Event{
			DeviceID: &devID, Category: "audit", Severity: "info", Event: event,
			Detail: map[string]any{"mac": dev.MAC, "name": dev.Name},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"paused_at": fresh.PausedAt, "changed": changed})
}

// handleRename changes a device's display name.
//
// The default comes from the device's own model string at adoption, which is
// what an operator recognises when looking at a shelf of routers — "TP-Link
// Archer C6 v2" beats "ap-192-168-1-2". But two of the same model in one site
// are then indistinguishable, so the name has to be editable.
//
// An empty name restores that default rather than being refused, which is the
// useful reading of clearing the field: the model from the capability record,
// then the MAC. Exactly adoption's own fallback chain, so renaming to nothing
// puts back what adoption would have chosen.
func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	if !s.lockSiteMutation(w, r) {
		return
	}
	defer s.siteMu.Unlock()
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	dev, err := s.deviceByID(r, id)
	if handleStoreErr(w, err, "device") {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	// The limit applies to what the OPERATOR typed, and only to that.
	//
	// It used to be checked after the fallbacks, which put it on a string the
	// caller did not supply: a device whose board model ran past the limit
	// could never have its name cleared, and the refusal cited a length the
	// request did not have. The fallback is machine-derived and there is
	// nothing to argue with, so it is trimmed rather than rejected — an
	// unusable name is a worse answer than a shortened one.
	const maxName = 120
	name := strings.TrimSpace(req.Name)
	if len(name) > maxName {
		writeErr(w, http.StatusBadRequest,
			"a device name must be 120 characters or fewer")
		return
	}
	if name == "" {
		name = truncate(deviceModel(dev), maxName)
	}
	if name == "" {
		name = truncate(dev.MAC, maxName)
	}
	if err := s.Store.SetName(r.Context(), id, name); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	devID := id
	_ = s.Store.LogEvent(r.Context(), store.Event{
		DeviceID: &devID, Category: "audit", Severity: "info",
		Event:  "device.renamed",
		Detail: map[string]any{"from": dev.Name, "to": name, "mac": dev.MAC},
	})
	writeJSON(w, http.StatusOK, map[string]any{"name": name})
}

// truncate bounds a machine-derived name, cutting on a rune boundary so a
// multi-byte character cannot be split into something unprintable.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	r := []rune(s)
	for len(string(r)) > max {
		r = r[:len(r)-1]
	}
	return strings.TrimSpace(string(r))
}

// deviceModel digs the board model out of the stored capability record, which
// is where adoption got the default name from in the first place.
func deviceModel(dev *store.Device) string {
	var caps struct {
		Board struct {
			Model string `json:"Model"`
		} `json:"Board"`
	}
	if err := json.Unmarshal([]byte(dev.CapsJSON), &caps); err != nil {
		return ""
	}
	return strings.TrimSpace(caps.Board.Model)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 100, 1, 1000)
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if !sessionHasRole(r.Context(), store.RoleAdmin) && scope != "general" {
		writeErr(w, http.StatusForbidden,
			"audit events require an administrator account; select scope=general")
		return
	}
	if scope != "" || r.URL.Query().Has("before_ts") || r.URL.Query().Has("before_id") {
		s.handleEventsKeyset(w, r, scope, limit)
		return
	}
	offset := queryInt(r, "offset", 0, 0, 1<<30)
	category := r.URL.Query().Get("category")
	severity := r.URL.Query().Get("severity")

	// Filters go to the database, not to the page it returned. Filtering
	// afterwards selects from the newest N events overall rather than the
	// newest N matching, so a view filtered to "error" can come back empty
	// while errors exist.
	events, err := s.Store.QueryEventsPage(r.Context(), category, severity, limit, offset)
	if handleStoreErr(w, err, "events") {
		return
	}
	if events == nil {
		events = []store.Event{}
	}

	// The filter counts and the total come from an aggregate over the whole
	// table, per UI-SPEC §5. Counting the returned page instead would report "3
	// errors" from a page of 100 while the table holds three hundred — and
	// report it in exactly the same typeface as a true number.
	cats, sevs, total, err := s.Store.EventFacets(r.Context(), category, severity)
	if handleStoreErr(w, err, "events") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events": events,
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"facets": map[string]any{"category": cats, "severity": sevs},
	})
}

func (s *Server) handleEventsKeyset(w http.ResponseWriter, r *http.Request, scope string, limit int) {
	if scope != "general" && scope != "audit" {
		writeErr(w, http.StatusBadRequest, "scope must be general or audit")
		return
	}
	var before *store.EventCursor
	beforeTS, hasTS := r.URL.Query()["before_ts"]
	beforeID, hasID := r.URL.Query()["before_id"]
	if hasTS != hasID || (hasTS && (len(beforeTS) != 1 || len(beforeID) != 1)) {
		writeErr(w, http.StatusBadRequest, "before_ts and before_id must be supplied together")
		return
	}
	if hasTS {
		ts, tsErr := strconv.ParseInt(beforeTS[0], 10, 64)
		id, idErr := strconv.ParseInt(beforeID[0], 10, 64)
		if tsErr != nil || idErr != nil || ts < 0 || id <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid event cursor")
			return
		}
		before = &store.EventCursor{TS: ts, ID: id}
	}
	query := store.EventQuery{
		Scope: scope, Category: r.URL.Query().Get("category"),
		Severity: r.URL.Query().Get("severity"), Before: before, Limit: limit + 1,
	}
	events, err := s.Store.QueryEventsKeyset(r.Context(), query)
	if handleStoreErr(w, err, "events") {
		return
	}
	var next *store.EventCursor
	if len(events) > limit {
		events = events[:limit]
		last := events[len(events)-1]
		next = &store.EventCursor{TS: last.TS, ID: last.ID}
	}
	if events == nil {
		events = []store.Event{}
	}
	cats, sevs, total, err := s.Store.EventFacetsScoped(r.Context(), query)
	if handleStoreErr(w, err, "events") {
		return
	}
	coverage, err := s.eventCoverage(r.Context(), scope)
	if handleStoreErr(w, err, "event coverage") {
		return
	}
	generatedAt := s.now()
	conditions := []store.IPv6RAConditionStatus{}
	if scope == "general" {
		conditions, err = s.Store.IPv6RAConditionStatuses(r.Context(),
			store.IPv6RAConditionWindows{
				Now: generatedAt, CursorFreshFor: routerLogCoverageStaleAfter,
				RecentFor: ipv6RAConditionRecentFor, QuietFor: ipv6RAConditionQuietFor,
			})
		if handleStoreErr(w, err, "event conditions") {
			return
		}
	}
	routerClocks := []collector.RouterClock{}
	if scope == "general" {
		if source, ok := s.Fleet.(interface {
			RouterClocks() []collector.RouterClock
		}); ok {
			routerClocks = source.RouterClocks()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events": events, "total": total, "limit": limit, "scope": scope,
		"next_before":   next,
		"facets":        map[string]any{"category": cats, "severity": sevs},
		"coverage":      coverage,
		"conditions":    conditions,
		"router_clocks": routerClocks,
		"generated_at":  generatedAt.UnixMilli(),
	})
}

const routerLogCoverageStaleAfter = 3 * time.Minute
const routerLogCoverageWindow = 24 * time.Hour
const ipv6RAConditionRecentFor = 10 * time.Minute
const ipv6RAConditionQuietFor = 15 * time.Minute

type eventCoverage struct {
	Complete        bool     `json:"complete"`
	ExpectedDevices int      `json:"expected_devices"`
	ObservedDevices int      `json:"observed_devices"`
	Gaps            []string `json:"gaps"`
}

func (s *Server) eventCoverage(ctx context.Context, scope string) (eventCoverage, error) {
	coverage := eventCoverage{Complete: true, Gaps: []string{}}
	if scope != "general" {
		return coverage, nil
	}
	devices, err := s.Store.Devices(ctx)
	if err != nil {
		return eventCoverage{}, err
	}
	cursors, err := s.Store.IngestCursorsBySource(ctx, "openwrt-logd")
	if err != nil {
		return eventCoverage{}, err
	}
	byDevice := make(map[int64]store.IngestCursor, len(cursors))
	for _, cursor := range cursors {
		byDevice[cursor.DeviceID] = cursor
	}
	now := s.now().UnixMilli()
	gapCutoff := now - routerLogCoverageWindow.Milliseconds()
	for _, device := range devices {
		if !device.Adopted() {
			continue
		}
		coverage.ExpectedDevices++
		cursor, ok := byDevice[device.ID]
		if !ok {
			coverage.Complete = false
			coverage.Gaps = append(coverage.Gaps,
				"router log coverage has not been observed on "+deviceDisplayName(device))
			continue
		}
		coverage.ObservedDevices++
		if now-cursor.UpdatedAt > routerLogCoverageStaleAfter.Milliseconds() {
			coverage.Complete = false
			coverage.Gaps = append(coverage.Gaps,
				"router log coverage is stale on "+deviceDisplayName(device))
		}
		if cursor.ContinuityGapAt >= gapCutoff {
			coverage.Complete = false
			coverage.Gaps = append(coverage.Gaps,
				"router log continuity has a retained gap on "+deviceDisplayName(device))
		}
	}
	return coverage, nil
}

func (s *Server) handleEventDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	event, err := s.Store.EventByID(r.Context(), id)
	if handleStoreErr(w, err, "event") {
		return
	}
	if event.Category == "audit" && !sessionHasRole(r.Context(), store.RoleAdmin) {
		writeErr(w, http.StatusForbidden, "audit events require an administrator account")
		return
	}
	writeJSON(w, http.StatusOK, event)
}

// dashboard is the fleet summary: counts a human reads at a glance, plus what
// the controller is costing the devices.
type dashboard struct {
	Devices deviceCounts `json:"devices"`

	clientCounts
	GatewayUplinks []dashboardGatewayUplink `json:"gateway_uplinks"`
	WAN            dashboardWAN             `json:"wan"`
	AccessPoints   []dashboardAccessPoint   `json:"access_points"`

	Focused  int           `json:"focused_devices"`
	Quiesced int           `json:"quiesced_devices"`
	Events   []store.Event `json:"recent_events"`
	Alerts   []store.Event `json:"recent_alert_events"`
	Series   int           `json:"series_count"`
}

type dashboardGatewayUplink struct {
	DeviceID            int64  `json:"device_id"`
	Name                string `json:"name"`
	State               string `json:"state"` // up, missing, or unknown
	ManagementMode      string `json:"management_mode,omitempty"`
	ManagementModeError string `json:"management_mode_error,omitempty"`
	FunctionError       string `json:"function_error,omitempty"`

	// routeInterface is the proven default-route interface, set only when State
	// is "up".
	routeInterface string
}

const (
	dashboardWANTarget    = "1.1.1.1"
	dashboardWANWindow    = 6 * time.Hour
	dashboardWANBucketMS  = int64(telemetry.DefaultWindow / time.Millisecond)
	dashboardWANFreshness = 2 * telemetry.DefaultWindow
)

// dashboardWAN is a bounded, durable view of the one routing gateway selected
// by the server. Route evidence chooses the logical WAN interface; durable
// interface-series inventory must independently confirm the telemetry key.
// They are kept separate so an absent mapping can never become a guessed key.
type dashboardWAN struct {
	Target     string               `json:"target"`
	Probe      string               `json:"probe"`
	Freshness  string               `json:"freshness"`
	AsOf       *int64               `json:"as_of"`
	Gateway    *dashboardWANGateway `json:"gateway"`
	Resolution string               `json:"resolution"`
	BucketMS   int64                `json:"bucket_ms"`
	From       int64                `json:"from"`
	To         int64                `json:"to"`
	Metrics    dashboardWANMetrics  `json:"metrics"`
}

type dashboardWANGateway struct {
	DeviceID       int64   `json:"device_id"`
	Name           string  `json:"name"`
	RouteInterface string  `json:"route_interface"`
	SeriesKey      *string `json:"series_key"`
	lastSeen       int64
}

type dashboardWANMetrics struct {
	Download  dashboardMetric `json:"download_bps"`
	Upload    dashboardMetric `json:"upload_bps"`
	Latency   dashboardMetric `json:"latency_ms"`
	Loss      dashboardMetric `json:"loss_pct"`
	Reachable dashboardMetric `json:"reachable"`
}

type dashboardMetric struct {
	Kind    string           `json:"kind"`
	Unit    string           `json:"unit"`
	Meaning string           `json:"meaning"`
	Status  string           `json:"status"`
	Value   *float64         `json:"value"`
	AsOf    *int64           `json:"as_of"`
	Points  []dashboardPoint `json:"points"`
}

type dashboardPoint struct {
	TS    int64    `json:"ts"`
	Value *float64 `json:"value"`
}

// dashboardAccessPoint is one adopted access point. Name and Status are the
// device list's own values for the device. WiFiQuality is the same reading
// GET /api/v1/wifi-quality serves.
type dashboardAccessPoint struct {
	DeviceID    int64           `json:"device_id"`
	Name        string          `json:"name"`
	Status      string          `json:"status"`
	Clients     dashboardMetric `json:"clients"`
	AirtimePct  dashboardMetric `json:"airtime_pct"`
	WiFiQuality wifiQualityAP   `json:"wifi_quality"`
}

// deviceCounts is the Devices list's status column, counted.
type deviceCounts struct {
	Total   int `json:"total"`
	Online  int `json:"online"`
	Offline int `json:"offline"`
	Pending int `json:"pending"`
	Paused  int `json:"paused"`
	Unknown int `json:"unknown"`
}

// clientCounts are the dashboard's client figures. The assistant endpoint
// serves the same numbers (mcpControllerSummary), so both read them here.
type clientCounts struct {
	// WirelessClients is the number of online, local Client Devices rows whose
	// current hostapd state or recent station telemetry says "wireless". The
	// dashboard uses the grid's own database filter, including its live MAC
	// overlay, rather than summing a second per-device counter that cannot be
	// scoped to client rows.
	WirelessClients         int      `json:"wireless_clients"`
	WirelessClientsComplete bool     `json:"wireless_clients_complete"`
	ClientsUnsure           []string `json:"wireless_clients_unknown_on,omitempty"`

	// KnownDevices counts hosts on THIS network — wireless, wired and whatever
	// else answers ARP — and ActiveDevices is those with fresh authoritative
	// presence evidence. It is a
	// different question from WirelessClients and is deliberately a separate
	// number: showing one labelled "clients" next to a grid listing the other is
	// how a dashboard gets quietly distrusted.
	//
	// Both are scoped to store.ScopeLocal. A gateway's neighbour tables cover
	// every interface, so an unscoped count includes the neighbours on its
	// uplink — on the reference device that was 11 of 14, none of them anything
	// the operator owns. UpstreamDevices and UnscopedDevices carry the
	// remainder so the headline is smaller *and* legible, rather than smaller
	// for no visible reason.
	KnownDevices    int `json:"known_devices"`
	ActiveDevices   int `json:"active_devices"`
	UpstreamDevices int `json:"upstream_devices"`
	UnscopedDevices int `json:"unscoped_devices"`
	// ScopedKnown is false when the four counts above could not be read and
	// are zeros standing in for unknown. The dashboard sends it as
	// scoped_counts_known so a failed read is not shown as "no clients
	// connected"; the assistant endpoint reports the counts as null instead.
	ScopedKnown bool `json:"scoped_counts_known"`
}

// countDevices counts the Devices list's statuses, and how many devices are
// at the focused tier or quiesced for an apply. Fleet reads are in-memory.
func (s *Server) countDevices(devices []*store.Device, now time.Time) (counts deviceCounts, focused, quiesced int) {
	for _, dev := range devices {
		v := s.viewDevice(dev, now)
		counts.Total++
		switch v.Status {
		case "online":
			counts.Online++
		case "offline":
			counts.Offline++
		case "pending":
			counts.Pending++
		case "paused":
			counts.Paused++
		default:
			counts.Unknown++
		}
		if v.Tier == "focused" {
			focused++
		}
		if v.Quiesced {
			quiesced++
		}
	}
	return counts, focused, quiesced
}

// countClients reads the dashboard's client figures. The wireless count's
// failure is an error; the scoped counts are best effort, as they always
// were on the dashboard, and stay zero when they cannot be read.
func (s *Server) countClients(ctx context.Context, devices []*store.Device, now time.Time) (clientCounts, error) {
	var c clientCounts
	// This is exactly the Client Devices default scope and presence with its
	// Wireless connection filter selected. In particular, a private MAC on a
	// managed VLAN is local when its client row says local; a raw per-AP count
	// has no address or scope and cannot answer that question.
	_, liveMACs, unknownOn, _ := s.liveWirelessEvidence(devices)
	_, liveActive := s.liveClientPresence(devices, now)
	infrastructure := s.infrastructureMACs(devices)
	wireless, err := s.Store.ClientsPage(ctx, store.ClientFilter{
		SeenSince:     now.Add(-clientSeenWindow).Unix(),
		ActiveSince:   now.Add(-clientActiveWindow).Unix(),
		LiveActive:    liveActive,
		WirelessKinds: wirelessKinds,
		LiveWireless:  liveMACs,
		ExcludeMACs:   infrastructure,
		Presence:      "online",
		Connection:    "wireless",
		Scope:         store.ScopeLocal,
		Limit:         1,
	})
	if err != nil {
		return c, err
	}
	c.WirelessClients = wireless.Total
	c.ClientsUnsure = unknownOn
	c.WirelessClientsComplete = len(unknownOn) == 0

	// Counted in SQL and by scope, using the same call the client grid's filter
	// rail uses — see store.ClientCounts for why both go through one place.
	if counts, err := s.Store.ClientCounts(ctx, store.ClientFilter{
		ActiveSince: now.Add(-clientActiveWindow).Unix(),
		LiveActive:  liveActive,
		ExcludeMACs: infrastructure,
	}); err == nil {
		c.KnownDevices = counts[store.ScopeLocal].Total
		c.ActiveDevices = counts[store.ScopeLocal].Active
		c.UpstreamDevices = counts[store.ScopeUpstream].Active
		c.UnscopedDevices = counts[store.ScopeUnknown].Active
		c.ScopedKnown = true
	} else {
		s.Log.Debug("could not count clients", "err", err)
	}
	return c, nil
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devices, err := s.Store.Devices(ctx)
	if handleStoreErr(w, err, "devices") {
		return
	}
	now := s.now()

	var d dashboard
	d.Devices, d.Focused, d.Quiesced = s.countDevices(devices, now)
	var selectedGateway *dashboardWANGateway
	d.GatewayUplinks, selectedGateway = s.dashboardGatewayTopology(ctx, devices, now)
	d.WAN = s.dashboardWANTelemetry(ctx, selectedGateway, now)
	d.AccessPoints = s.dashboardAccessPoints(ctx, devices, d.WAN.From, d.WAN.To, now)

	d.clientCounts, err = s.countClients(ctx, devices, now)
	if handleStoreErr(w, err, "clients") {
		return
	}

	if events, err := s.Store.QueryEventsKeyset(ctx,
		store.EventQuery{Scope: "general", Limit: 20}); err == nil {
		// A read that found nothing is `[]`. null stays the mark of a read that
		// failed, which is what the dashboard words as an unavailable feed.
		if events == nil {
			events = []store.Event{}
		}
		d.Events = events
	}
	if alerts, err := s.Store.QueryRecentGeneralAlerts(ctx, 8); err == nil {
		if alerts == nil {
			alerts = []store.Event{}
		}
		d.Alerts = alerts
	} else {
		s.Log.Debug("could not read dashboard alert events", "err", err)
	}
	if err := s.Store.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM series`).Scan(&d.Series); err != nil {
		s.Log.Debug("could not count series", "err", err)
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) dashboardGatewayTopology(ctx context.Context, devices []*store.Device,
	now time.Time) ([]dashboardGatewayUplink, *dashboardWANGateway) {
	edges, edgeErr := s.Store.TopologyEdgesAt(ctx, 0)
	states, stateErr := s.Store.TopologySourceStates(ctx)
	active := map[string]model.TopologyEdge{}
	for _, edge := range edges {
		if edge.ParentNode == topology.InternetNode {
			prior, ok := active[edge.ChildNode]
			if !ok || edge.LastSeen > prior.LastSeen ||
				(edge.LastSeen == prior.LastSeen && edge.ID < prior.ID) {
				active[edge.ChildNode] = edge
			}
		}
	}
	latest := map[int64]model.TopologySourceObservation{}
	for _, state := range states {
		if state.Source == topology.SourceDefaultRoute {
			latest[state.DeviceID] = state
		}
	}

	out := []dashboardGatewayUplink{}
	var selected *dashboardWANGateway
	for _, device := range devices {
		if !device.Adopted() || !model.DeviceFunctionsOf(device.Functions, device.Role).Routes() {
			continue
		}
		entry := dashboardGatewayUplink{
			DeviceID: device.ID, Name: deviceDisplayName(device), State: "unknown",
			ManagementMode: device.ManagementMode, ManagementModeError: device.ManagementModeError,
			FunctionError: device.FunctionError,
		}
		state, ok := latest[device.ID]
		fresh := ok && state.ObservedAt <= now.UnixMilli() &&
			state.ObservedAt >= now.Add(-maxCurrentTopologySourceAge).UnixMilli()
		success := state.State == model.TopologySourceObserved || state.State == model.TopologySourceEmpty
		if edgeErr == nil && stateErr == nil && s.viewDevice(device, now).Status == "online" && fresh && success {
			mac, err := canonicalTopologyMAC(device.MAC)
			edge, linked := active["device:"+mac]
			if err == nil && linked {
				edgeFresh := edge.LastSeen <= now.UnixMilli() &&
					edge.LastSeen >= now.Add(-maxCurrentTopologySourceAge).UnixMilli()
				if !edgeFresh {
					entry.State = "missing"
					out = append(out, entry)
					continue
				}
				entry.State, entry.routeInterface = "up", edge.ParentPort
				candidate := &dashboardWANGateway{DeviceID: device.ID,
					Name: deviceDisplayName(device), RouteInterface: edge.ParentPort,
					lastSeen: edge.LastSeen}
				if device.Configurable() && (selected == nil || candidate.lastSeen > selected.lastSeen ||
					(candidate.lastSeen == selected.lastSeen &&
						(candidate.Name < selected.Name ||
							(candidate.Name == selected.Name && candidate.DeviceID < selected.DeviceID)))) {
					selected = candidate
				}
			} else if err == nil {
				entry.State = "missing"
			}
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].DeviceID < out[j].DeviceID
		}
		return out[i].Name < out[j].Name
	})
	return out, selected
}

// provenWANInterface is one device's own default-route interface, or "" when
// nothing current proves it. Unlike the site WAN, which only a managed gateway
// may supply, this holds for a monitor-only gateway too: the evidence is read,
// not configured.
func (s *Server) provenWANInterface(ctx context.Context, device *store.Device, now time.Time) string {
	uplinks, _ := s.dashboardGatewayTopology(ctx, []*store.Device{device}, now)
	if len(uplinks) == 0 {
		return ""
	}
	return uplinks[0].routeInterface
}

func (s *Server) dashboardWANTelemetry(ctx context.Context, gateway *dashboardWANGateway,
	now time.Time) dashboardWAN {
	to := now.Truncate(telemetry.DefaultWindow)
	from := to.Add(-dashboardWANWindow)
	out := dashboardWAN{
		Target: dashboardWANTarget, Probe: "icmp", Freshness: "unavailable",
		Gateway: gateway, Resolution: "5m", BucketMS: dashboardWANBucketMS,
		From: from.UnixMilli(), To: to.UnixMilli(),
	}
	metric := func(kind telemetry.Kind, unit, meaning string) dashboardMetric {
		return newDashboardMetric(kind, unit, meaning, out.From, out.To)
	}
	out.Metrics.Download = metric(telemetry.KindIfaceRx, "B/s",
		"Bytes per second received by the gateway on the selected WAN interface from the upstream network.")
	out.Metrics.Upload = metric(telemetry.KindIfaceTx, "B/s",
		"Bytes per second transmitted by the gateway on the selected WAN interface to the upstream network.")
	out.Metrics.Latency = metric(telemetry.KindSiteWANLatency, "ms",
		"Round-trip ICMP latency from the selected gateway to 1.1.1.1.")
	out.Metrics.Loss = metric(telemetry.KindSiteWANLoss, "%",
		"ICMP packet loss from the selected gateway to 1.1.1.1.")
	out.Metrics.Reachable = metric(telemetry.KindSiteWANUp, "state",
		"ICMP reachability from the selected gateway to 1.1.1.1 (1 reachable, 0 unreachable).")
	if gateway == nil {
		return out
	}

	// A route interface is control-plane evidence. It becomes a counter-series
	// key only when that exact key exists in durable RX or TX inventory.
	for _, kind := range []telemetry.Kind{telemetry.KindIfaceRx, telemetry.KindIfaceTx} {
		keys, err := s.Store.SeriesKeys(ctx, gateway.DeviceID, string(kind))
		if err != nil {
			s.Log.Debug("could not read WAN interface series inventory", "device_id", gateway.DeviceID,
				"kind", kind, "err", err)
			continue
		}
		if slices.Contains(keys, gateway.RouteInterface) {
			key := gateway.RouteInterface
			gateway.SeriesKey = &key
			break
		}
	}

	kinds := []string{
		string(telemetry.KindIfaceRx), string(telemetry.KindIfaceTx),
		string(telemetry.KindSiteWANLatency), string(telemetry.KindSiteWANLoss),
		string(telemetry.KindSiteWANUp),
	}
	rows, _, _, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
		DeviceIDs: []int64{gateway.DeviceID}, Kinds: kinds,
		From: out.From, To: out.To,
	})
	if err != nil {
		s.Log.Debug("could not read dashboard WAN telemetry", "device_id", gateway.DeviceID, "err", err)
		return out
	}
	metrics := map[string]*dashboardMetric{
		string(telemetry.KindIfaceRx):        &out.Metrics.Download,
		string(telemetry.KindIfaceTx):        &out.Metrics.Upload,
		string(telemetry.KindSiteWANLatency): &out.Metrics.Latency,
		string(telemetry.KindSiteWANLoss):    &out.Metrics.Loss,
		string(telemetry.KindSiteWANUp):      &out.Metrics.Reachable,
	}
	for _, row := range rows {
		m := metrics[row.Kind]
		if m == nil {
			continue
		}
		if row.Kind == string(telemetry.KindIfaceRx) || row.Kind == string(telemetry.KindIfaceTx) {
			if gateway.SeriesKey == nil || row.Key != *gateway.SeriesKey {
				continue
			}
		} else if row.Key != "" {
			continue
		}
		index := int((row.TS - out.From) / dashboardWANBucketMS)
		if index < 0 || index >= len(m.Points) || m.Points[index].TS != row.TS {
			continue
		}
		value := row.Avg
		m.Points[index].Value = &value
		asOf := row.TS + dashboardWANBucketMS
		m.Value, m.AsOf = &value, &asOf
	}
	for _, m := range metrics {
		m.settle(now)
	}
	out.Freshness, out.AsOf = out.Metrics.Reachable.Status, out.Metrics.Reachable.AsOf
	return out
}

// settle sets Status from AsOf under the WAN rule: no observation is
// "unavailable", one within dashboardWANFreshness is "fresh", an older one is
// "last_observed". Value and AsOf are never invented here.
func (m *dashboardMetric) settle(now time.Time) {
	if m.AsOf == nil {
		m.Status = "unavailable"
		return
	}
	m.Status = "last_observed"
	if age := now.UnixMilli() - *m.AsOf; age >= 0 && age <= dashboardWANFreshness.Milliseconds() {
		m.Status = "fresh"
	}
}

// dashboardPoints is one empty point per bucket of [from, to), so a bucket
// with no valid observation stays an explicit null rather than disappearing.
func dashboardPoints(from, to int64) []dashboardPoint {
	out := make([]dashboardPoint, 0, max(0, int((to-from)/dashboardWANBucketMS)))
	for ts := from; ts < to; ts += dashboardWANBucketMS {
		out = append(out, dashboardPoint{TS: ts})
	}
	return out
}

func newDashboardMetric(kind telemetry.Kind, unit, meaning string, from, to int64) dashboardMetric {
	return dashboardMetric{Kind: string(kind), Unit: unit, Meaning: meaning,
		Status: "unavailable", Points: dashboardPoints(from, to)}
}

const (
	dashboardAPClientsMeaning = "Stations associated with the access point, counted only when every one of its wireless interfaces answered."
	dashboardAPAirtimeMeaning = "Busiest radio's BSS load as hostapd advertises it to clients, as a percentage."
)

// dashboardAccessPoints lists adopted devices with the "ap" function, with the
// latest client count and airtime from series already stored, over the same
// window and buckets as the WAN telemetry. One store query serves every access
// point. On a store error every access point is still listed, with both
// metrics unavailable.
func (s *Server) dashboardAccessPoints(ctx context.Context, devices []*store.Device,
	from, to int64, now time.Time) []dashboardAccessPoint {
	out := []dashboardAccessPoint{}
	var ids []int64
	for _, dev := range devices {
		v := s.viewDevice(dev, now)
		if !v.Adopted || !slices.Contains(v.Functions, string(model.FunctionAP)) {
			continue
		}
		out = append(out, dashboardAccessPoint{DeviceID: v.ID, Name: v.Name, Status: v.Status,
			Clients: newDashboardMetric(telemetry.KindDeviceClients, "stations",
				dashboardAPClientsMeaning, from, to),
			AirtimePct: newDashboardMetric(telemetry.KindAPAirtime, "%",
				dashboardAPAirtimeMeaning, from, to),
			WiFiQuality: newWiFiQualityAP(v.ID, v.Name, v.Status)})
		ids = append(ids, v.ID)
	}
	if len(out) == 0 {
		return out
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].DeviceID < out[j].DeviceID
	})
	quality := make([]wifiQualityAP, len(out))
	for i := range out {
		quality[i] = out[i].WiFiQuality
	}
	s.wifiQuality(ctx, quality, from, to, now)
	for i := range out {
		out[i].WiFiQuality = quality[i]
	}

	rows, _, _, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
		DeviceIDs: ids,
		Kinds:     []string{string(telemetry.KindDeviceClients), string(telemetry.KindAPAirtime)},
		From:      from, To: to,
	})
	if err != nil {
		s.Log.Debug("could not read dashboard access point telemetry", "err", err)
		return out
	}

	buckets := len(out[0].Clients.Points)
	// device -> source -> value per bucket. The client total is one source
	// per device (key empty); an airtime source is one radio, because several
	// BSS on a radio advertise the same quantity.
	clients := map[int64]map[string][]*float64{}
	airtime := map[int64]map[string][]*float64{}
	put := func(into map[int64]map[string][]*float64, device int64, source string, bucket int, value float64) {
		sources := into[device]
		if sources == nil {
			sources = map[string][]*float64{}
			into[device] = sources
		}
		series := sources[source]
		if series == nil {
			series = make([]*float64, buckets)
			sources[source] = series
		}
		// Rows are unique per interface and bucket, so this only decides
		// between BSS values that share a radio: the highest wins.
		if series[bucket] == nil || value > *series[bucket] {
			series[bucket] = &value
		}
	}
	for _, row := range rows {
		bucket, ok := bucketIndex(row.TS, from, buckets)
		if !ok {
			continue
		}
		switch row.Kind {
		case string(telemetry.KindDeviceClients):
			put(clients, row.DeviceID, row.Key, bucket, row.Avg)
		case string(telemetry.KindAPAirtime):
			put(airtime, row.DeviceID, apRadioOf(row.Key), bucket, row.Avg)
		}
	}
	for i := range out {
		out[i].Clients.fill(combineSeries(clients[out[i].DeviceID], buckets,
			func(a, b float64) float64 { return a + b }), now)
		out[i].AirtimePct.fill(combineSeries(airtime[out[i].DeviceID], buckets, math.Max), now)
	}
	return out
}

// bucketIndex is the position of the 5-minute bucket that starts exactly at ts
// in a window of buckets beginning at from. False for a timestamp outside the
// window or not aligned to a bucket start.
func bucketIndex(ts, from int64, buckets int) (int, bool) {
	if ts < from {
		return 0, false
	}
	bucket := int((ts - from) / dashboardWANBucketMS)
	if bucket >= buckets || from+int64(bucket)*dashboardWANBucketMS != ts {
		return 0, false
	}
	return bucket, true
}

// apRadioOf is the radio an access point interface belongs to: the name up to
// "-ap", so "phy0-ap1" is "phy0". A key without that pattern is its own radio.
func apRadioOf(iface string) string {
	if cut := strings.Index(iface, "-ap"); cut > 0 {
		return iface[:cut]
	}
	return iface
}

// combineSeries folds several sources into one value per bucket. A bucket is
// null when no source has a value in it, and also when a source has values
// both before and after it but none in it: that source was reporting around
// the bucket, so folding the others alone would silently drop it. A source
// that starts or stops reporting inside the window is not a gap at its edges.
func combineSeries(sources map[string][]*float64, buckets int,
	fold func(a, b float64) float64) []*float64 {
	out := make([]*float64, buckets)
	gap := make([]bool, buckets)
	for _, series := range sources {
		first, last := -1, -1
		for i, v := range series {
			if v != nil {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		for i, v := range series {
			switch {
			case v == nil:
				if i > first && i < last {
					gap[i] = true
				}
			case out[i] == nil:
				value := *v
				out[i] = &value
			default:
				folded := fold(*out[i], *v)
				out[i] = &folded
			}
		}
	}
	for i := range out {
		if gap[i] {
			out[i] = nil
		}
	}
	return out
}

// fill copies per-bucket values into the points and derives Value, AsOf and
// Status from the newest bucket that holds one. Unlike the WAN metrics, a
// figure is "fresh" only when it comes from the newest completed bucket: when
// that bucket has no complete count, the figure shown is an older one, and it
// is "last_observed" so the dashboard prints its age as the help promises.
func (m *dashboardMetric) fill(values []*float64, now time.Time) {
	newest := false
	for i, v := range values {
		if v == nil || i >= len(m.Points) {
			continue
		}
		m.Points[i].Value = v
		asOf := m.Points[i].TS + dashboardWANBucketMS
		m.Value, m.AsOf = v, &asOf
		newest = i == len(m.Points)-1
	}
	m.settle(now)
	if m.Status == "fresh" && !newest {
		m.Status = "last_observed"
	}
}

// wouldAlsoBroadcast names the OTHER devices that would start transmitting a
// WLAN recreated on this device's groups.
//
// The site model has no per-device WLANs: a WLAN belongs to an AP group and
// fans out to every device in it. Recreating a foreign SSID therefore does not
// bring one network under management — it starts that network on every other AP
// in the group. Named as devices rather than as a group, because "all-aps"
// reads as a label and "wrt3200acm would start broadcasting it" reads as a
// consequence.
func (s *Server) wouldAlsoBroadcast(ctx context.Context, deviceID int64) ([]string, bool) {
	site, err := s.Store.Site(ctx)
	if err != nil {
		// NOT "no other AP is affected". The brief is about to tell somebody
		// what it costs to recreate a network, and a silent nil there is the
		// most expensive kind of reassurance.
		s.Log.Debug("could not read the site model for the fan-out warning", "err", err)
		return nil, false
	}
	devs, err := s.Store.Devices(ctx)
	if err != nil {
		s.Log.Debug("could not read the device list for the fan-out warning", "err", err)
		return nil, false
	}
	nameOf := map[int64]string{}
	for _, d := range devs {
		nameOf[d.ID] = d.Name
	}
	seen := map[int64]bool{}
	var out []string
	for _, g := range site.Groups {
		var carries bool
		for _, member := range g.DeviceIDs {
			if member == deviceID {
				carries = true
			}
		}
		if !carries {
			continue
		}
		for _, member := range g.DeviceIDs {
			if member == deviceID || seen[member] {
				continue
			}
			seen[member] = true
			if n := nameOf[member]; n != "" {
				out = append(out, n)
			}
		}
	}
	return sortedNames(out), true
}
