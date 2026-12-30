package api

import "net/http"

// 802.11r/k/v status per SSID.
//
// Three things, kept apart because they answer different questions:
//
//   - Desired: what the site settings ask for the SSID on that access point,
//     through the renderer. Whether an apply would write it is not checked
//     here: a foreign section or a name collision on the device can hold a
//     section back, and only a preview against the device's configuration
//     establishes that.
//   - Read back: what the device's wireless configuration holds, from the
//     getWirelessDevices reply the poll already fetches. Configuration evidence
//     only: it says what is configured, not what a running access point
//     advertises.
//   - Runtime: what the running hostapd showed. "unknown" unless a runtime
//     field with that meaning says otherwise.
//
// A GET that reads nothing from any device: every input is the site model, a
// stored record or the last poll.

// RoamingFlags is r, k and v. Each is "on", "off" or "unknown"; the SSID
// aggregate adds "mixed" where some radios are on and others off.
type RoamingFlags struct {
	R string `json:"r"`
	K string `json:"k"`
	V string `json:"v"`
}

// RoamingTally counts, per letter, the radios whose value is the one the SSID
// row shows, out of Of radios. An "on" with R < Of means the remaining radios
// are unknown, not off. Zero for a "mixed" letter.
type RoamingTally struct {
	R  int `json:"r"`
	K  int `json:"k"`
	V  int `json:"v"`
	Of int `json:"of"`
}

// RoamingAP is one SSID on one radio of one access point.
type RoamingAP struct {
	DeviceID   int64  `json:"device_id"`
	DeviceName string `json:"device_name"`
	// Section is the UCI wifi-iface the controller renders for this SSID on
	// this radio.
	Section string `json:"section"`
	Radio   string `json:"radio"`
	Band    string `json:"band,omitempty"`
	// Iface is the running interface the device maps the section to; empty
	// when it named none.
	Iface string `json:"iface,omitempty"`

	// PendingRemoval marks a section the controller recorded writing that is
	// still on the device although the site settings no longer put this SSID
	// on this radio. Desired is then all "unknown". Drift is "yes" when the
	// read back shows the controller's ownership marker (an apply removes the
	// section) and "unknown" when it does not.
	PendingRemoval bool `json:"pending_removal,omitempty"`

	Desired RoamingFlags `json:"desired"`

	ReadBack RoamingFlags `json:"read_back"`
	// ReadBackAt is when the configuration was read; null when it never was.
	ReadBackAt *int64 `json:"read_back_at"`
	// ReadBackNote says why a read-back value is unknown, or that the
	// section is missing from the device. Empty when every value was read.
	ReadBackNote string `json:"read_back_note,omitempty"`

	Runtime RoamingFlags `json:"runtime"`
	// RuntimeNote says what the runtime column rests on, always.
	RuntimeNote string `json:"runtime_note"`
	// RuntimeAt is the last hostapd get_status answer for this BSS; null when
	// none has been seen.
	RuntimeAt *int64 `json:"runtime_at"`
	// NeighbourReportsCounted is hostapd's rrm.neighbor_report_tx; null when
	// the device does not report it. hostapd increments it before handing the
	// frame to the driver, so it counts reports built, not frames delivered.
	NeighbourReportsCounted *uint64 `json:"neighbour_reports_counted"`
	// NeighbourReportRoseFrom and NeighbourReportRoseAt bound the last
	// observed rise of that counter: lower at the first poll, higher at the
	// second, with no gap between them long enough to hide a reset. Null
	// when no rise has been seen.
	NeighbourReportRoseFrom *int64 `json:"neighbour_report_rose_from"`
	NeighbourReportRoseAt   *int64 `json:"neighbour_report_rose_at"`
	// Transition carries the wnm counters, null when not reported. They are
	// activity, never a reading of v: hostapd counts them whether or not
	// bss_transition is on.
	Transition *RoamingTransitionCounts `json:"transition"`

	// Drift is "yes", "no" or "unknown": desired against read back only.
	// Runtime is never part of it.
	Drift       string `json:"drift"`
	DriftReason string `json:"drift_reason,omitempty"`
}

// RoamingTransitionCounts is hostapd's BSS transition management frame count.
type RoamingTransitionCounts struct {
	QueriesReceived   uint64 `json:"queries_received"`
	RequestsSent      uint64 `json:"requests_sent"`
	ResponsesReceived uint64 `json:"responses_received"`
}

// RoamingSSID is one WLAN across every access point radio it is on.
type RoamingSSID struct {
	WLANID int    `json:"wlan_id"`
	SSID   string `json:"ssid"`

	// Desired folds the radios the site settings put the SSID on; a radio
	// pending removal takes no part. Read back and runtime fold every radio.
	Desired       RoamingFlags `json:"desired"`
	DesiredTally  RoamingTally `json:"desired_tally"`
	ReadBack      RoamingFlags `json:"read_back"`
	ReadBackTally RoamingTally `json:"read_back_tally"`
	// Runtime never reads "off", so an "on" with a tally short of the total
	// leaves the rest unknown.
	Runtime      RoamingFlags `json:"runtime"`
	RuntimeTally RoamingTally `json:"runtime_tally"`
	// DesiredNote explains a desired value that differs from the WLAN's own
	// setting, because the renderer withheld it.
	DesiredNote string `json:"desired_note,omitempty"`
	// NotCompared lists access points meant to carry, or still carrying, this
	// SSID that took no part in the comparison, each with its reason.
	NotCompared []RoamingSkip `json:"not_compared,omitempty"`

	// Drift is "yes" when any radio drifts, "no" when every radio was
	// compared and matched and no access point is missing from the
	// comparison, and "unknown" otherwise. DriftCount counts radios.
	Drift      string      `json:"drift"`
	DriftCount int         `json:"drift_count"`
	APs        []RoamingAP `json:"aps"`
}

// RoamingSkip is an access point the report could not cover, and why.
type RoamingSkip struct {
	DeviceID   int64  `json:"device_id"`
	DeviceName string `json:"device_name"`
	Reason     string `json:"reason"`
}

// RoamingStatusResult is every enabled WLAN's roaming status.
type RoamingStatusResult struct {
	SSIDs   []RoamingSSID `json:"ssids"`
	Skipped []RoamingSkip `json:"skipped"`
	// Note explains an empty list.
	Note string `json:"note,omitempty"`
}

func (s *Server) handleRoamingStatus(w http.ResponseWriter, r *http.Request) {
	if s.RoamingStatus == nil {
		writeErr(w, http.StatusServiceUnavailable,
			"this controller has no fleet attached, so there is no roaming status to report")
		return
	}
	res, err := s.RoamingStatus(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if len(res.SSIDs) == 0 && res.Note == "" {
		res.Note = "No enabled WLAN is rendered on any adopted access point, so " +
			"there is nothing to compare."
	}
	writeJSON(w, http.StatusOK, res)
}
