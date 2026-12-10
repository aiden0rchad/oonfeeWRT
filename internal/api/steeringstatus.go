package api

import "net/http"

// What usteer is doing on each access point, read-only (Phase 35, D36).
//
// A GET that reads nothing from any device: the answer is the stored
// capability record and the last poll's usteer reads. The controller never
// installs, configures or writes to usteer; this only reports what a usteer
// the owner installed says.

// SteeringNode is one access point as usteer reported it. Values are
// usteer's, unconverted; see internal/collector/steering.go for where each
// comes from in usteer's source.
type SteeringNode struct {
	// Name is usteer's node name: "hostapd.<iface>" for this router's own
	// access points, "<peer address>#hostapd.<iface>" for one heard from a
	// peer.
	Name string `json:"name"`
	// Peer is the address of the router a remote node was heard from.
	Peer  string `json:"peer,omitempty"`
	Iface string `json:"iface,omitempty"`
	BSSID string `json:"bssid"`
	SSID  string `json:"ssid"`
	// FreqMHz is the channel frequency; Band derives from it with the
	// site model's names ("2g", "5g", "6g"), or "" outside those bands.
	FreqMHz int64  `json:"freq_mhz"`
	Band    string `json:"band"`
	Clients int64  `json:"clients"`
	// MaxClients is null when usteer reports 0, which means no limit is
	// configured.
	MaxClients *int64 `json:"max_clients"`
	// NoiseDBm is null when usteer reports 0, its value before a survey.
	NoiseDBm *int64 `json:"noise_dbm"`
	// LoadPct is usteer's channel-busy average. usteer reports 0 until it has
	// two surveys, so a 0 is "not yet measured or idle".
	LoadPct int64 `json:"load_pct"`
	// RoamsIn and RoamsOut are counted on peer nodes only: roams usteer saw
	// to this router from that peer, and from this router to it (events, so
	// one client can count more than once). usteer keeps them on the peer
	// node and frees them when it forgets the peer, so they last only while
	// usteer retains that peer. Null on the router's own nodes, where usteer
	// keeps no such count.
	RoamsIn  *int64 `json:"roams_in"`
	RoamsOut *int64 `json:"roams_out"`
}

// SteeringDevice is one access point's usteer status.
type SteeringDevice struct {
	DeviceID   int64  `json:"device_id"`
	DeviceName string `json:"device_name"`
	// State is one of:
	//   - "running": both reads answered.
	//   - "partial": one read answered and the other failed; Reason says which.
	//   - "not_running": the router has no usteer object (not installed, or
	//     installed and stopped).
	//   - "unreadable": both reads failed for another reason.
	//   - "waiting": the read is granted and has not been taken yet.
	//   - "access_needed": the controller access predates the usteer read.
	//   - "monitor_only": monitor-only devices are excluded from the read.
	//   - "paused": polling of this router is paused.
	//   - "unknown": the stored capability record cannot be read.
	State  string `json:"state"`
	Reason string `json:"reason"`
	// ReadAt is when the poll carrying the reading was taken, Unix seconds;
	// null when no reading is held.
	ReadAt *int64 `json:"read_at"`
	// Stale is true when the held reading is older than two read intervals
	// plus the longest poll interval: the router has not answered since.
	Stale bool `json:"stale"`
	// Paused is true when polling of this router is paused, so any reading
	// shown is the last one taken before the pause.
	Paused bool `json:"paused"`
	// Local and Remote are null when that read did not answer; an empty list
	// is an answer with no node.
	Local  []SteeringNode `json:"local"`
	Remote []SteeringNode `json:"remote"`
	// LocalNote and RemoteNote say why that read has no answer ("no answer in
	// time", "access denied", ...); empty when it answered or was not asked.
	LocalNote  string `json:"local_note,omitempty"`
	RemoteNote string `json:"remote_note,omitempty"`
}

// SteeringStatusResult is usteer's status on every adopted access point.
type SteeringStatusResult struct {
	Devices []SteeringDevice `json:"devices"`
	// IntervalSeconds is how often a poll carries the usteer reads.
	IntervalSeconds int `json:"interval_s"`
	// Note explains an empty list.
	Note string `json:"note,omitempty"`
}

func (s *Server) handleSteeringStatus(w http.ResponseWriter, r *http.Request) {
	if s.SteeringStatus == nil {
		writeErr(w, http.StatusServiceUnavailable,
			"this controller has no fleet attached, so there is no usteer status to report")
		return
	}
	res, err := s.SteeringStatus(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if len(res.Devices) == 0 && res.Note == "" {
		res.Note = "No adopted device is an access point, so there is no usteer status to show."
	}
	writeJSON(w, http.StatusOK, res)
}
